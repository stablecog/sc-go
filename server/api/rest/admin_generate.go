package rest

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/go-chi/render"
	"github.com/google/uuid"
	"github.com/stablecog/sc-go/database/enttypes"
	"github.com/stablecog/sc-go/server/requests"
	"github.com/stablecog/sc-go/server/responses"
	"github.com/stablecog/sc-go/shared"
	"github.com/stablecog/sc-go/utils"
)

// AdminGenerateRequest is a single image generation an admin runs as
// themselves, e.g. to try a hidden or inactive model before users see it.
type AdminGenerateRequest struct {
	Prompt         string     `json:"prompt"`
	NegativePrompt string     `json:"negative_prompt,omitempty"`
	ModelId        *uuid.UUID `json:"model_id,omitempty"`
	SchedulerId    *uuid.UUID `json:"scheduler_id,omitempty"`
	Width          *int32     `json:"width,omitempty"`
	Height         *int32     `json:"height,omitempty"`
	GuidanceScale  *float32   `json:"guidance_scale,omitempty"`
	Seed           *int       `json:"seed,omitempty"`
}

// POST generate as the signed in admin. It runs through the same path as
// every generation (queue, worker, upload, webhook) and waits for the result,
// like the API token route. It makes one image, costs the admin one credit,
// is private and is never submitted to the gallery.
func (c *RestAPI) HandleCreateGenerationForAdmin(w http.ResponseWriter, r *http.Request) {
	user := c.GetUserIfAuthenticated(w, r)
	if user == nil {
		return
	}

	reqBody, _ := io.ReadAll(r.Body)
	var req AdminGenerateRequest
	if err := json.Unmarshal(reqBody, &req); err != nil {
		responses.ErrUnableToParseJson(w, r)
		return
	}
	if req.Prompt == "" {
		responses.ErrBadRequest(w, r, "prompt is required", "")
		return
	}
	if req.Width != nil && (*req.Width < 64 || *req.Width > shared.MAX_GENERATE_WIDTH) {
		responses.ErrBadRequest(w, r, fmt.Sprintf("width must be 64 to %d", shared.MAX_GENERATE_WIDTH), "")
		return
	}
	if req.Height != nil && (*req.Height < 64 || *req.Height > shared.MAX_GENERATE_HEIGHT) {
		responses.ErrBadRequest(w, r, fmt.Sprintf("height must be 64 to %d", shared.MAX_GENERATE_HEIGHT), "")
		return
	}
	if req.GuidanceScale != nil && (*req.GuidanceScale < 1 || *req.GuidanceScale > 20) {
		responses.ErrBadRequest(w, r, "guidance_scale must be 1 to 20", "")
		return
	}

	// Super admins skip the request validation, so check the model it would have.
	if req.ModelId != nil && shared.GetCache().GetGenerationModelByID(*req.ModelId) == nil {
		responses.ErrBadRequest(w, r, fmt.Sprintf("unknown model_id %s", req.ModelId), "")
		return
	}

	generateReq := requests.CreateGenerationRequest{
		Prompt:          req.Prompt,
		NegativePrompt:  req.NegativePrompt,
		ModelId:         req.ModelId,
		SchedulerId:     req.SchedulerId,
		Width:           req.Width,
		Height:          req.Height,
		GuidanceScale:   req.GuidanceScale,
		Seed:            req.Seed,
		NumOutputs:      utils.ToPtr[int32](1),
		SubmitToGallery: false,
		ProcessType:     shared.GENERATE,
	}

	generation, initSettings, workerErr := c.SCWorker.CreateGeneration(
		enttypes.SourceTypeInternal,
		r,
		user,
		nil,
		c.Clip,
		generateReq,
	)
	if workerErr != nil {
		errResp := responses.ApiFailedResponse{Error: workerErr.Err.Error()}
		if initSettings != nil {
			errResp.Settings = initSettings
		}
		render.Status(r, workerErr.StatusCode)
		render.JSON(w, r, errResp)
		return
	}

	render.Status(r, http.StatusOK)
	render.JSON(w, r, generation)
}
