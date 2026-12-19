package requests

import (
	"encoding/json"
	"fmt"

	"github.com/google/uuid"
	"github.com/stablecog/sc-go/shared"
	"github.com/stablecog/sc-go/utils"
)

// ! From our application to sc-worker

// Filters specify what events we want sc-worker to send to our webhook
type CogEventFilter string

const (
	CogEventFilterStart     CogEventFilter = "start"
	CogEventFilterOutput    CogEventFilter = "output"
	CogEventFilterCompleted CogEventFilter = "completed"
)

// Base request data sc-worker uses to process request
type BaseCogRequest struct {
	SkipSafetyChecker bool `json:"skip_safety_checker"`
	SkipTranslation   bool `json:"skip_translation"`
	// These fields are irrelevant to sc-worker, just used to identify the request when it comes back
	ID                 uuid.UUID               `json:"id"`
	UserID             *uuid.UUID              `json:"user_id,omitempty"`
	IP                 string                  `json:"ip,omitempty"`
	ThumbmarkID        string                  `json:"thumbmark_id,omitempty"`
	UIId               string                  `json:"ui_id,omitempty"`
	GenerationOutputID string                  `json:"generation_output_id,omitempty"` // Specific to upscale requests
	LivePageData       *shared.LivePageMessage `json:"live_page_data,omitempty"`
	StreamID           string                  `json:"stream_id,omitempty"`
	DeviceInfo         utils.ClientDeviceInfo  `json:"device_info,omitempty"`
	Internal           bool                    `json:"internal,omitempty"`    // Used to indicate if the request is internal or not
	APIRequest         bool                    `json:"api_request,omitempty"` // Used to indicate if the request is from token or not
	WasAutoSubmitted   bool                    `json:"was_auto_submitted,omitempty"`
	// Generate specific
	UploadPathPrefix       string             `json:"upload_path_prefix,omitempty"`
	OriginalPrompt         string             `json:"original_prompt,omitempty"`
	Prompt                 string             `json:"prompt,omitempty"`
	OriginalNegativePrompt string             `json:"original_negative_prompt,omitempty"`
	NegativePrompt         string             `json:"negative_prompt,omitempty"`
	Width                  *int32             `json:"width,omitempty"`
	Height                 *int32             `json:"height,omitempty"`
	OutputImageExtension   string             `json:"output_image_extension,omitempty"`
	OutputImageQuality     *int               `json:"output_image_quality,omitempty"`
	NumInferenceSteps      *int32             `json:"num_inference_steps,omitempty"`
	GuidanceScale          *float32           `json:"guidance_scale,omitempty"`
	Model                  string             `json:"model,omitempty"`
	ModelId                uuid.UUID          `json:"model_id,omitempty"`
	Scheduler              string             `json:"scheduler,omitempty"`
	SchedulerId            uuid.UUID          `json:"scheduler_id,omitempty"`
	InitImageUrl           string             `json:"init_image_url,omitempty"`
	MaskImageUrl           string             `json:"mask_image_url,omitempty"`
	MaskImageUrlS3         string             `json:"mask_image_url_s3,omitempty"`
	InitImageUrlS3         string             `json:"init_image_url_s3,omitempty"`
	PromptStrength         *float32           `json:"prompt_strength,omitempty"`
	Mask                   string             `json:"mask,omitempty"`
	Seed                   *int               `json:"seed,omitempty"`
	NumOutputs             *int32             `json:"num_outputs,omitempty"`
	ProcessType            shared.ProcessType `json:"process_type"`
	PromptFlores           string             `json:"prompt_flores_200_code,omitempty"`
	NegativePromptFlores   string             `json:"negative_prompt_flores_200_code,omitempty"`
	SubmitToGallery        bool               `json:"submit_to_gallery,omitempty"`
	WebhookToken           uuid.UUID          `json:"webhook_token"`
	// Upscale specific
	Image        string             `json:"image_to_upscale,omitempty"`
	Images       []string           `json:"images,omitempty"`
	Type         UpscaleRequestType `json:"type,omitempty"`
	UpscaleModel string             `json:"upscale_model,omitempty"`
	// Voiceover specific
	Speaker           string    `json:"speaker,omitempty"`
	Temp              *float32  `json:"temperature,omitempty"`
	DenoiseAudio      *bool     `json:"denoise_audio,omitempty"`
	RemoveSilence     *bool     `json:"remove_silence,omitempty"`
	SpeakerId         uuid.UUID `json:"speaker_id,omitempty"`
	SignedUrls        []string  `json:"signed_urls,omitempty"`
	WebhookPrivateUrl string    `json:"webhook_private_url,omitempty"`
	RunpodEndpoint    *string   `json:"runpod_endpoint,omitempty"`
	// Timings of the checks done before queueing. The worker echoes the input
	// back, so the webhook can log them on one line with the output check.
	SafetyTimings *SafetyTimings `json:"safety_timings,omitempty"`
}

