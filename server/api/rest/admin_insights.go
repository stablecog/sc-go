package rest

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/render"
	"github.com/google/uuid"
	"github.com/stablecog/sc-go/database"
	"github.com/stablecog/sc-go/database/ent"
	"github.com/stablecog/sc-go/database/ent/generationoutput"
	"github.com/stablecog/sc-go/database/repository"
	"github.com/stablecog/sc-go/log"
	"github.com/stablecog/sc-go/server/middleware"
	"github.com/stablecog/sc-go/server/responses"
	"github.com/stablecog/sc-go/shared"
	"github.com/stablecog/sc-go/utils"
)

// Admin endpoints added with the admin MCP server. Every one of them is also
// an MCP tool (see server/mcp/tools.go), so keep their errors readable.

// parsePerPage reads per_page, answering 400 itself when it is invalid.
func parsePerPage(w http.ResponseWriter, r *http.Request, def, max int) (int, bool) {
	perPageStr := r.URL.Query().Get("per_page")
	if perPageStr == "" {
		return def, true
	}
	perPage, err := strconv.Atoi(perPageStr)
	if err != nil || perPage < 1 || perPage > max {
		responses.ErrBadRequest(w, r, fmt.Sprintf("per_page must be an integer between 1 and %d", max), "")
		return 0, false
	}
	return perPage, true
}

// parseTimeCursor reads an ISO time cursor, answering 400 itself when it is invalid.
func parseTimeCursor(w http.ResponseWriter, r *http.Request) (*time.Time, bool) {
	cursorStr := r.URL.Query().Get("cursor")
	if cursorStr == "" {
		return nil, true
	}
	cursor, err := utils.ParseIsoTime(cursorStr)
	if err != nil {
		responses.ErrBadRequest(w, r, "cursor must be a valid iso time string", "")
		return nil, false
	}
	return &cursor, true
}

func parseUUIDParam(w http.ResponseWriter, r *http.Request, name string, required bool) (*uuid.UUID, bool) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		if required {
			responses.ErrBadRequest(w, r, name+" is required", "")
			return nil, false
		}
		return nil, true
	}
	id, err := uuid.Parse(raw)
	if err != nil {
		responses.ErrBadRequest(w, r, name+" must be a uuid", "")
		return nil, false
	}
	return &id, true
}

type AdminWhoamiConnection struct {
	GrantID    uuid.UUID `json:"grant_id"`
	ClientName string    `json:"client_name"`
	Access     string    `json:"access"`
}

type AdminWhoamiResponse struct {
	UserID     uuid.UUID              `json:"user_id"`
	Email      string                 `json:"email"`
	Username   string                 `json:"username"`
	Roles      []string               `json:"roles"`
	Connection *AdminWhoamiConnection `json:"connection,omitempty"`
}

// HTTP GET - the calling admin, their roles and, over MCP, the connection
func (c *RestAPI) HandleAdminWhoami(w http.ResponseWriter, r *http.Request) {
	user := c.GetUserIfAuthenticated(w, r)
	if user == nil {
		return
	}
	roles, err := c.Repo.GetRoles(user.ID)
	if err != nil {
		log.Error("Error getting roles", "err", err)
		responses.ErrInternalServerError(w, r, "An unknown error has occurred")
		return
	}
	res := AdminWhoamiResponse{
		UserID:   user.ID,
		Email:    user.Email,
		Username: user.Username,
		Roles:    roles,
	}
	if caller := middleware.MCPCallerFrom(r.Context()); caller != nil {
		access := "write"
		if caller.ReadOnly {
			access = "read"
		}
		res.Connection = &AdminWhoamiConnection{GrantID: caller.GrantID, ClientName: caller.ClientName, Access: access}
	}
	render.Status(r, http.StatusOK)
	render.JSON(w, r, res)
}

