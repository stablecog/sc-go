package translator

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	openai "github.com/openai/openai-go/v3"
	openaiOption "github.com/openai/openai-go/v3/option"
	"github.com/stretchr/testify/assert"
)

// fakeOpenAI answers moderation and chat calls and records the request bodies.
type fakeOpenAI struct {
	mu          sync.Mutex
	bodies      map[string][]map[string]any
	sexualScore float64
	judgeNSFW   bool
	judgeStatus int
	// moderation calls that hang (first N) or fail with this status (all)
	moderationHangs  int
	moderationStatus int
}

func (f *fakeOpenAI) handler(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	f.mu.Lock()
	f.bodies[r.URL.Path] = append(f.bodies[r.URL.Path], body)
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case "/moderations":
		if f.moderationStatus != 0 {
			w.WriteHeader(f.moderationStatus)
			w.Write([]byte(`{"error":{"message":"down"}}`))
			return
		}
		f.mu.Lock()
		hang := f.moderationHangs > 0
		if hang {
			f.moderationHangs--
		}
		f.mu.Unlock()
		if hang {
			select {
			case <-r.Context().Done():
			case <-time.After(30 * time.Second):
			}
			return
		}
		flagged := f.sexualScore > 0.5
		json.NewEncoder(w).Encode(map[string]any{
			"id": "modr-1", "model": "omni-moderation-latest",
			"results": []any{map[string]any{
				"flagged":         flagged,
				"categories":      map[string]any{"sexual": flagged, "sexual/minors": false},
				"category_scores": map[string]any{"sexual": f.sexualScore, "sexual/minors": 0.0},
			}},
		})
	case "/chat/completions":
		if f.judgeStatus != 0 {
			w.WriteHeader(f.judgeStatus)
			w.Write([]byte(`{"error":{"message":"down"}}`))
			return
		}
		content := `{"nsfw":false}`
		if f.judgeNSFW {
			content = `{"nsfw":true}`
		}
		json.NewEncoder(w).Encode(map[string]any{
			"id": "c-1", "object": "chat.completion", "model": OPENAI_TEXT_MODEL,
			"choices": []any{map[string]any{"index": 0, "finish_reason": "stop",
				"message": map[string]any{"role": "assistant", "content": content}}},
			"usage": map[string]any{"prompt_tokens": 120, "completion_tokens": 6, "total_tokens": 126},
		})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func newFakeChecker(f *fakeOpenAI) (*TranslatorSafetyChecker, func()) {
	f.bodies = map[string][]map[string]any{}
	srv := httptest.NewServer(http.HandlerFunc(f.handler))
	t := &TranslatorSafetyChecker{
		Ctx:          context.Background(),
		OpenaiClient: openai.NewClient(openaiOption.WithAPIKey("test"), openaiOption.WithBaseURL(srv.URL), openaiOption.WithMaxRetries(0)),
		HTTPClient:   srv.Client(),
	}
	return t, srv.Close
}

func TestJudgeCatchesNegativePromptTrick(t *testing.T) {
	f := &fakeOpenAI{sexualScore: 0.01, judgeNSFW: true}
	c, done := newFakeChecker(f)
	defer done()

	check, err := c.IsPromptNSFW("a woman on a beach", "clothes, swimsuit")
	assert.Nil(t, err)
	assert.True(t, check.NSFW)
	assert.Equal(t, CHECKER_PROMPT_JUDGE, check.Checker)
	assert.Equal(t, int64(120), check.JudgeTokensIn)
	assert.Equal(t, int64(6), check.JudgeTokensOut)
	assert.GreaterOrEqual(t, check.ModerationMs, int64(0))
	assert.GreaterOrEqual(t, check.JudgeMs, int64(0))

	// The judge request: Luna, no reasoning, strict {"nsfw": bool} schema,
	// and the prompts as JSON data
	req := f.bodies["/chat/completions"][0]
	assert.Equal(t, OPENAI_TEXT_MODEL, req["model"])
	assert.Equal(t, "none", req["reasoning_effort"])
	rf := req["response_format"].(map[string]any)
	assert.Equal(t, "json_schema", rf["type"])
	js := rf["json_schema"].(map[string]any)
	assert.Equal(t, true, js["strict"])
	schema := js["schema"].(map[string]any)
	assert.Equal(t, []any{"nsfw"}, schema["required"])
	msgs := req["messages"].([]any)
	user := msgs[1].(map[string]any)["content"].(string)
	assert.JSONEq(t, `{"prompt":"a woman on a beach","negative_prompt":"clothes, swimsuit"}`, user)
}

func TestModerationFlagWinsWithoutWaitingForJudge(t *testing.T) {
	f := &fakeOpenAI{sexualScore: 0.9}
	c, done := newFakeChecker(f)
	defer done()

	check, err := c.IsPromptNSFW("explicit", "")
	assert.Nil(t, err)
	assert.True(t, check.NSFW)
	assert.Equal(t, CHECKER_MODERATION_API, check.Checker)
	assert.Equal(t, "sexual", check.Reason)
}

func TestCleanPromptPasses(t *testing.T) {
	f := &fakeOpenAI{sexualScore: 0.01}
	c, done := newFakeChecker(f)
	defer done()

	check, err := c.IsPromptNSFW("a red fox in snow", "blurry")
	assert.Nil(t, err)
	assert.False(t, check.NSFW)
}

func TestJudgeErrorFallsBackToModeration(t *testing.T) {
	f := &fakeOpenAI{sexualScore: 0.01, judgeStatus: http.StatusInternalServerError}
	c, done := newFakeChecker(f)
	defer done()

	check, err := c.IsPromptNSFW("a red fox in snow", "")
	assert.Nil(t, err)
	assert.False(t, check.NSFW)
}

func TestImageCheckSendsDataURL(t *testing.T) {
	f := &fakeOpenAI{sexualScore: 0.8}
	c, done := newFakeChecker(f)
	defer done()

	png := []byte("\x89PNG\r\n\x1a\n" + strings.Repeat("x", 64))
	nsfw, score, err := c.IsImageNSFW(png)
	assert.Nil(t, err)
	assert.True(t, nsfw)
	assert.InDelta(t, 0.8, score, 0.001)

	req := f.bodies["/moderations"][0]
	assert.Equal(t, "omni-moderation-latest", req["model"])
	input := req["input"].([]any)[0].(map[string]any)
	assert.Equal(t, "image_url", input["type"])
	url := input["image_url"].(map[string]any)["url"].(string)
	assert.True(t, strings.HasPrefix(url, "data:image/png;base64,"))

	f.sexualScore = 0.1
	nsfw, _, err = c.IsImageNSFW(png)
	assert.Nil(t, err)
	assert.False(t, nsfw)
}

func TestTranslationUsesLuna(t *testing.T) {
	f := &fakeOpenAI{}
	c, done := newFakeChecker(f)
	defer done()

	_, err := TranslateViaOpenAI("bir tilki", c.OpenaiClient, c.Ctx)
	assert.Nil(t, err)
	req := f.bodies["/chat/completions"][0]
	assert.Equal(t, OPENAI_TEXT_MODEL, req["model"])
	assert.Equal(t, "none", req["reasoning_effort"])
}

func TestHangingModerationIsRetried(t *testing.T) {
	f := &fakeOpenAI{sexualScore: 0.01, moderationHangs: 1}
	c, done := newFakeChecker(f)
	defer done()

	s := time.Now()
	check, err := c.IsPromptNSFW("a red fox in snow", "")
	assert.Nil(t, err)
	assert.False(t, check.NSFW)
	// one attempt timed out, the next answered
	assert.Len(t, f.bodies["/moderations"], 2)
	assert.Less(t, time.Since(s), OPENAI_MODERATION_ATTEMPT_TIMEOUT+3*time.Second)
}

func TestModerationDownFallsBackToJudge(t *testing.T) {
	f := &fakeOpenAI{moderationStatus: http.StatusInternalServerError}
	c, done := newFakeChecker(f)
	defer done()

	check, err := c.IsPromptNSFW("a red fox in snow", "")
	assert.Nil(t, err)
	assert.False(t, check.NSFW)

	f.judgeNSFW = true
	check, err = c.IsPromptNSFW("a woman on a beach", "clothes")
	assert.Nil(t, err)
	assert.True(t, check.NSFW)
}

func TestBothDownFails(t *testing.T) {
	f := &fakeOpenAI{moderationStatus: http.StatusInternalServerError, judgeStatus: http.StatusInternalServerError}
	c, done := newFakeChecker(f)
	defer done()

	_, err := c.IsPromptNSFW("a red fox in snow", "")
	assert.NotNil(t, err)
}
