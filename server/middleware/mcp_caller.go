package middleware

import (
	"context"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/stablecog/sc-go/log"
	"github.com/stablecog/sc-go/server/responses"
	"github.com/stablecog/sc-go/utils"
	"golang.org/x/exp/slices"
)

// MCPCaller is who a tool call of the admin MCP server acts as. The MCP
// server verifies the OAuth access token and puts the caller in the context of
// the in-process request it dispatches to an admin route; requests from the
// network can never carry one.
type MCPCaller struct {
	UserID     uuid.UUID
	GrantID    uuid.UUID
	ClientName string
	// ReadOnly connections may only call GET routes.
	ReadOnly bool
}

type mcpCallerKey struct{}

func WithMCPCaller(ctx context.Context, caller *MCPCaller) context.Context {
	return context.WithValue(ctx, mcpCallerKey{}, caller)
}

func MCPCallerFrom(ctx context.Context) *MCPCaller {
	caller, _ := ctx.Value(mcpCallerKey{}).(*MCPCaller)
	return caller
}

// authorizeMCPCaller applies the admin role checks of AuthMiddleware to an MCP
// caller. Roles are read again on every call, so an admin who loses a role
// loses the tools that need it at once.
func (m *Middleware) authorizeMCPCaller(w http.ResponseWriter, r *http.Request, next http.Handler, caller *MCPCaller, levels []AuthLevel) {
	galleryAdminRoute := slices.Contains(levels, AuthLevelGalleryAdmin)
	if !galleryAdminRoute && !slices.Contains(levels, AuthLevelSuperAdmin) {
		// The MCP server only dispatches to admin routes.
		responses.ErrForbidden(w, r)
		return
	}
	if caller.ReadOnly && r.Method != http.MethodGet {
		responses.ErrForbiddenWithDescription(w, r, "This connection is read only. Reconnect the app with read and write access to make changes.")
		return
	}

	user, err := m.Repo.GetUser(caller.UserID)
	if err != nil {
		log.Error("Error getting user for mcp caller", "err", err)
		responses.ErrInternalServerError(w, r, "An unknown error has occured")
		return
	}
	if user == nil || user.BannedAt != nil {
		responses.ErrUnauthorized(w, r)
		return
	}

	roles, err := m.Repo.GetRoles(caller.UserID)
	if err != nil {
		log.Error("Error getting roles for mcp caller", "err", err)
		responses.ErrUnauthorized(w, r)
		return
	}
	role := ""
	for _, candidate := range roles {
		if candidate == "SUPER_ADMIN" {
			role = candidate
			break
		}
		if candidate == "GALLERY_ADMIN" && galleryAdminRoute {
			role = candidate
		}
	}
	if role == "" {
		responses.ErrForbiddenWithDescription(w, r, "Your role does not allow this.")
		return
	}

	ctx := r.Context()
	ctx = context.WithValue(ctx, "user_id", user.ID.String())
	ctx = context.WithValue(ctx, "user_email", user.Email)
	ctx = context.WithValue(ctx, "user_role", role)
	ctx = context.WithValue(ctx, "user_ip", utils.GetIPAddress(r))
	ctx = context.WithValue(ctx, "user_created_at", user.CreatedAt.Format(time.RFC3339))
	ctx = context.WithValue(ctx, "mcp_grant_id", caller.GrantID.String())
	next.ServeHTTP(w, r.WithContext(ctx))
}
