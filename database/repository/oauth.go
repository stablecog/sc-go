package repository

import (
	"time"

	"entgo.io/ent/dialect/sql"
	"github.com/google/uuid"
	"github.com/stablecog/sc-go/database/ent"
	"github.com/stablecog/sc-go/database/ent/mcpauditlog"
	"github.com/stablecog/sc-go/database/ent/oauthauthorizationcode"
	"github.com/stablecog/sc-go/database/ent/oauthclient"
	"github.com/stablecog/sc-go/database/ent/oauthgrant"
	"github.com/stablecog/sc-go/database/ent/oauthgranttoken"
)

// OAuth storage for the admin MCP server. Tokens and codes are only ever
// stored as hashes; see server/oauthserver for the protocol around them.

type CreateOAuthClientInput struct {
	ClientID     string
	Name         string
	RedirectURIs []string
	ClientURI    string
}

func (r *Repository) CreateOAuthClient(input *CreateOAuthClientInput) (*ent.OAuthClient, error) {
	return r.DB.OAuthClient.Create().
		SetClientID(input.ClientID).
		SetName(input.Name).
		SetRedirectUris(input.RedirectURIs).
		SetClientURI(input.ClientURI).
		Save(r.Ctx)
}

func (r *Repository) GetOAuthClientByClientID(clientID string) (*ent.OAuthClient, error) {
	return r.DB.OAuthClient.Query().Where(oauthclient.ClientID(clientID)).Only(r.Ctx)
}

func (r *Repository) TouchOAuthClientLastUsed(id uuid.UUID, now time.Time, minInterval time.Duration) error {
	_, err := r.DB.OAuthClient.Update().
		Where(
			oauthclient.ID(id),
			oauthclient.Or(oauthclient.LastUsedAtIsNil(), oauthclient.LastUsedAtLT(now.Add(-minInterval))),
		).
		SetLastUsedAt(now).
		Save(r.Ctx)
	return err
}

// DeleteOrphanOAuthClientsBefore removes registrations that never led to a grant.
func (r *Repository) DeleteOrphanOAuthClientsBefore(before time.Time) (int, error) {
	return r.DB.OAuthClient.Delete().
		Where(
			oauthclient.CreatedAtLT(before),
			func(s *sql.Selector) {
				grants := sql.Table(oauthgrant.Table)
				s.Where(sql.NotExists(
					sql.Select(grants.C(oauthgrant.FieldClientID)).
						From(grants).
						Where(sql.ColumnsEQ(s.C(oauthclient.FieldClientID), grants.C(oauthgrant.FieldClientID))),
				))
			},
		).
		Exec(r.Ctx)
}

type CreateOAuthCodeInput struct {
	UserID        uuid.UUID
	CodeHash      string
	ClientID      string
	ClientName    string
	ClientKind    oauthauthorizationcode.ClientKind
	ClientURI     string
	RedirectURI   string
	CodeChallenge string
	Resource      string
	Scope         string
	Access        oauthauthorizationcode.Access
	ExpiresAt     time.Time
}

func (r *Repository) CreateOAuthCode(input *CreateOAuthCodeInput) (*ent.OAuthAuthorizationCode, error) {
	return r.DB.OAuthAuthorizationCode.Create().
		SetUserID(input.UserID).
		SetCodeHash(input.CodeHash).
		SetClientID(input.ClientID).
		SetClientName(input.ClientName).
		SetClientKind(input.ClientKind).
		SetClientURI(input.ClientURI).
		SetRedirectURI(input.RedirectURI).
		SetCodeChallenge(input.CodeChallenge).
		SetResource(input.Resource).
		SetScope(input.Scope).
		SetAccess(input.Access).
		SetExpiresAt(input.ExpiresAt).
		Save(r.Ctx)
}

func (r *Repository) GetOAuthCodeByHash(codeHash string) (*ent.OAuthAuthorizationCode, error) {
	return r.DB.OAuthAuthorizationCode.Query().Where(oauthauthorizationcode.CodeHash(codeHash)).Only(r.Ctx)
}

