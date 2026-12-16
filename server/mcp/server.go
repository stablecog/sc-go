// Package mcp serves Stablecog's admin MCP server at /mcp. Its tools are
// admin REST routes, called in process through the API router with the
// verified admin as the caller, so a tool validates, authorizes and answers
// exactly like its route. Clients authenticate with OAuth (see
// server/oauthserver); admins manage the connections in the web app.
package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stablecog/sc-go/database/ent/oauthgrant"
	"github.com/stablecog/sc-go/database/repository"
	"github.com/stablecog/sc-go/log"
	"github.com/stablecog/sc-go/server/middleware"
	"github.com/stablecog/sc-go/server/oauthserver"
)

const (
	maxRequestBodyBytes = 1 << 20
	requestsPerMinute   = 600
	maxAuditArguments   = 4 << 10
	callerExtraKey      = "caller"

	instructions = `Stablecog is an AI image generation app. This server is for its admins: moderating the public gallery, supporting and banning users, and watching the generation system.

Call whoami first. It names the signed in admin, their roles and this connection's access. Gallery admins only get the gallery tools (list-generations, get-generation, review-gallery); super admins get everything. A read only connection has no tools that change anything; the admin can reconnect with read and write access on the consent page.

Gallery moderation: users submit generation outputs to the public gallery. list-generations with gallery_status=submitted is the review queue; review-gallery sets outputs to approved (shown in the gallery) or rejected. get-generation shows one output in full.

Users: list-users searches by email, username or ID; get-user shows one user's subscription, credits, roles, ban state, usage counts and API tokens; list-user-operations shows what they generated and what it cost. gift-credits adds a pack from list-credit-types. ban-users and ban-domains lock people out and, with delete_data, delete their data 24 hours later; unbanning before then cancels the deletion. ban-domains also bans every existing user on the domain.

System: get-system-health shows the generation backend (sc-worker or runpod-serverless), worker health, the queue and RunPod endpoints. get-stats summarizes users and activity over a window. list-generation-models and update-generation-model control which models are available and where they run. query-logs reads the services' logs from Loki; list-log-sources lists the applications and workers to filter by.

Models: create-generation-model and create-upscale-model add a model the worker already serves; it starts hidden so it can be tried by ID with create-generation, which makes one image as the signed in admin and waits for it, then update-generation-model or update-upscale-model shows it or makes it the default. list-schedulers gives the scheduler IDs a generation model needs, create-scheduler adds one the worker supports, and update-generation-model changes a model's schedulers and defaults. delete-scheduler only deletes a scheduler nothing uses. delete-generation-model and delete-upscale-model only delete models that were never used, since deleting a model deletes its history; retire a used model by setting is_active false and is_hidden true.

Lists page with cursor: pass the next value of the previous page. Tools that ban, delete or switch the backend affect real users at once, so state what will happen and get the user's confirmation before calling them. Every tool call is recorded in an audit log (list-mcp-audit-log).`
)

type Options struct {
	OAuth *oauthserver.Service
	Repo  *repository.Repository
	// Router serves the admin routes tool calls are dispatched to.
	Router  http.Handler
	Version string
}

type Server struct {
	handler http.Handler
	tools   []*tool
}

func New(opts Options) *Server {
	tools := allTools()
	servers := &serverSet{
		version: opts.Version,
		tools:   tools,
		dispatch: &dispatcher{
			router: opts.Router,
			repo:   opts.Repo,
		},
		servers: map[string]*mcp.Server{},
	}

	streamable := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		c, ok := callerOf(auth.TokenInfoFromContext(r.Context()))
		if !ok {
			// Unreachable behind RequireBearerToken; offer nothing.
			return servers.serverFor(&caller{ReadOnly: true})
		}
		return servers.serverFor(c)
	}, &mcp.StreamableHTTPOptions{
		Stateless:           true,
		JSONResponse:        true,
		MaxRequestBodyBytes: maxRequestBodyBytes,
	})

	handler := auth.RequireBearerToken(newVerifier(opts.OAuth, opts.Repo), &auth.RequireBearerTokenOptions{
		ResourceMetadataURL: oauthserver.ResourceMetadataURL(opts.OAuth.Issuer()),
	})(streamable)

	return &Server{handler: handler, tools: tools}
}

func (s *Server) Mount(r chi.Router, limit oauthserver.RateLimit) {
	r.With(limit(requestsPerMinute, "mcp", time.Minute)).Handle("/mcp", s.handler)
}

// caller is the verified admin behind a request.
type caller struct {
	UserID     uuid.UUID
	GrantID    uuid.UUID
	ClientName string
	ReadOnly   bool
	SuperAdmin bool
}

func (c *caller) key() string {
	return fmt.Sprintf("ro=%t,super=%t", c.ReadOnly, c.SuperAdmin)
}

// serverSet keeps one MCP server per kind of caller, each offering only the
// tools that caller may use. The admin routes check again on every call.
type serverSet struct {
	version  string
	tools    []*tool
	dispatch *dispatcher
	mu       sync.Mutex
	servers  map[string]*mcp.Server
}

func (s *serverSet) serverFor(c *caller) *mcp.Server {
	key := c.key()
	s.mu.Lock()
	defer s.mu.Unlock()
	if server, ok := s.servers[key]; ok {
		return server
	}
	server := mcp.NewServer(&mcp.Implementation{Name: "stablecog-admin", Title: "Stablecog Admin", Version: s.version}, &mcp.ServerOptions{
		Instructions: instructions,
	})
	for _, t := range s.tools {
		if t.offeredTo(c) {
			server.AddTool(t.definition, s.dispatch.handlerFor(t))
		}
	}
	s.servers[key] = server
	return server
}

