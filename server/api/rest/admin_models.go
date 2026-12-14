package rest

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/render"
	"github.com/google/uuid"
	"github.com/stablecog/sc-go/database/ent"
	"github.com/stablecog/sc-go/database/repository"
	"github.com/stablecog/sc-go/log"
	"github.com/stablecog/sc-go/server/responses"
)

// Admin routes that add and remove generation and upscale models. Every one
// of them is also an MCP tool (see server/mcp/tools.go).

// decodeAdminBody reads a small JSON body, answering 400 itself on failure.
func decodeAdminBody(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(v); err != nil {
		responses.ErrUnableToParseJson(w, r)
		return false
	}
	return true
}

// modelWriteFailed answers the errors creating or removing a model can end in.
func modelWriteFailed(w http.ResponseWriter, r *http.Request, err error, notFound string) {
	var unknownScheduler *repository.ErrUnknownScheduler
	switch {
	case ent.IsNotFound(err):
		responses.ErrNotFound(w, r, notFound)
	case errors.As(err, &unknownScheduler):
		responses.ErrBadRequest(w, r, unknownScheduler.Error(), "see list-schedulers")
	case errors.Is(err, repository.ErrModelNameTaken), errors.Is(err, repository.ErrModelIsDefault),
		errors.Is(err, repository.ErrModelHasHistory), errors.Is(err, repository.ErrSchedulerNameTaken),
		errors.Is(err, repository.ErrSchedulerIsDefault), errors.Is(err, repository.ErrSchedulerInUse):
		responses.ErrConflict(w, r, err.Error())
	case ent.IsConstraintError(err):
		responses.ErrConflict(w, r, "one with this id already exists")
	default:
		log.Error("Error writing model", "err", err)
		responses.ErrInternalServerError(w, r, "An unknown error has occurred")
	}
}

// refreshModelCache makes this instance see a model change at once; the
// others see it on their next cache refresh.
func (c *RestAPI) refreshModelCache() {
	if err := c.Repo.UpdateCache(); err != nil {
		log.Error("Error refreshing cache after model change", "err", err)
	}
}

type CreateGenerationModelRequest struct {
	ID                    *uuid.UUID  `json:"id,omitempty"`
	NameInWorker          string      `json:"name_in_worker"`
	ShortName             string      `json:"short_name"`
	DefaultSchedulerID    uuid.UUID   `json:"default_scheduler_id"`
	SchedulerIDs          []uuid.UUID `json:"scheduler_ids,omitempty"`
	DefaultWidth          *int32      `json:"default_width,omitempty"`
	DefaultHeight         *int32      `json:"default_height,omitempty"`
	DefaultInferenceSteps *int32      `json:"default_inference_steps,omitempty"`
	DisplayWeight         *int32      `json:"display_weight,omitempty"`
	IsActive              *bool       `json:"is_active,omitempty"`
	IsHidden              *bool       `json:"is_hidden,omitempty"`
}

func positive(v *int32) bool { return v == nil || *v > 0 }

