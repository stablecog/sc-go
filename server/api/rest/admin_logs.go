package rest

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/render"
	"github.com/stablecog/sc-go/log"
	"github.com/stablecog/sc-go/server/responses"
	"github.com/stablecog/sc-go/utils"
)

// Admin access to Loki, the same logs the web app's /admin/logs page tails.

const (
	lokiTimeout         = 20 * time.Second
	lokiDefaultSince    = time.Hour
	lokiMaxRange        = 7 * 24 * time.Hour
	lokiDefaultLimit    = 100
	lokiMaxLimit        = 1000
	lokiMaxResponseSize = 16 << 20
)

// Label values are interpolated into a LogQL selector, so they are limited to
// the characters label values actually use.
var lokiLabelValuePattern = regexp.MustCompile(`^[A-Za-z0-9._:/-]+$`)

type AdminLogEntry struct {
	Timestamp   time.Time `json:"timestamp"`
	Application string    `json:"application,omitempty"`
	WorkerName  string    `json:"worker_name,omitempty"`
	Severity    string    `json:"severity,omitempty"`
	Line        string    `json:"line"`
}

type AdminLogsResponse struct {
	Query   string          `json:"query"`
	Start   time.Time       `json:"start"`
	End     time.Time       `json:"end"`
	Entries []AdminLogEntry `json:"entries"`
	// Truncated is true when the limit cut the result short; narrow the range
	// or move end to the oldest timestamp to read further back.
	Truncated bool `json:"truncated"`
}

type AdminLogLabelsResponse struct {
	Applications []string `json:"applications"`
	WorkerNames  []string `json:"worker_names"`
	Severities   []string `json:"severities"`
}

type lokiQueryResponse struct {
	Status string `json:"status"`
	Data   struct {
		ResultType string `json:"resultType"`
		Result     []struct {
			Stream map[string]string `json:"stream"`
			Values [][2]string       `json:"values"`
		} `json:"result"`
	} `json:"data"`
}

type lokiLabelResponse struct {
	Status string   `json:"status"`
	Data   []string `json:"data"`
}

func lokiConfigured(w http.ResponseWriter, r *http.Request) bool {
	if utils.GetEnv().GetLokiQueryUrl() == "" {
		responses.ErrInternalServerError(w, r, "Log queries are not configured: set LOKI_PUSH_URL or LOKI_QUERY_URL")
		return false
	}
	return true
}