// HTTP GET - one user by user_id, email or username, with credits, usage
// counts and API tokens
func (c *RestAPI) HandleGetUserDetailForAdmin(w http.ResponseWriter, r *http.Request) {
	if user, email := c.GetUserIDAndEmailIfAuthenticated(w, r); user == nil || email == "" {
		return
	}
	q := r.URL.Query()
	var target *ent.User
	var err error
	switch {
	case q.Get("user_id") != "":
		id, ok := parseUUIDParam(w, r, "user_id", true)
		if !ok {
			return
		}
		target, err = c.Repo.GetUser(*id)
	case q.Get("email") != "":
		target, err = c.Repo.GetUserByEmail(strings.TrimSpace(q.Get("email")))
	case q.Get("username") != "":
		target, err = c.Repo.GetUserByUsername(strings.TrimSpace(q.Get("username")))
	default:
		responses.ErrBadRequest(w, r, "one of user_id, email or username is required", "")
		return
	}
	if err != nil && !ent.IsNotFound(err) {
		log.Error("Error getting user", "err", err)
		responses.ErrInternalServerError(w, r, "An unknown error has occurred")
		return
	}
	if target == nil {
		responses.ErrNotFound(w, r, "User not found")
		return
	}

	detail, err := c.Repo.GetAdminUserDetail(target.ID)
	if err != nil {
		log.Error("Error getting user detail", "err", err)
		responses.ErrInternalServerError(w, r, "An unknown error has occurred")
		return
	}
	if detail == nil {
		responses.ErrNotFound(w, r, "User not found")
		return
	}
	render.Status(r, http.StatusOK)
	render.JSON(w, r, detail)
}

// HTTP GET - a user's generations, upscales and voiceovers with the credits
// they cost, newest first
func (c *RestAPI) HandleQueryUserOperationsForAdmin(w http.ResponseWriter, r *http.Request) {
	if user, email := c.GetUserIDAndEmailIfAuthenticated(w, r); user == nil || email == "" {
		return
	}
	userID, ok := parseUUIDParam(w, r, "user_id", true)
	if !ok {
		return
	}
	perPage, ok := parsePerPage(w, r, DEFAULT_PER_PAGE, MAX_PER_PAGE)
	if !ok {
		return
	}
	cursor, ok := parseTimeCursor(w, r)
	if !ok {
		return
	}
	operations, err := c.Repo.QueryUserOperations(*userID, perPage, cursor)
	if err != nil {
		log.Error("Error getting operations for user", "err", err)
		responses.ErrInternalServerError(w, r, "An unknown error has occurred")
		return
	}
	render.Status(r, http.StatusOK)
	render.JSON(w, r, operations)
}

// HTTP GET - one generation output with its prompt, settings, scores and owner
func (c *RestAPI) HandleGetGenerationOutputForAdmin(w http.ResponseWriter, r *http.Request) {
	if user, email := c.GetUserIDAndEmailIfAuthenticated(w, r); user == nil || email == "" {
		return
	}
	outputID, ok := parseUUIDParam(w, r, "output_id", true)
	if !ok {
		return
	}
	output, err := c.Repo.GetAdminGenerationOutput(*outputID)
	if err != nil {
		log.Error("Error getting generation output", "err", err)
		responses.ErrInternalServerError(w, r, "An unknown error has occurred")
		return
	}
	// Gallery admins only see outputs that were submitted to the gallery, like
	// in the admin output list.
	role, _ := r.Context().Value("user_role").(string)
	if output == nil || (role != "SUPER_ADMIN" && output.GalleryStatus == string(generationoutput.GalleryStatusNotSubmitted)) {
		responses.ErrNotFound(w, r, "Generation output not found")
		return
	}
	if role != "SUPER_ADMIN" {
		output.UserEmail = ""
	}
	render.Status(r, http.StatusOK)
	render.JSON(w, r, output)
}

type AdminStatsResponse struct {
	Totals   *repository.AdminUserTotals `json:"totals"`
	Outputs  *database.RedisStats        `json:"outputs,omitempty"`
	Activity *repository.AdminActivity   `json:"activity"`
}

// HTTP GET - user totals, output counters and activity over the last hours
func (c *RestAPI) HandleGetStatsForAdmin(w http.ResponseWriter, r *http.Request) {
	if user, email := c.GetUserIDAndEmailIfAuthenticated(w, r); user == nil || email == "" {
		return
	}
	hours := 24
	if hoursStr := r.URL.Query().Get("hours"); hoursStr != "" {
		parsed, err := strconv.Atoi(hoursStr)
		if err != nil || parsed < 1 || parsed > 24*90 {
			responses.ErrBadRequest(w, r, "hours must be an integer between 1 and 2160", "")
			return
		}
		hours = parsed
	}

	totals, err := c.Repo.GetAdminUserTotals()
	if err != nil {
		log.Error("Error getting user totals", "err", err)
		responses.ErrInternalServerError(w, r, "An unknown error has occurred")
		return
	}
	activity, err := c.Repo.GetAdminActivity(time.Now().Add(-time.Duration(hours) * time.Hour))
	if err != nil {
		log.Error("Error getting activity", "err", err)
		responses.ErrInternalServerError(w, r, "An unknown error has occurred")
		return
	}
	res := AdminStatsResponse{Totals: totals, Activity: activity}
	if stats, err := c.Redis.GetStatsCount(); err == nil {
		res.Outputs = stats
	}
	render.Status(r, http.StatusOK)
	render.JSON(w, r, res)
}