// HTTP POST - add a generation model. It starts active but hidden unless told
// otherwise, so it can be tried by ID before anyone sees it.
func (c *RestAPI) HandleCreateGenerationModelForAdmin(w http.ResponseWriter, r *http.Request) {
	if user, email := c.GetUserIDAndEmailIfAuthenticated(w, r); user == nil || email == "" {
		return
	}
	var req CreateGenerationModelRequest
	if !decodeAdminBody(w, r, &req) {
		return
	}
	req.NameInWorker = strings.TrimSpace(req.NameInWorker)
	req.ShortName = strings.TrimSpace(req.ShortName)
	if req.NameInWorker == "" || req.ShortName == "" {
		responses.ErrBadRequest(w, r, "name_in_worker and short_name are required", "")
		return
	}
	if req.DefaultSchedulerID == uuid.Nil {
		responses.ErrBadRequest(w, r, "default_scheduler_id is required", "see list-schedulers")
		return
	}
	if !positive(req.DefaultWidth) || !positive(req.DefaultHeight) || !positive(req.DefaultInferenceSteps) {
		responses.ErrBadRequest(w, r, "default_width, default_height and default_inference_steps must be positive", "")
		return
	}
	isActive, isHidden := true, true
	if req.IsActive != nil {
		isActive = *req.IsActive
	}
	if req.IsHidden != nil {
		isHidden = *req.IsHidden
	}
	created, err := c.Repo.CreateGenerationModel(&repository.CreateGenerationModelInput{
		ID:                    req.ID,
		NameInWorker:          req.NameInWorker,
		ShortName:             req.ShortName,
		DefaultSchedulerID:    req.DefaultSchedulerID,
		SchedulerIDs:          req.SchedulerIDs,
		DefaultWidth:          req.DefaultWidth,
		DefaultHeight:         req.DefaultHeight,
		DefaultInferenceSteps: req.DefaultInferenceSteps,
		DisplayWeight:         req.DisplayWeight,
		IsActive:              isActive,
		IsHidden:              isHidden,
	})
	if err != nil {
		modelWriteFailed(w, r, err, "Generation model not found")
		return
	}
	c.refreshModelCache()
	render.Status(r, http.StatusOK)
	render.JSON(w, r, toAdminGenerationModel(created))
}

type DeleteModelRequest struct {
	ModelID uuid.UUID `json:"model_id"`
}

// HTTP DELETE - remove a generation model that has never been used
func (c *RestAPI) HandleDeleteGenerationModelForAdmin(w http.ResponseWriter, r *http.Request) {
	if user, email := c.GetUserIDAndEmailIfAuthenticated(w, r); user == nil || email == "" {
		return
	}
	var req DeleteModelRequest
	if !decodeAdminBody(w, r, &req) {
		return
	}
	if req.ModelID == uuid.Nil {
		responses.ErrBadRequest(w, r, "model_id is required", "")
		return
	}
	if err := c.Repo.DeleteGenerationModel(req.ModelID); err != nil {
		modelWriteFailed(w, r, err, "Generation model not found")
		return
	}
	c.refreshModelCache()
	render.Status(r, http.StatusOK)
	render.JSON(w, r, map[string]any{"deleted": req.ModelID})
}

type AdminScheduler struct {
	ID           uuid.UUID `json:"id"`
	NameInWorker string    `json:"name_in_worker"`
	IsActive     bool      `json:"is_active"`
	IsDefault    bool      `json:"is_default"`
	IsHidden     bool      `json:"is_hidden"`
}

// HTTP GET - every scheduler, for choosing a new model's schedulers
func (c *RestAPI) HandleQuerySchedulersForAdmin(w http.ResponseWriter, r *http.Request) {
	if user, email := c.GetUserIDAndEmailIfAuthenticated(w, r); user == nil || email == "" {
		return
	}
	schedulers, err := c.Repo.GetAllSchedulers()
	if err != nil {
		log.Error("Error getting schedulers", "err", err)
		responses.ErrInternalServerError(w, r, "An unknown error has occurred")
		return
	}
	res := make([]AdminScheduler, len(schedulers))
	for i, s := range schedulers {
		res[i] = AdminScheduler{ID: s.ID, NameInWorker: s.NameInWorker, IsActive: s.IsActive, IsDefault: s.IsDefault, IsHidden: s.IsHidden}
	}
	render.Status(r, http.StatusOK)
	render.JSON(w, r, map[string]any{"schedulers": res})
}

type CreateSchedulerRequest struct {
	ID           *uuid.UUID `json:"id,omitempty"`
	NameInWorker string     `json:"name_in_worker"`
	IsActive     *bool      `json:"is_active,omitempty"`
	IsHidden     *bool      `json:"is_hidden,omitempty"`
}