// Milliseconds spent on each safety step of a generation. -1 means the step
// didn't run or didn't finish before the verdict.
type SafetyTimings struct {
	TranslateMs        int64 `json:"translate_ms"`
	PromptModerationMs int64 `json:"prompt_moderation_ms"`
	PromptJudgeMs      int64 `json:"prompt_judge_ms"`
	JudgeTokensIn      int64 `json:"judge_tokens_in"`
	JudgeTokensOut     int64 `json:"judge_tokens_out"`
	BannedPromptMs     int64 `json:"banned_prompt_ms"`
	InitImageMs        int64 `json:"init_image_ms"`
	PreTotalMs         int64 `json:"pre_total_ms"`
}

func NewSafetyTimings() *SafetyTimings {
	return &SafetyTimings{TranslateMs: -1, PromptModerationMs: -1, PromptJudgeMs: -1, BannedPromptMs: -1, InitImageMs: -1, PreTotalMs: -1}
}

// String gives the pre-queue part of the safety log line.
func (t *SafetyTimings) String() string {
	if t == nil {
		return "pre=unknown"
	}
	return fmt.Sprintf("translate=%s prompt_mod=%s judge=%s judge_tokens=%d/%d banned=%s init_image=%s pre_total=%s",
		msStr(t.TranslateMs), msStr(t.PromptModerationMs), msStr(t.PromptJudgeMs), t.JudgeTokensIn, t.JudgeTokensOut,
		msStr(t.BannedPromptMs), msStr(t.InitImageMs), msStr(t.PreTotalMs))
}

func msStr(ms int64) string {
	if ms < 0 {
		return "-"
	}
	return fmt.Sprintf("%dms", ms)
}

// Data type is what we actually send to the cog, includes some additional metadata beyond BaseCogRequest
type CogQueueRequest struct {
	WebhookUrl          string           `json:"webhook_url,omitempty"`
	WebhookEventsFilter []CogEventFilter `json:"webhook_events_filter"`
	Input               BaseCogRequest   `json:"input"`
}

func (i CogQueueRequest) MarshalBinary() (data []byte, err error) {
	return json.Marshal(i)
}

// ! From sc-worker to our application

type CogTaskStatus string

const (
	CogSucceeded  CogTaskStatus = "succeeded"
	CogFailed     CogTaskStatus = "failed"
	CogProcessing CogTaskStatus = "processing"
)

// Msg from sc-worker to redis channel
type CogWebhookOutputImage struct {
	Image string `json:"image"`
}

type CogWebhookOutputAudio struct {
	AudioFile     string    `json:"audio_file"`
	AudioDuration float32   `json:"audio_duration"`
	VideoFile     string    `json:"video_file"`
	AudioArray    []float64 `json:"audio_array"`
}

type CogWebhookOutput struct {
	Images     []CogWebhookOutputImage `json:"images"`
	AudioFiles []CogWebhookOutputAudio `json:"audio_files"`
}

type CogWebhookMessage struct {
	Webhook   string           `json:"webhook"`
	Input     BaseCogRequest   `json:"input"`
	Status    CogTaskStatus    `json:"status"`
	Error     string           `json:"error"`
	Output    CogWebhookOutput `json:"output"`
	NSFWCount int32            `json:"nsfw_count"`
}