type AdminRunpodModelHealth struct {
	Healthy bool                  `json:"healthy"`
	Error   string                `json:"error,omitempty"`
	Health  *RunpodHealthResponse `json:"health,omitempty"`
}

type AdminSystemHealthResponse struct {
	Backend             shared.BackendType                `json:"backend"`
	ScWorkerHealthy     bool                              `json:"sc_worker_healthy"`
	QueueLength         int                               `json:"queue_length"`
	OldestQueuedAt      *time.Time                        `json:"oldest_queued_at,omitempty"`
	RedisStreamLength   int64                             `json:"redis_stream_length"`
	GenerationsInFlight int                               `json:"generations_in_flight"`
	UpscalesInFlight    int                               `json:"upscales_in_flight"`
	VoiceoversInFlight  int                               `json:"voiceovers_in_flight"`
	RunpodModels        map[string]AdminRunpodModelHealth `json:"runpod_models"`
}

// HTTP GET - generation backend, worker health, queue depth and RunPod health
func (c *RestAPI) HandleSystemHealthForAdmin(w http.ResponseWriter, r *http.Request) {
	if user, email := c.GetUserIDAndEmailIfAuthenticated(w, r); user == nil || email == "" {
		return
	}
	res := AdminSystemHealthResponse{Backend: shared.BackendScWorker, RunpodModels: map[string]AdminRunpodModelHealth{}}

	runpodActive, err := c.Repo.IsRunpodServerlessActive()
	if err != nil {
		log.Error("Error checking runpod serverless status", "err", err)
		responses.ErrInternalServerError(w, r, "An unknown error has occurred")
		return
	}
	if runpodActive {
		res.Backend = shared.BackendRunpodServerless
	}
	status, err := c.Redis.GetWorkerHealth()
	res.ScWorkerHealthy = err == nil && status == shared.HEALTHY

	queued, err := c.Repo.GetQueuedItems(nil)
	if err != nil {
		log.Error("Error getting queue", "err", err)
		responses.ErrInternalServerError(w, r, "An unknown error has occurred")
		return
	}
	res.QueueLength = len(queued)
	for _, item := range queued {
		if res.OldestQueuedAt == nil || item.CreatedAt.Before(*res.OldestQueuedAt) {
			createdAt := item.CreatedAt
			res.OldestQueuedAt = &createdAt
		}
	}
	if streamLength, err := c.Redis.GetQueueSize(); err == nil {
		res.RedisStreamLength = streamLength
	}
	if generations, err := c.Repo.GetGenerationsQueuedOrStarted(); err == nil {
		res.GenerationsInFlight = len(generations)
	}
	if upscales, err := c.Repo.GetUpscalesQueuedOrStarted(); err == nil {
		res.UpscalesInFlight = len(upscales)
	}
	if voiceovers, err := c.Repo.GetVoiceoversQueuedOrStarted(); err == nil {
		res.VoiceoversInFlight = len(voiceovers)
	}

	// RunPod endpoints are asked in parallel, each with its own timeout, and
	// one failing does not fail the rest.
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, m := range shared.GetCache().GetAllGenerationModels() {
		if m.RunpodEndpoint == nil || *m.RunpodEndpoint == "" {
			continue
		}
		wg.Add(1)
		go func(name, endpoint string) {
			defer wg.Done()
			health := c.runpodHealth(r.Context(), endpoint)
			mu.Lock()
			res.RunpodModels[name] = health
			mu.Unlock()
		}(m.NameInWorker, *m.RunpodEndpoint)
	}
	wg.Wait()

	render.Status(r, http.StatusOK)
	render.JSON(w, r, res)
}