// MarkOAuthCodeUsed claims a code for one exchange. It reports false when
// another exchange already claimed it, so a concurrent replay cannot win.
func (r *Repository) MarkOAuthCodeUsed(id uuid.UUID, now time.Time, grantID uuid.UUID) (bool, error) {
	updated, err := r.DB.OAuthAuthorizationCode.Update().
		Where(oauthauthorizationcode.ID(id), oauthauthorizationcode.UsedAtIsNil()).
		SetUsedAt(now).
		SetGrantID(grantID).
		Save(r.Ctx)
	return updated == 1, err
}

func (r *Repository) DeleteOAuthCodesExpiredBefore(before time.Time) (int, error) {
	return r.DB.OAuthAuthorizationCode.Delete().Where(oauthauthorizationcode.ExpiresAtLT(before)).Exec(r.Ctx)
}

type CreateOAuthGrantInput struct {
	UserID      uuid.UUID
	ClientID    string
	ClientName  string
	ClientKind  oauthgrant.ClientKind
	ClientURI   string
	RedirectURI string
	Access      oauthgrant.Access
	Resource    string
	Scope       string
}

func (r *Repository) CreateOAuthGrant(input *CreateOAuthGrantInput) (*ent.OAuthGrant, error) {
	return r.DB.OAuthGrant.Create().
		SetUserID(input.UserID).
		SetClientID(input.ClientID).
		SetClientName(input.ClientName).
		SetClientKind(input.ClientKind).
		SetClientURI(input.ClientURI).
		SetRedirectURI(input.RedirectURI).
		SetAccess(input.Access).
		SetResource(input.Resource).
		SetScope(input.Scope).
		Save(r.Ctx)
}

func (r *Repository) GetOAuthGrantByID(id uuid.UUID) (*ent.OAuthGrant, error) {
	return r.DB.OAuthGrant.Query().Where(oauthgrant.ID(id)).Only(r.Ctx)
}

// ListOAuthGrantsByUser returns the user's active grants, newest first.
func (r *Repository) ListOAuthGrantsByUser(userID uuid.UUID) ([]*ent.OAuthGrant, error) {
	return r.DB.OAuthGrant.Query().
		Where(oauthgrant.UserID(userID), oauthgrant.RevokedAtIsNil()).
		Order(ent.Desc(oauthgrant.FieldCreatedAt)).
		All(r.Ctx)
}

func (r *Repository) RevokeOAuthGrant(id uuid.UUID, now time.Time) error {
	_, err := r.DB.OAuthGrant.Update().
		Where(oauthgrant.ID(id), oauthgrant.RevokedAtIsNil()).
		SetRevokedAt(now).
		Save(r.Ctx)
	return err
}

func (r *Repository) TouchOAuthGrantLastUsed(id uuid.UUID, now time.Time, minInterval time.Duration) error {
	_, err := r.DB.OAuthGrant.Update().
		Where(
			oauthgrant.ID(id),
			oauthgrant.Or(oauthgrant.LastUsedAtIsNil(), oauthgrant.LastUsedAtLT(now.Add(-minInterval))),
		).
		SetLastUsedAt(now).
		Save(r.Ctx)
	return err
}

type CreateOAuthTokensInput struct {
	GrantID          uuid.UUID
	AccessHash       string
	AccessExpiresAt  time.Time
	RefreshHash      string
	RefreshExpiresAt time.Time
}

// CreateOAuthTokens writes an access and refresh pair atomically.
func (r *Repository) CreateOAuthTokens(input *CreateOAuthTokensInput) error {
	return r.WithTx(func(tx *ent.Tx) error {
		if _, err := tx.OAuthGrantToken.Create().
			SetGrantID(input.GrantID).
			SetKind(oauthgranttoken.KindAccess).
			SetTokenHash(input.AccessHash).
			SetExpiresAt(input.AccessExpiresAt).
			Save(r.Ctx); err != nil {
			return err
		}
		_, err := tx.OAuthGrantToken.Create().
			SetGrantID(input.GrantID).
			SetKind(oauthgranttoken.KindRefresh).
			SetTokenHash(input.RefreshHash).
			SetExpiresAt(input.RefreshExpiresAt).
			Save(r.Ctx)
		return err
	})
}