// HTTP POST - add a scheduler. Models offer it once it's among their schedulers.
func (c *RestAPI) HandleCreateSchedulerForAdmin(w http.ResponseWriter, r *http.Request) {
	if user, email := c.GetUserIDAndEmailIfAuthenticated(w, r); user == nil || email == "" {
		return
	}
	var req CreateSchedulerRequest
	if !decodeAdminBody(w, r, &req) {
		return
	}
	req.NameInWorker = strings.TrimSpace(req.NameInWorker)
	if req.NameInWorker == "" {
		responses.ErrBadRequest(w, r, "name_in_worker is required", "")
		return
	}
	isActive, isHidden := true, false
	if req.IsActive != nil {
		isActive = *req.IsActive
	}
	if req.IsHidden != nil {
		isHidden = *req.IsHidden
	}
	created, err := c.Repo.CreateScheduler(&repository.CreateSchedulerInput{
		ID: req.ID, NameInWorker: req.NameInWorker, IsActive: isActive, IsHidden: isHidden,
	})
	if err != nil {
		modelWriteFailed(w, r, err, "Scheduler not found")
		return
	}
	c.refreshModelCache()
	render.Status(r, http.StatusOK)
	render.JSON(w, r, AdminScheduler{ID: created.ID, NameInWorker: created.NameInWorker, IsActive: created.IsActive, IsDefault: created.IsDefault, IsHidden: created.IsHidden})
}

type DeleteSchedulerRequest struct {
	SchedulerID uuid.UUID `json:"scheduler_id"`
}

// HTTP DELETE - remove a scheduler no generation or model uses
func (c *RestAPI) HandleDeleteSchedulerForAdmin(w http.ResponseWriter, r *http.Request) {
	if user, email := c.GetUserIDAndEmailIfAuthenticated(w, r); user == nil || email == "" {
		return
	}
	var req DeleteSchedulerRequest
	if !decodeAdminBody(w, r, &req) {
		return
	}
	if req.SchedulerID == uuid.Nil {
		responses.ErrBadRequest(w, r, "scheduler_id is required", "")
		return
	}
	if err := c.Repo.DeleteScheduler(req.SchedulerID); err != nil {
		modelWriteFailed(w, r, err, "Scheduler not found")
		return
	}
	c.refreshModelCache()
	render.Status(r, http.StatusOK)
	render.JSON(w, r, map[string]any{"deleted": req.SchedulerID})
}

type AdminUpscaleModel struct {
	ID                uuid.UUID `json:"id"`
	NameInWorker      string    `json:"name_in_worker"`
	IsActive          bool      `json:"is_active"`
	IsDefault         bool      `json:"is_default"`
	IsHidden          bool      `json:"is_hidden"`
	HasRunpodEndpoint bool      `json:"has_runpod_endpoint"`
	RunpodActive      bool      `json:"runpod_active"`
	CreatedAt         time.Time `json:"created_at"`
	UpdatedAt         time.Time `json:"updated_at"`
}

func toAdminUpscaleModel(m *ent.UpscaleModel) AdminUpscaleModel {
	return AdminUpscaleModel{
		ID:                m.ID,
		NameInWorker:      m.NameInWorker,
		IsActive:          m.IsActive,
		IsDefault:         m.IsDefault,
		IsHidden:          m.IsHidden,
		HasRunpodEndpoint: m.RunpodEndpoint != nil && *m.RunpodEndpoint != "",
		RunpodActive:      m.RunpodActive,
		CreatedAt:         m.CreatedAt,
		UpdatedAt:         m.UpdatedAt,
	}
}

// HTTP GET - every upscale model, hidden and inactive ones included
func (c *RestAPI) HandleQueryUpscaleModelsForAdmin(w http.ResponseWriter, r *http.Request) {
	if user, email := c.GetUserIDAndEmailIfAuthenticated(w, r); user == nil || email == "" {
		return
	}
	models, err := c.Repo.GetAllUpscaleModelsForAdmin()
	if err != nil {
		log.Error("Error getting upscale models", "err", err)
		responses.ErrInternalServerError(w, r, "An unknown error has occurred")
		return
	}
	res := make([]AdminUpscaleModel, len(models))
	for i, m := range models {
		res[i] = toAdminUpscaleModel(m)
	}
	render.Status(r, http.StatusOK)
	render.JSON(w, r, map[string]any{"models": res})
}

