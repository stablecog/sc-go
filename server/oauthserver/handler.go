package oauthserver

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
	"github.com/stablecog/sc-go/log"
)

// The OAuth endpoints MCP clients talk to. They are plain net/http: the token
// endpoint speaks RFC 6749 form bodies and error JSON, and authorize answers
// with redirects.

const (
	registerBodyLimit = 8 << 10
	tokenBodyLimit    = 8 << 10
	rateWindow        = time.Minute
	registerPerMinute = 10
	authorizePerMin   = 30
	tokenPerMinute    = 60
)

// RateLimit builds a rate limiting middleware: n requests per window, counted
// under key.
type RateLimit func(n int, key string, window time.Duration) func(http.Handler) http.Handler

type Handler struct {
	svc *Service
}

func NewHandler(svc *Service) *Handler {
	return &Handler{svc: svc}
}

func (h *Handler) Mount(r chi.Router, limit RateLimit) {
	resourceMetadata := auth.ProtectedResourceMetadataHandler(&oauthex.ProtectedResourceMetadata{
		Resource:               h.svc.Resource(),
		ResourceName:           "Stablecog Admin",
		AuthorizationServers:   []string{h.svc.Issuer()},
		BearerMethodsSupported: []string{"header"},
	})
	r.Get("/.well-known/oauth-authorization-server", h.Metadata)
	r.Method(http.MethodGet, "/.well-known/oauth-protected-resource", resourceMetadata)
	// RFC 9728 path form, which some clients try first.
	r.Method(http.MethodGet, "/.well-known/oauth-protected-resource/mcp", resourceMetadata)
	r.With(limit(registerPerMinute, "oauth-register", rateWindow)).Post("/oauth/register", h.Register)
	r.With(limit(authorizePerMin, "oauth-authorize", rateWindow)).Get("/oauth/authorize", h.Authorize)
	r.With(limit(tokenPerMinute, "oauth-token", rateWindow)).Post("/oauth/token", h.Token)
}

func (h *Handler) Metadata(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, NewAuthorizationServerMetadata(h.svc.Issuer()))
}

func (h *Handler) Register(w http.ResponseWriter, r *http.Request) {
	var reg ClientRegistration
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, registerBodyLimit)).Decode(&reg); err != nil {
		WriteJSON(w, InvalidClientMetadata("body must be a json client metadata object"))
		return
	}
	resp, err := h.svc.RegisterClient(&reg)
	if err != nil {
		h.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, resp)
}

func (h *Handler) Authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	req := &AuthorizeRequest{
		ResponseType:        q.Get("response_type"),
		ClientID:            q.Get("client_id"),
		RedirectURI:         q.Get("redirect_uri"),
		State:               q.Get("state"),
		CodeChallenge:       q.Get("code_challenge"),
		CodeChallengeMethod: q.Get("code_challenge_method"),
		Resource:            q.Get("resource"),
		Scope:               q.Get("scope"),
	}
	w.Header().Set("Cache-Control", "no-store")
	if _, err := h.svc.ValidateAuthorize(r.Context(), req); err != nil {
		var oauthErr *Error
		if errors.As(err, &oauthErr) && oauthErr.Redirectable {
			http.Redirect(w, r, h.svc.ErrorRedirect(req.RedirectURI, req.State, oauthErr), http.StatusFound)
			return
		}
		h.writeError(w, err)
		return
	}
	http.Redirect(w, r, h.svc.ConsentRedirect(req), http.StatusFound)
}

func (h *Handler) Token(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, tokenBodyLimit)
	if err := r.ParseForm(); err != nil {
		WriteJSON(w, InvalidRequest("body must be application/x-www-form-urlencoded"))
		return
	}
	var (
		resp *TokenResponse
		err  error
	)
	switch r.PostForm.Get("grant_type") {
	case "authorization_code":
		resp, err = h.svc.ExchangeCode(&CodeExchangeInput{
			ClientID:     r.PostForm.Get("client_id"),
			Code:         r.PostForm.Get("code"),
			RedirectURI:  r.PostForm.Get("redirect_uri"),
			CodeVerifier: r.PostForm.Get("code_verifier"),
			Resource:     r.PostForm.Get("resource"),
		})
	case "refresh_token":
		resp, err = h.svc.Refresh(&RefreshInput{
			ClientID:     r.PostForm.Get("client_id"),
			RefreshToken: r.PostForm.Get("refresh_token"),
		})
	default:
		err = UnsupportedGrantType()
	}
	if err != nil {
		h.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (h *Handler) writeError(w http.ResponseWriter, err error) {
	var oauthErr *Error
	if errors.As(err, &oauthErr) {
		WriteJSON(w, oauthErr)
		return
	}
	log.Errorf("oauth: %v", err)
	WriteJSON(w, ServerError())
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