func (c *RestAPI) lokiGet(ctx context.Context, path string, params url.Values, into any) error {
	env := utils.GetEnv()
	if env.LokiToken != "" {
		params.Set("token", env.LokiToken)
	}
	endpoint := env.GetLokiQueryUrl() + path + "?" + params.Encode()
	ctx, cancel := context.WithTimeout(ctx, lokiTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	client := c.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("loki did not answer: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, lokiMaxResponseSize))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return &lokiError{status: resp.StatusCode, message: strings.TrimSpace(string(body))}
	}
	return json.Unmarshal(body, into)
}

type lokiError struct {
	status  int
	message string
}

func (e *lokiError) Error() string {
	return fmt.Sprintf("loki answered %d: %s", e.status, e.message)
}

func splitList(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

// buildLogQL turns the structured filters into a LogQL query like the one the
// web app's logs page builds.
func buildLogQL(applications, workers, severities []string, search string) (string, error) {
	matchers := []string{`logger="root"`}
	for _, group := range []struct {
		label  string
		values []string
	}{{"application", applications}, {"worker_name", workers}, {"severity", severities}} {
		if len(group.values) == 0 {
			continue
		}
		for _, value := range group.values {
			if !lokiLabelValuePattern.MatchString(value) {
				return "", fmt.Errorf("invalid %s %q", group.label, value)
			}
		}
		matchers = append(matchers, fmt.Sprintf(`%s=~"%s"`, group.label, strings.Join(group.values, "|")))
	}
	query := "{" + strings.Join(matchers, ",") + "}"
	if search != "" {
		// A case insensitive substring match; strconv.Quote escapes the
		// string for LogQL, regexp.QuoteMeta for the regex.
		query += " |~ " + strconv.Quote("(?i)"+regexp.QuoteMeta(search))
	}
	return query, nil
}

func parseLogTime(raw string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t, nil
	}
	return time.Time{}, fmt.Errorf("%q is not an RFC 3339 time", raw)
}

// HTTP GET - log lines from Loki, newest first by default
func (c *RestAPI) HandleQueryLogsForAdmin(w http.ResponseWriter, r *http.Request) {
	if user, email := c.GetUserIDAndEmailIfAuthenticated(w, r); user == nil || email == "" {
		return
	}
	if !lokiConfigured(w, r) {
		return
	}
	q := r.URL.Query()

	end := time.Now()
	if raw := q.Get("end"); raw != "" {
		parsed, err := parseLogTime(raw)
		if err != nil {
			responses.ErrBadRequest(w, r, "end must be an RFC 3339 time", "")
			return
		}
		end = parsed
	}
	start := end.Add(-lokiDefaultSince)
	if raw := q.Get("since"); raw != "" {
		since, err := time.ParseDuration(raw)
		if err != nil || since <= 0 {
			responses.ErrBadRequest(w, r, "since must be a duration like 15m, 1h or 24h", "")
			return
		}
		start = end.Add(-since)
	}
	if raw := q.Get("start"); raw != "" {
		parsed, err := parseLogTime(raw)
		if err != nil {
			responses.ErrBadRequest(w, r, "start must be an RFC 3339 time", "")
			return
		}
		start = parsed
	}
	if !start.Before(end) {
		responses.ErrBadRequest(w, r, "start must be before end", "")
		return
	}
	if end.Sub(start) > lokiMaxRange {
		responses.ErrBadRequest(w, r, "the time range can be at most 7 days", "")
		return
	}

	limit := lokiDefaultLimit
	if raw := q.Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > lokiMaxLimit {
			responses.ErrBadRequest(w, r, fmt.Sprintf("limit must be an integer between 1 and %d", lokiMaxLimit), "")
			return
		}
		limit = parsed
	}
	direction := "backward"
	if raw := q.Get("direction"); raw != "" {
		if raw != "backward" && raw != "forward" {
			responses.ErrBadRequest(w, r, "direction must be backward (newest first) or forward (oldest first)", "")
			return
		}
		direction = raw
	}

	query := strings.TrimSpace(q.Get("query"))
	if query == "" {
		built, err := buildLogQL(splitList(q.Get("applications")), splitList(q.Get("workers")), splitList(q.Get("severities")), q.Get("search"))
		if err != nil {
			responses.ErrBadRequest(w, r, err.Error(), "")
			return
		}
		query = built
	}

	params := url.Values{
		"query":     {query},
		"start":     {strconv.FormatInt(start.UnixNano(), 10)},
		"end":       {strconv.FormatInt(end.UnixNano(), 10)},
		"limit":     {strconv.Itoa(limit)},
		"direction": {direction},
	}
	var lokiRes lokiQueryResponse
	if err := c.lokiGet(r.Context(), "/loki/api/v1/query_range", params, &lokiRes); err != nil {
		if le, ok := err.(*lokiError); ok && le.status == http.StatusBadRequest {
			responses.ErrBadRequest(w, r, "Loki rejected the query", le.message)
			return
		}
		log.Error("Error querying loki", "err", err)
		responses.ErrInternalServerError(w, r, "Could not query logs")
		return
	}
	if lokiRes.Data.ResultType != "" && lokiRes.Data.ResultType != "streams" {
		responses.ErrBadRequest(w, r, "query must select log lines, not metrics", "")
		return
	}

	entries := []AdminLogEntry{}
	for _, stream := range lokiRes.Data.Result {
		for _, value := range stream.Values {
			ns, err := strconv.ParseInt(value[0], 10, 64)
			if err != nil {
				continue
			}
			entries = append(entries, AdminLogEntry{
				Timestamp:   time.Unix(0, ns).UTC(),
				Application: stream.Stream["application"],
				WorkerName:  stream.Stream["worker_name"],
				Severity:    stream.Stream["severity"],
				Line:        value[1],
			})
		}
	}
	sort.SliceStable(entries, func(i, j int) bool {
		if direction == "forward" {
			return entries[i].Timestamp.Before(entries[j].Timestamp)
		}
		return entries[i].Timestamp.After(entries[j].Timestamp)
	})
	if len(entries) > limit {
		entries = entries[:limit]
	}

	render.Status(r, http.StatusOK)
	render.JSON(w, r, AdminLogsResponse{
		Query:     query,
		Start:     start.UTC(),
		End:       end.UTC(),
		Entries:   entries,
		Truncated: len(entries) >= limit,
	})
}

// HTTP GET - the applications, workers and severities seen in the last day
func (c *RestAPI) HandleQueryLogLabelsForAdmin(w http.ResponseWriter, r *http.Request) {
	if user, email := c.GetUserIDAndEmailIfAuthenticated(w, r); user == nil || email == "" {
		return
	}
	if !lokiConfigured(w, r) {
		return
	}
	start := strconv.FormatInt(time.Now().Add(-24*time.Hour).UnixNano(), 10)
	res := AdminLogLabelsResponse{Applications: []string{}, WorkerNames: []string{}, Severities: []string{}}
	for _, label := range []struct {
		name string
		into *[]string
	}{{"application", &res.Applications}, {"worker_name", &res.WorkerNames}, {"severity", &res.Severities}} {
		var lokiRes lokiLabelResponse
		if err := c.lokiGet(r.Context(), "/loki/api/v1/label/"+label.name+"/values", url.Values{"start": {start}}, &lokiRes); err != nil {
			log.Error("Error querying loki labels", "label", label.name, "err", err)
			responses.ErrInternalServerError(w, r, "Could not query log labels")
			return
		}
		if lokiRes.Data != nil {
			sort.Strings(lokiRes.Data)
			*label.into = lokiRes.Data
		}
	}
	render.Status(r, http.StatusOK)
	render.JSON(w, r, res)
}