// newVerifier accepts OAuth access tokens of admins. The SDK middleware
// answers 401 for errors wrapping auth.ErrInvalidToken.
func newVerifier(svc *oauthserver.Service, repo *repository.Repository) auth.TokenVerifier {
	return func(ctx context.Context, token string, _ *http.Request) (*auth.TokenInfo, error) {
		stored, err := svc.VerifyAccessToken(token)
		if errors.Is(err, oauthserver.ErrInvalidAccessToken) {
			return nil, fmt.Errorf("%w: %v", auth.ErrInvalidToken, err)
		}
		if err != nil {
			return nil, err
		}
		grant := stored.Edges.Grant

		user, err := repo.GetUser(grant.UserID)
		if err != nil {
			return nil, err
		}
		if user == nil || user.BannedAt != nil {
			return nil, fmt.Errorf("%w: user is not allowed", auth.ErrInvalidToken)
		}
		roles, err := repo.GetRoles(grant.UserID)
		if err != nil {
			return nil, err
		}
		if !oauthserver.IsAdminRole(roles) {
			return nil, fmt.Errorf("%w: user is no longer an admin", auth.ErrInvalidToken)
		}
		c := &caller{
			UserID:     grant.UserID,
			GrantID:    grant.ID,
			ClientName: grant.ClientName,
			ReadOnly:   grant.Access != oauthgrant.AccessWrite,
		}
		for _, role := range roles {
			if role == "SUPER_ADMIN" {
				c.SuperAdmin = true
			}
		}
		return &auth.TokenInfo{
			UserID:     grant.UserID.String(),
			Expiration: stored.ExpiresAt,
			Extra:      map[string]any{callerExtraKey: c},
		}, nil
	}
}

func callerOf(info *auth.TokenInfo) (*caller, bool) {
	if info == nil {
		return nil, false
	}
	c, ok := info.Extra[callerExtraKey].(*caller)
	return c, ok && c != nil
}

type dispatcher struct {
	router http.Handler
	repo   *repository.Repository
}

// Headers the API reads the client IP from, passed on so IP bans and logs
// see the MCP client's address.
var forwardedHeaders = []string{"CF-Connecting-IP", "X-Forwarded-For", "X-Real-IP", "User-Agent"}

// handlerFor runs a tool call as a request to the tool's admin route. The
// request carries the verified caller instead of a credential.
func (d *dispatcher) handlerFor(t *tool) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		c, ok := callerOf(req.Extra.TokenInfo)
		if !ok {
			return nil, fmt.Errorf("mcp: tool call without a verified caller")
		}
		started := time.Now()

		args, err := t.arguments(req.Params.Arguments)
		if err != nil {
			d.audit(c, t, req.Params.Arguments, http.StatusBadRequest, started)
			return errorResult(err.Error()), nil
		}
		httpReq, err := t.request(args)
		if err != nil {
			return errorResult(err.Error()), nil
		}
		if req.Extra.Header != nil {
			for _, name := range forwardedHeaders {
				if value := req.Extra.Header.Get(name); value != "" {
					httpReq.Header.Set(name, value)
				}
			}
		}
		// The call arrived through the router at /mcp, so routing state of that
		// request must not leak into this one.
		ctx = context.WithValue(ctx, chi.RouteCtxKey, chi.NewRouteContext())
		ctx = middleware.WithMCPCaller(ctx, &middleware.MCPCaller{
			UserID:     c.UserID,
			GrantID:    c.GrantID,
			ClientName: c.ClientName,
			ReadOnly:   c.ReadOnly,
		})
		httpReq = httpReq.WithContext(ctx)
		// Request logs show these as the host and remote address of tool calls.
		httpReq.Host = "mcp"
		httpReq.RemoteAddr = "mcp:" + t.definition.Name
		httpReq.RequestURI = httpReq.URL.RequestURI()

		rec := &responseRecorder{header: http.Header{}, status: http.StatusOK}
		d.router.ServeHTTP(rec, httpReq)

		log.Infof("mcp: tool=%s user=%s grant=%s status=%d", t.definition.Name, c.UserID, c.GrantID, rec.status)
		d.audit(c, t, req.Params.Arguments, rec.status, started)

		text := strings.TrimSpace(rec.body.String())
		if text == "" {
			text = http.StatusText(rec.status)
		}
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: text}},
			IsError: rec.status >= http.StatusBadRequest,
		}, nil
	}
}

func (d *dispatcher) audit(c *caller, t *tool, arguments json.RawMessage, status int, started time.Time) {
	args := compactJSON(arguments)
	if len(args) > maxAuditArguments {
		args = args[:maxAuditArguments] + "…"
	}
	if err := d.repo.CreateMcpAuditLog(&repository.CreateMcpAuditLogInput{
		UserID:     c.UserID,
		GrantID:    c.GrantID,
		ClientName: c.ClientName,
		Tool:       t.definition.Name,
		Arguments:  args,
		Status:     status,
		DurationMs: int(time.Since(started).Milliseconds()),
	}); err != nil {
		log.Error("mcp: write audit log", "err", err)
	}
}

func compactJSON(raw json.RawMessage) string {
	if len(bytes.TrimSpace(raw)) == 0 {
		return "{}"
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err != nil {
		return string(raw)
	}
	return buf.String()
}

func errorResult(message string) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: message}},
		IsError: true,
	}
}

type responseRecorder struct {
	header http.Header
	body   bytes.Buffer
	status int
	wrote  bool
}

func (r *responseRecorder) Header() http.Header { return r.header }

func (r *responseRecorder) WriteHeader(status int) {
	if r.wrote {
		return
	}
	r.status = status
	r.wrote = true
}

func (r *responseRecorder) Write(p []byte) (int, error) {
	if !r.wrote {
		r.WriteHeader(http.StatusOK)
	}
	return r.body.Write(p)
}