// GetOAuthTokenByHash returns a token with its grant loaded.
func (r *Repository) GetOAuthTokenByHash(tokenHash string) (*ent.OAuthGrantToken, error) {
	return r.DB.OAuthGrantToken.Query().
		Where(oauthgranttoken.TokenHash(tokenHash)).
		WithGrant().
		Only(r.Ctx)
}

// MarkOAuthTokenUsed retires a refresh token on rotation. It reports false
// when the token was already retired, which is the reuse signal.
func (r *Repository) MarkOAuthTokenUsed(id uuid.UUID, now time.Time) (bool, error) {
	updated, err := r.DB.OAuthGrantToken.Update().
		Where(oauthgranttoken.ID(id), oauthgranttoken.UsedAtIsNil()).
		SetUsedAt(now).
		Save(r.Ctx)
	return updated == 1, err
}

func (r *Repository) DeleteOAuthTokensExpiredOrUsedBefore(before time.Time) (int, error) {
	return r.DB.OAuthGrantToken.Delete().
		Where(oauthgranttoken.Or(oauthgranttoken.ExpiresAtLT(before), oauthgranttoken.UsedAtLT(before))).
		Exec(r.Ctx)
}

type CreateMcpAuditLogInput struct {
	UserID     uuid.UUID
	GrantID    uuid.UUID
	ClientName string
	Tool       string
	Arguments  string
	Status     int
	DurationMs int
}

func (r *Repository) CreateMcpAuditLog(input *CreateMcpAuditLogInput) error {
	_, err := r.DB.McpAuditLog.Create().
		SetUserID(input.UserID).
		SetGrantID(input.GrantID).
		SetClientName(input.ClientName).
		SetTool(input.Tool).
		SetArguments(input.Arguments).
		SetStatus(input.Status).
		SetDurationMs(input.DurationMs).
		Save(r.Ctx)
	return err
}

type McpAuditLogQueryResult struct {
	Entries []McpAuditLogEntry `json:"entries"`
	Next    *time.Time         `json:"next,omitempty"`
}

type McpAuditLogEntry struct {
	ID         uuid.UUID `json:"id"`
	UserID     uuid.UUID `json:"user_id"`
	UserEmail  string    `json:"user_email,omitempty"`
	GrantID    uuid.UUID `json:"grant_id"`
	ClientName string    `json:"client_name"`
	Tool       string    `json:"tool"`
	Arguments  string    `json:"arguments"`
	Status     int       `json:"status"`
	DurationMs int       `json:"duration_ms"`
	CreatedAt  time.Time `json:"created_at"`
}

// QueryMcpAuditLogs pages through audit entries, newest first. cursor is the
// created_at of the last entry of the previous page.
func (r *Repository) QueryMcpAuditLogs(perPage int, cursor *time.Time, userID *uuid.UUID, tool string) (*McpAuditLogQueryResult, error) {
	query := r.DB.McpAuditLog.Query().WithUser().Order(ent.Desc(mcpauditlog.FieldCreatedAt))
	if cursor != nil {
		query = query.Where(mcpauditlog.CreatedAtLT(*cursor))
	}
	if userID != nil {
		query = query.Where(mcpauditlog.UserID(*userID))
	}
	if tool != "" {
		query = query.Where(mcpauditlog.Tool(tool))
	}
	rows, err := query.Limit(perPage + 1).All(r.Ctx)
	if err != nil {
		return nil, err
	}
	result := &McpAuditLogQueryResult{Entries: make([]McpAuditLogEntry, 0, len(rows))}
	if len(rows) > perPage {
		rows = rows[:perPage]
		next := rows[len(rows)-1].CreatedAt
		result.Next = &next
	}
	for _, row := range rows {
		entry := McpAuditLogEntry{
			ID:         row.ID,
			UserID:     row.UserID,
			GrantID:    row.GrantID,
			ClientName: row.ClientName,
			Tool:       row.Tool,
			Arguments:  row.Arguments,
			Status:     row.Status,
			DurationMs: row.DurationMs,
			CreatedAt:  row.CreatedAt,
		}
		if row.Edges.User != nil {
			entry.UserEmail = row.Edges.User.Email
		}
		result.Entries = append(result.Entries, entry)
	}
	return result, nil
}