func (c *RestAPI) runpodHealth(ctx context.Context, endpoint string) AdminRunpodModelHealth {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"/health", nil)
	if err != nil {
		return AdminRunpodModelHealth{Error: "invalid endpoint"}
	}
	req.Header.Set("Authorization", "Bearer "+utils.GetEnv().RunpodApiToken)
	client := c.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return AdminRunpodModelHealth{Error: "endpoint did not answer"}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return AdminRunpodModelHealth{Error: fmt.Sprintf("endpoint answered %d", resp.StatusCode)}
	}
	var health RunpodHealthResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&health); err != nil {
		return AdminRunpodModelHealth{Error: "endpoint answered invalid json"}
	}
	return AdminRunpodModelHealth{Healthy: health.Workers.Unhealthy == 0, Health: &health}
}

type AdminGenerationModel struct {
	ID                    uuid.UUID `json:"id"`
	NameInWorker          string    `json:"name_in_worker"`
	ShortName             string    `json:"short_name"`
	IsActive              bool      `json:"is_active"`
	IsDefault             bool      `json:"is_default"`
	IsHidden              bool      `json:"is_hidden"`
	HasRunpodEndpoint     bool      `json:"has_runpod_endpoint"`
	RunpodActive          bool      `json:"runpod_active"`
	DisplayWeight         int32     `json:"display_weight"`
	DefaultWidth          int32     `json:"default_width"`
	DefaultHeight         int32     `json:"default_height"`
	DefaultInferenceSteps int32     `json:"default_inference_steps"`
	// Only set when the model was read with its schedulers.
	DefaultSchedulerID *uuid.UUID  `json:"default_scheduler_id,omitempty"`
	SchedulerIDs       []uuid.UUID `json:"scheduler_ids,omitempty"`
	CreatedAt          time.Time   `json:"created_at"`
	UpdatedAt          time.Time   `json:"updated_at"`
}

func toAdminGenerationModel(m *ent.GenerationModel) AdminGenerationModel {
	res := AdminGenerationModel{
		ID:                    m.ID,
		NameInWorker:          m.NameInWorker,
		ShortName:             m.ShortName,
		IsActive:              m.IsActive,
		IsDefault:             m.IsDefault,
		IsHidden:              m.IsHidden,
		HasRunpodEndpoint:     m.RunpodEndpoint != nil && *m.RunpodEndpoint != "",
		RunpodActive:          m.RunpodActive,
		DisplayWeight:         m.DisplayWeight,
		DefaultWidth:          m.DefaultWidth,
		DefaultHeight:         m.DefaultHeight,
		DefaultInferenceSteps: m.DefaultInferenceSteps,
		CreatedAt:             m.CreatedAt,
		UpdatedAt:             m.UpdatedAt,
	}
	if m.Edges.Schedulers != nil {
		res.DefaultSchedulerID = m.DefaultSchedulerID
		res.SchedulerIDs = make([]uuid.UUID, len(m.Edges.Schedulers))
		for i, s := range m.Edges.Schedulers {
			res.SchedulerIDs[i] = s.ID
		}
	}
	return res
}

// HTTP GET - every generation model, hidden and inactive ones included
func (c *RestAPI) HandleQueryGenerationModelsForAdmin(w http.ResponseWriter, r *http.Request) {
	if user, email := c.GetUserIDAndEmailIfAuthenticated(w, r); user == nil || email == "" {
		return
	}
	models, err := c.Repo.GetAllGenerationModelsForAdmin()
	if err != nil {
		log.Error("Error getting generation models", "err", err)
		responses.ErrInternalServerError(w, r, "An unknown error has occurred")
		return
	}
	res := make([]AdminGenerationModel, len(models))
	for i, m := range models {
		res[i] = toAdminGenerationModel(m)
	}
	render.Status(r, http.StatusOK)
	render.JSON(w, r, map[string]any{"models": res})
}

