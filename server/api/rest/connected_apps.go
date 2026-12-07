package rest

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/go-chi/render"
	"github.com/google/uuid"
	"github.com/stablecog/sc-go/log"
	"github.com/stablecog/sc-go/server/oauthserver"
	"github.com/stablecog/sc-go/server/responses"
)

// Connected apps are the MCP clients an admin authorized. These routes serve
// the web app's consent page and the list on the account page. They sit behind
// the session middleware, which only accepts Supabase sessions, so an MCP
// access token can never approve or revoke anything.

const connectedAppsBodyLimit = 16 << 10

func (c *RestAPI) writeConnectedAppError(w http.ResponseWriter, r *http.Request, err error) {
	var oauthErr *oauthserver.Error
	switch {
	case errors.As(err, &oauthErr):
		responses.ErrBadRequest(w, r, oauthErr.Code, oauthErr.Description)
	case errors.Is(err, oauthserver.ErrNotAdmin):
		responses.ErrForbiddenWithDescription(w, r, err.Error())
	case errors.Is(err, oauthserver.ErrGrantNotFound):
		responses.ErrNotFound(w, r, err.Error())
	default:
		log.Error("Error in connected apps", "err", err)
		responses.ErrInternalServerError(w, r, "An unknown error has occurred")
	}
}

// HTTP GET - who is asking for access, for the consent page
func (c *RestAPI) HandleGetConnectedAppClient(w http.ResponseWriter, r *http.Request) {
	if user := c.GetUserIfAuthenticated(w, r); user == nil {
		return
	}
	info, err := c.OAuth.ClientInfo(r.Context(), r.URL.Query().Get("client_id"), r.URL.Query().Get("redirect_uri"))
	if err != nil {
		c.writeConnectedAppError(w, r, err)
		return
	}
	render.Status(r, http.StatusOK)
	render.JSON(w, r, info)
}

// HTTP POST - approve the authorization request, answering where to send the browser
func (c *RestAPI) HandleApproveConnectedApp(w http.ResponseWriter, r *http.Request) {
	user := c.GetUserIfAuthenticated(w, r)
	if user == nil {
		return
	}
	var input oauthserver.ApproveInput
	if err := json.NewDecoder(io.LimitReader(r.Body, connectedAppsBodyLimit)).Decode(&input); err != nil {
		responses.ErrUnableToParseJson(w, r)
		return
	}
	res, err := c.OAuth.Approve(r.Context(), user.ID, &input)
	if err != nil {
		c.writeConnectedAppError(w, r, err)
		return
	}
	render.Status(r, http.StatusOK)
	render.JSON(w, r, res)
}

// HTTP POST - deny the authorization request, answering where to send the browser
func (c *RestAPI) HandleDenyConnectedApp(w http.ResponseWriter, r *http.Request) {
	if user := c.GetUserIfAuthenticated(w, r); user == nil {
		return
	}
	var input oauthserver.DenyInput
	if err := json.NewDecoder(io.LimitReader(r.Body, connectedAppsBodyLimit)).Decode(&input); err != nil {
		responses.ErrUnableToParseJson(w, r)
		return
	}
	res, err := c.OAuth.Deny(r.Context(), &input)
	if err != nil {
		c.writeConnectedAppError(w, r, err)
		return
	}
	render.Status(r, http.StatusOK)
	render.JSON(w, r, res)
}

// HTTP GET - the caller's connected apps, newest first
func (c *RestAPI) HandleListConnectedApps(w http.ResponseWriter, r *http.Request) {
	user := c.GetUserIfAuthenticated(w, r)
	if user == nil {
		return
	}
	apps, err := c.OAuth.ListGrants(user.ID)
	if err != nil {
		c.writeConnectedAppError(w, r, err)
		return
	}
	render.Status(r, http.StatusOK)
	render.JSON(w, r, map[string]any{"connected_apps": apps})
}

type RevokeConnectedAppRequest struct {
	ID uuid.UUID `json:"id"`
}

// HTTP DELETE - revoke one of the caller's connected apps; it loses access at once
func (c *RestAPI) HandleRevokeConnectedApp(w http.ResponseWriter, r *http.Request) {
	user := c.GetUserIfAuthenticated(w, r)
	if user == nil {
		return
	}
	var req RevokeConnectedAppRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, connectedAppsBodyLimit)).Decode(&req); err != nil {
		responses.ErrUnableToParseJson(w, r)
		return
	}
	if err := c.OAuth.RevokeGrant(user.ID, req.ID); err != nil {
		c.writeConnectedAppError(w, r, err)
		return
	}
	render.Status(r, http.StatusOK)
	render.JSON(w, r, map[string]any{"revoked": true})
}