type CreateUpscaleModelRequest struct {
	ID           *uuid.UUID `json:"id,omitempty"`
	NameInWorker string     `json:"name_in_worker"`
	IsActive     *bool      `json:"is_active,omitempty"`
	IsHidden     *bool      `json:"is_hidden,omitempty"`
}

// HTTP POST - add an upscale model, active but hidden unless told otherwise
func (c *RestAPI) HandleCreateUpscaleModelForAdmin(w http.ResponseWriter, r *http.Request) {
	if user, email := c.GetUserIDAndEmailIfAuthenticated(w, r); user == nil || email == "" {
		return
	}
	var req CreateUpscaleModelRequest
	if !decodeAdminBody(w, r, &req) {
		return
	}
	req.NameInWorker = strings.TrimSpace(req.NameInWorker)
	if req.NameInWorker == "" {
		responses.ErrBadRequest(w, r, "name_in_worker is required", "")
		return
	}
	isActive, isHidden := true, true
	if req.IsActive != nil {
		isActive = *req.IsActive
	}
	if req.IsHidden != nil {
		isHidden = *req.IsHidden
	}
	created, err := c.Repo.CreateUpscaleModel(&repository.CreateUpscaleModelInput{
		ID: req.ID, NameInWorker: req.NameInWorker, IsActive: isActive, IsHidden: isHidden,
	})
	if err != nil {
		modelWriteFailed(w, r, err, "Upscale model not found")
		return
	}
	c.refreshModelCache()
	render.Status(r, http.StatusOK)
	render.JSON(w, r, toAdminUpscaleModel(created))
}

type UpdateUpscaleModelRequest struct {
	ModelID   uuid.UUID `json:"model_id"`
	IsActive  *bool     `json:"is_active,omitempty"`
	IsHidden  *bool     `json:"is_hidden,omitempty"`
	IsDefault *bool     `json:"is_default,omitempty"`
}

// HTTP PUT - change an upscale model's availability, visibility or default flag
func (c *RestAPI) HandleUpdateUpscaleModelForAdmin(w http.ResponseWriter, r *http.Request) {
	if user, email := c.GetUserIDAndEmailIfAuthenticated(w, r); user == nil || email == "" {
		return
	}
	var req UpdateUpscaleModelRequest
	if !decodeAdminBody(w, r, &req) {
		return
	}
	if req.ModelID == uuid.Nil {
		responses.ErrBadRequest(w, r, "model_id is required", "")
		return
	}
	if req.IsActive == nil && req.IsHidden == nil && req.IsDefault == nil {
		responses.ErrBadRequest(w, r, "nothing to update", "pass at least one of is_active, is_hidden or is_default")
		return
	}
	updated, err := c.Repo.UpdateUpscaleModel(req.ModelID, &repository.UpdateUpscaleModelInput{
		IsActive: req.IsActive, IsHidden: req.IsHidden, IsDefault: req.IsDefault,
	})
	if err != nil {
		modelWriteFailed(w, r, err, "Upscale model not found")
		return
	}
	c.refreshModelCache()
	render.Status(r, http.StatusOK)
	render.JSON(w, r, toAdminUpscaleModel(updated))
}

// HTTP DELETE - remove an upscale model that has never been used
func (c *RestAPI) HandleDeleteUpscaleModelForAdmin(w http.ResponseWriter, r *http.Request) {
	if user, email := c.GetUserIDAndEmailIfAuthenticated(w, r); user == nil || email == "" {
		return
	}
	var req DeleteModelRequest
	if !decodeAdminBody(w, r, &req) {
		return
	}
	if req.ModelID == uuid.Nil {
		responses.ErrBadRequest(w, r, "model_id is required", "")
		return
	}
	if err := c.Repo.DeleteUpscaleModel(req.ModelID); err != nil {
		modelWriteFailed(w, r, err, "Upscale model not found")
		return
	}
	c.refreshModelCache()
	render.Status(r, http.StatusOK)
	render.JSON(w, r, map[string]any{"deleted": req.ModelID})
}