type UpdateGenerationModelRequest struct {
	ModelID               uuid.UUID   `json:"model_id"`
	IsActive              *bool       `json:"is_active,omitempty"`
	IsHidden              *bool       `json:"is_hidden,omitempty"`
	IsDefault             *bool       `json:"is_default,omitempty"`
	RunpodActive          *bool       `json:"runpod_active,omitempty"`
	DisplayWeight         *int32      `json:"display_weight,omitempty"`
	ShortName             *string     `json:"short_name,omitempty"`
	DefaultSchedulerID    *uuid.UUID  `json:"default_scheduler_id,omitempty"`
	SchedulerIDs          []uuid.UUID `json:"scheduler_ids,omitempty"`
	DefaultWidth          *int32      `json:"default_width,omitempty"`
	DefaultHeight         *int32      `json:"default_height,omitempty"`
	DefaultInferenceSteps *int32      `json:"default_inference_steps,omitempty"`
}

// HTTP PUT - change a generation model's availability, visibility, default
// flag, RunPod routing, display order, defaults or schedulers
func (c *RestAPI) HandleUpdateGenerationModelForAdmin(w http.ResponseWriter, r *http.Request) {
	if user, email := c.GetUserIDAndEmailIfAuthenticated(w, r); user == nil || email == "" {
		return
	}
	var req UpdateGenerationModelRequest
	if !decodeAdminBody(w, r, &req) {
		return
	}
	if req.ModelID == uuid.Nil {
		responses.ErrBadRequest(w, r, "model_id is required", "")
		return
	}
	if req.IsActive == nil && req.IsHidden == nil && req.IsDefault == nil && req.RunpodActive == nil && req.DisplayWeight == nil &&
		req.ShortName == nil && req.DefaultSchedulerID == nil && req.SchedulerIDs == nil &&
		req.DefaultWidth == nil && req.DefaultHeight == nil && req.DefaultInferenceSteps == nil {
		responses.ErrBadRequest(w, r, "nothing to update", "pass at least one field to change")
		return
	}
	if req.ShortName != nil {
		trimmed := strings.TrimSpace(*req.ShortName)
		if trimmed == "" {
			responses.ErrBadRequest(w, r, "short_name can't be empty", "")
			return
		}
		req.ShortName = &trimmed
	}
	if req.DefaultSchedulerID != nil && *req.DefaultSchedulerID == uuid.Nil {
		responses.ErrBadRequest(w, r, "default_scheduler_id can't be empty", "see list-schedulers")
		return
	}
	if !positive(req.DefaultWidth) || !positive(req.DefaultHeight) || !positive(req.DefaultInferenceSteps) {
		responses.ErrBadRequest(w, r, "default_width, default_height and default_inference_steps must be positive", "")
		return
	}
	updated, err := c.Repo.UpdateGenerationModel(req.ModelID, &repository.UpdateGenerationModelInput{
		IsActive:              req.IsActive,
		IsHidden:              req.IsHidden,
		IsDefault:             req.IsDefault,
		RunpodActive:          req.RunpodActive,
		DisplayWeight:         req.DisplayWeight,
		ShortName:             req.ShortName,
		DefaultSchedulerID:    req.DefaultSchedulerID,
		SchedulerIDs:          req.SchedulerIDs,
		DefaultWidth:          req.DefaultWidth,
		DefaultHeight:         req.DefaultHeight,
		DefaultInferenceSteps: req.DefaultInferenceSteps,
	})
	if err != nil {
		modelWriteFailed(w, r, err, "Generation model not found")
		return
	}
	c.refreshModelCache()
	render.Status(r, http.StatusOK)
	render.JSON(w, r, toAdminGenerationModel(updated))
}

// HTTP GET - audit trail of admin MCP tool calls, newest first
func (c *RestAPI) HandleQueryMcpAuditLogForAdmin(w http.ResponseWriter, r *http.Request) {
	if user, email := c.GetUserIDAndEmailIfAuthenticated(w, r); user == nil || email == "" {
		return
	}
	perPage, ok := parsePerPage(w, r, DEFAULT_PER_PAGE, MAX_PER_PAGE)
	if !ok {
		return
	}
	cursor, ok := parseTimeCursor(w, r)
	if !ok {
		return
	}
	userID, ok := parseUUIDParam(w, r, "user_id", false)
	if !ok {
		return
	}
	result, err := c.Repo.QueryMcpAuditLogs(perPage, cursor, userID, strings.TrimSpace(r.URL.Query().Get("tool")))
	if err != nil {
		log.Error("Error querying mcp audit log", "err", err)
		responses.ErrInternalServerError(w, r, "An unknown error has occurred")
		return
	}
	render.Status(r, http.StatusOK)
	render.JSON(w, r, result)
}
