package oauthserver

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/stablecog/sc-go/database/ent"
	"github.com/stablecog/sc-go/database/ent/oauthauthorizationcode"
	"github.com/stablecog/sc-go/database/ent/oauthgrant"
	"github.com/stablecog/sc-go/database/ent/oauthgranttoken"
	"github.com/stablecog/sc-go/database/repository"
	"github.com/stablecog/sc-go/log"
)

const (
	CodeTTL          = time.Minute
	AccessTokenTTL   = time.Hour
	RefreshTokenTTL  = 30 * 24 * time.Hour
	lastUsedInterval = time.Minute
	retiredTokenKeep = 24 * time.Hour
	orphanClientKeep = 24 * time.Hour

	AccessTokenPrefix  = "scmat_"
	RefreshTokenPrefix = "scmrt_"
	tokenSecretBytes   = 32

	codeChallengeS256   = "S256"
	maxStateLen         = 1024
	maxScopeLen         = 512
	unsupportedResponse = "unsupported_response_type"
)

// Access is what a connection may do: read only, or read and write.
type Access string

const (
	AccessRead  Access = "read"
	AccessWrite Access = "write"
)

func (a Access) Valid() bool {
	return a == AccessRead || a == AccessWrite
}

const (
	ClientKindDynamic          = "dynamic"
	ClientKindMetadataDocument = "metadata_document"
)

var (
	ErrInvalidAccessToken = errors.New("invalid access token")
	// ErrGrantNotFound is answered for grants that do not exist and for grants
	// of other users alike, so grant ids cannot be probed.
	ErrGrantNotFound = errors.New("connected app not found")
	// ErrNotAdmin refuses consent from users without an admin role.
	ErrNotAdmin = errors.New("only admins can connect applications")
)

type MetadataDocumentFetcher interface {
	Fetch(ctx context.Context, clientID string) (*ClientMetadata, error)
}

// RoleLookup reports a user's roles, e.g. SUPER_ADMIN or GALLERY_ADMIN.
type RoleLookup func(userID uuid.UUID) ([]string, error)

// Service is the authorization server for the admin MCP endpoint: it resolves
// clients, records consent, exchanges and refreshes tokens and verifies them.
type Service struct {
	repo       *repository.Repository
	fetcher    MetadataDocumentFetcher
	roles      RoleLookup
	issuer     string
	resource   string
	consentURL string
	now        func() time.Time
}

func NewService(repo *repository.Repository, fetcher MetadataDocumentFetcher, issuer, webURL string) *Service {
	issuer = Issuer(issuer)
	return &Service{
		repo:       repo,
		fetcher:    fetcher,
		roles:      repo.GetRoles,
		issuer:     issuer,
		resource:   ResourceURL(issuer),
		consentURL: ConsentURL(strings.TrimRight(webURL, "/")),
		now:        time.Now,
	}
}

func (s *Service) Issuer() string   { return s.issuer }
func (s *Service) Resource() string { return s.resource }

// SetClock replaces the clock, for tests.
func (s *Service) SetClock(now func() time.Time) { s.now = now }

// IsAdminRole reports whether a role may use the admin MCP server.
func IsAdminRole(roles []string) bool {
	for _, role := range roles {
		if role == "SUPER_ADMIN" || role == "GALLERY_ADMIN" {
			return true
		}
	}
	return false
}

// Tokens

type opaqueToken struct {
	Token string
	Hash  string
}

func newOpaqueToken(prefix string) (*opaqueToken, error) {
	secret := make([]byte, tokenSecretBytes)
	if _, err := rand.Read(secret); err != nil {
		return nil, err
	}
	token := prefix + base64.RawURLEncoding.EncodeToString(secret)
	return &opaqueToken{Token: token, Hash: HashToken(token)}, nil
}

// HashToken is the storage and lookup form of a token. Tokens carry 256 bits
// of entropy, so a fast hash is enough.
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// IsAccessToken reports whether a bearer token is shaped like an MCP access token.
func IsAccessToken(token string) bool {
	return strings.HasPrefix(token, AccessTokenPrefix)
}

// Clients

// ResolvedClient is a client either registered dynamically (ID set) or
// described by its metadata document.
type ResolvedClient struct {
	ID           *uuid.UUID
	ClientID     string
	Name         string
	ClientURI    string
	Kind         string
	RedirectURIs []string
}

func (s *Service) ResolveClient(ctx context.Context, clientID string) (*ResolvedClient, error) {
	if clientID == "" {
		return nil, InvalidRequest("client_id is required")
	}
	if IsMetadataDocumentClientID(clientID) {
		doc, err := s.fetcher.Fetch(ctx, clientID)
		if err != nil {
			return nil, err
		}
		return &ResolvedClient{
			ClientID:     doc.ClientID,
			Name:         doc.ClientName,
			ClientURI:    doc.ClientURI,
			Kind:         ClientKindMetadataDocument,
			RedirectURIs: doc.RedirectURIs,
		}, nil
	}

	client, err := s.repo.GetOAuthClientByClientID(clientID)
	if ent.IsNotFound(err) {
		return nil, InvalidClient("unknown client")
	}
	if err != nil {
		return nil, err
	}
	return &ResolvedClient{
		ID:           &client.ID,
		ClientID:     client.ClientID,
		Name:         client.Name,
		ClientURI:    client.ClientURI,
		Kind:         ClientKindDynamic,
		RedirectURIs: client.RedirectUris,
	}, nil
}

func (s *Service) RegisterClient(reg *ClientRegistration) (*RegistrationResponse, error) {
	if err := ValidateRegistration(reg); err != nil {
		return nil, err
	}
	client, err := s.repo.CreateOAuthClient(&repository.CreateOAuthClientInput{
		ClientID:     uuid.NewString(),
		Name:         reg.ClientName,
		RedirectURIs: reg.RedirectURIs,
		ClientURI:    reg.ClientURI,
	})
	if err != nil {
		return nil, err
	}
	return &RegistrationResponse{
		ClientID:                client.ClientID,
		ClientIDIssuedAt:        client.CreatedAt.Unix(),
		ClientName:              client.Name,
		RedirectURIs:            client.RedirectUris,
		GrantTypes:              reg.GrantTypes,
		ResponseTypes:           reg.ResponseTypes,
		TokenEndpointAuthMethod: reg.TokenEndpointAuthMethod,
		ClientURI:               client.ClientURI,
	}, nil
}

func (s *Service) touchClient(client *ResolvedClient) {
	if client.ID == nil {
		return
	}
	if err := s.repo.TouchOAuthClientLastUsed(*client.ID, s.now(), lastUsedInterval); err != nil {
		log.Warnf("oauth: record client use: %v", err)
	}
}

func redirectAllowed(client *ResolvedClient, redirectURI string) bool {
	for _, registered := range client.RedirectURIs {
		if RedirectURIMatches(registered, redirectURI) {
			return true
		}
	}
	return false
}

// Authorization

type AuthorizeRequest struct {
	ResponseType        string
	ClientID            string
	RedirectURI         string
	State               string
	CodeChallenge       string
	CodeChallengeMethod string
	Resource            string
	Scope               string
}

// ValidateAuthorize checks an authorization request. Errors raised before the
// client and redirect URI are known are not redirectable; the rest are. An
// absent resource defaults to the MCP resource.
func (s *Service) ValidateAuthorize(ctx context.Context, req *AuthorizeRequest) (*ResolvedClient, error) {
	client, err := s.ResolveClient(ctx, req.ClientID)
	if err != nil {
		return nil, err
	}
	if req.RedirectURI == "" {
		return nil, InvalidRequest("redirect_uri is required")
	}
	if !redirectAllowed(client, req.RedirectURI) {
		return nil, InvalidRequest("redirect_uri is not registered for this client")
	}
	if req.ResponseType != responseTypeCode {
		return nil, (&Error{Code: unsupportedResponse, Description: "only response_type=code is supported", Status: 400}).Redirect()
	}
	if req.CodeChallengeMethod != codeChallengeS256 {
		return nil, InvalidRequest("code_challenge_method must be S256").Redirect()
	}
	if !ValidPKCEValue(req.CodeChallenge) {
		return nil, InvalidRequest("code_challenge is required and must be 43 to 128 characters").Redirect()
	}
	if len(req.State) > maxStateLen {
		return nil, InvalidRequest("state is too long").Redirect()
	}
	if len(req.Scope) > maxScopeLen {
		return nil, InvalidRequest("scope is too long").Redirect()
	}
	if req.Resource == "" {
		req.Resource = s.resource
	}
	if req.Resource != s.resource {
		return nil, InvalidTarget("resource must be " + s.resource).Redirect()
	}
	s.touchClient(client)
	return client, nil
}

// ConsentRedirect is where /oauth/authorize sends the browser once the request
// is valid: the web app's consent page, with the request in its query.
func (s *Service) ConsentRedirect(req *AuthorizeRequest) string {
	consent := url.Values{
		"response_type":         {req.ResponseType},
		"client_id":             {req.ClientID},
		"redirect_uri":          {req.RedirectURI},
		"code_challenge":        {req.CodeChallenge},
		"code_challenge_method": {req.CodeChallengeMethod},
		"resource":              {req.Resource},
	}
	if req.State != "" {
		consent.Set("state", req.State)
	}
	if req.Scope != "" {
		consent.Set("scope", req.Scope)
	}
	return s.consentURL + "?" + consent.Encode()
}

// ClientInfo describes a client for the consent page.
type ClientInfo struct {
	Name          string        `json:"name"`
	Kind          string        `json:"kind"`
	ClientHost    string        `json:"client_host"`
	RedirectHost  string        `json:"redirect_host"`
	LoopbackOnly  bool          `json:"loopback_only"`
	VerifiedBrand VerifiedBrand `json:"verified_brand,omitempty"`
}

// ClientInfo refuses redirect URIs the client did not register, so the page
// never shows a host it cannot trust.
func (s *Service) ClientInfo(ctx context.Context, clientID, redirectURI string) (*ClientInfo, error) {
	client, err := s.ResolveClient(ctx, clientID)
	if err != nil {
		return nil, err
	}
	if !redirectAllowed(client, redirectURI) {
		return nil, InvalidRequest("redirect_uri is not registered for this client")
	}
	return &ClientInfo{
		Name:          client.Name,
		Kind:          client.Kind,
		ClientHost:    clientHost(client.Kind, client.ClientID, client.ClientURI),
		RedirectHost:  HostOf(redirectURI),
		LoopbackOnly:  LoopbackOnly(client.RedirectURIs),
		VerifiedBrand: verifiedBrand(client.Kind, client.ClientID, client.RedirectURIs),
	}, nil
}

func clientHost(kind, clientID, clientURI string) string {
	raw := clientURI
	if kind == ClientKindMetadataDocument {
		raw = clientID
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return parsed.Host
}

// verifiedBrand never vouches for a dynamic client: its registration proves nothing.
func verifiedBrand(kind, clientID string, redirectURIs []string) VerifiedBrand {
	if kind != ClientKindMetadataDocument {
		return ""
	}
	return VerifiedBrandOf(clientID, redirectURIs)
}

type ApproveInput struct {
	ClientID      string `json:"client_id"`
	RedirectURI   string `json:"redirect_uri"`
	State         string `json:"state"`
	CodeChallenge string `json:"code_challenge"`
	Resource      string `json:"resource"`
	Scope         string `json:"scope"`
	Access        Access `json:"access"`
}

type DenyInput struct {
	ClientID    string `json:"client_id"`
	RedirectURI string `json:"redirect_uri"`
	State       string `json:"state"`
}

type RedirectResponse struct {
	RedirectURL string `json:"redirect_url"`
}

// Approve records consent as a short lived code. The request is validated
// again here, so the page cannot approve a client or redirect the authorize
// step refused. Only admins can approve.
func (s *Service) Approve(ctx context.Context, userID uuid.UUID, input *ApproveInput) (*RedirectResponse, error) {
	req := &AuthorizeRequest{
		ResponseType:        responseTypeCode,
		ClientID:            input.ClientID,
		RedirectURI:         input.RedirectURI,
		State:               input.State,
		CodeChallenge:       input.CodeChallenge,
		CodeChallengeMethod: codeChallengeS256,
		Resource:            input.Resource,
		Scope:               input.Scope,
	}
	client, err := s.ValidateAuthorize(ctx, req)
	if err != nil {
		return nil, err
	}
	if !input.Access.Valid() {
		return nil, InvalidRequest("access must be read or write")
	}
	roles, err := s.roles(userID)
	if err != nil {
		return nil, err
	}
	if !IsAdminRole(roles) {
		return nil, ErrNotAdmin
	}

	code, err := newOpaqueToken("")
	if err != nil {
		return nil, err
	}
	_, err = s.repo.CreateOAuthCode(&repository.CreateOAuthCodeInput{
		UserID:        userID,
		CodeHash:      code.Hash,
		ClientID:      client.ClientID,
		ClientName:    client.Name,
		ClientKind:    oauthauthorizationcode.ClientKind(client.Kind),
		ClientURI:     client.ClientURI,
		RedirectURI:   req.RedirectURI,
		CodeChallenge: req.CodeChallenge,
		Resource:      req.Resource,
		Scope:         req.Scope,
		Access:        oauthauthorizationcode.Access(input.Access),
		ExpiresAt:     s.now().Add(CodeTTL),
	})
	if err != nil {
		return nil, err
	}

	params := url.Values{"code": {code.Token}, "iss": {s.issuer}}
	if req.State != "" {
		params.Set("state", req.State)
	}
	return &RedirectResponse{RedirectURL: BuildRedirect(req.RedirectURI, params)}, nil
}

// Deny sends the client an access_denied error, but only to a redirect URI it
// registered.
func (s *Service) Deny(ctx context.Context, input *DenyInput) (*RedirectResponse, error) {
	client, err := s.ResolveClient(ctx, input.ClientID)
	if err != nil {
		return nil, err
	}
	if !redirectAllowed(client, input.RedirectURI) {
		return nil, InvalidRequest("redirect_uri is not registered for this client")
	}
	if len(input.State) > maxStateLen {
		return nil, InvalidRequest("state is too long")
	}
	return &RedirectResponse{RedirectURL: s.ErrorRedirect(input.RedirectURI, input.State, AccessDenied())}, nil
}

func (s *Service) ErrorRedirect(redirectURI, state string, oauthErr *Error) string {
	params := url.Values{"error": {oauthErr.Code}, "iss": {s.issuer}}
	if oauthErr.Description != "" {
		params.Set("error_description", oauthErr.Description)
	}
	if state != "" {
		params.Set("state", state)
	}
	return BuildRedirect(redirectURI, params)
}

// Token endpoint

type CodeExchangeInput struct {
	ClientID     string
	Code         string
	RedirectURI  string
	CodeVerifier string
	Resource     string
}

type RefreshInput struct {
	ClientID     string
	RefreshToken string
}

type TokenResponse struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int64  `json:"expires_in"`
	RefreshToken string `json:"refresh_token"`
	Scope        string `json:"scope,omitempty"`
}

// ExchangeCode turns a consent code into a grant and its first token pair. A
// code presented twice revokes the grant it minted (OAuth 2.1 §4.1.2).
func (s *Service) ExchangeCode(input *CodeExchangeInput) (*TokenResponse, error) {
	if input.ClientID == "" || input.Code == "" || input.RedirectURI == "" || input.CodeVerifier == "" {
		return nil, InvalidRequest("client_id, code, redirect_uri and code_verifier are required")
	}
	now := s.now()
	code, err := s.repo.GetOAuthCodeByHash(HashToken(input.Code))
	if ent.IsNotFound(err) {
		return nil, InvalidGrant("unknown authorization code")
	}
	if err != nil {
		return nil, err
	}
	if code.UsedAt != nil {
		if code.GrantID != nil {
			s.revoke(*code.GrantID)
		}
		return nil, InvalidGrant("authorization code was already used")
	}
	if !code.ExpiresAt.After(now) {
		return nil, InvalidGrant("authorization code has expired")
	}
	if code.ClientID != input.ClientID {
		return nil, InvalidGrant("authorization code was issued to another client")
	}
	if code.RedirectURI != input.RedirectURI {
		return nil, InvalidGrant("redirect_uri does not match the authorization request")
	}
	if !VerifyS256(input.CodeVerifier, code.CodeChallenge) {
		return nil, InvalidGrant("code_verifier does not match")
	}
	if input.Resource != "" && input.Resource != code.Resource {
		return nil, InvalidTarget("resource must be " + code.Resource)
	}

	grant, err := s.repo.CreateOAuthGrant(&repository.CreateOAuthGrantInput{
		UserID:      code.UserID,
		ClientID:    code.ClientID,
		ClientName:  code.ClientName,
		ClientKind:  oauthgrant.ClientKind(code.ClientKind),
		ClientURI:   code.ClientURI,
		RedirectURI: code.RedirectURI,
		Access:      oauthgrant.Access(code.Access),
		Resource:    code.Resource,
		Scope:       code.Scope,
	})
	if err != nil {
		return nil, err
	}
	claimed, err := s.repo.MarkOAuthCodeUsed(code.ID, now, grant.ID)
	if err != nil {
		return nil, err
	}
	if !claimed {
		s.revoke(grant.ID)
		return nil, InvalidGrant("authorization code was already used")
	}
	return s.mintTokens(grant)
}

// Refresh rotates the pair. A refresh token presented after rotation is theft
// or a replay, so the whole grant is revoked.
func (s *Service) Refresh(input *RefreshInput) (*TokenResponse, error) {
	if input.ClientID == "" || input.RefreshToken == "" {
		return nil, InvalidRequest("client_id and refresh_token are required")
	}
	now := s.now()
	token, err := s.repo.GetOAuthTokenByHash(HashToken(input.RefreshToken))
	if ent.IsNotFound(err) {
		return nil, InvalidGrant("unknown refresh token")
	}
	if err != nil {
		return nil, err
	}
	grant := token.Edges.Grant
	if token.Kind != oauthgranttoken.KindRefresh || grant == nil {
		return nil, InvalidGrant("unknown refresh token")
	}
	if token.UsedAt != nil {
		s.revoke(grant.ID)
		return nil, InvalidGrant("refresh token was already used")
	}
	if grant.RevokedAt != nil {
		return nil, InvalidGrant("access was revoked")
	}
	if !token.ExpiresAt.After(now) {
		return nil, InvalidGrant("refresh token has expired")
	}
	if grant.ClientID != input.ClientID {
		return nil, InvalidGrant("refresh token was issued to another client")
	}
	retired, err := s.repo.MarkOAuthTokenUsed(token.ID, now)
	if err != nil {
		return nil, err
	}
	if !retired {
		s.revoke(grant.ID)
		return nil, InvalidGrant("refresh token was already used")
	}
	return s.mintTokens(grant)
}

func (s *Service) mintTokens(grant *ent.OAuthGrant) (*TokenResponse, error) {
	access, err := newOpaqueToken(AccessTokenPrefix)
	if err != nil {
		return nil, err
	}
	refresh, err := newOpaqueToken(RefreshTokenPrefix)
	if err != nil {
		return nil, err
	}
	now := s.now()
	if err := s.repo.CreateOAuthTokens(&repository.CreateOAuthTokensInput{
		GrantID:          grant.ID,
		AccessHash:       access.Hash,
		AccessExpiresAt:  now.Add(AccessTokenTTL),
		RefreshHash:      refresh.Hash,
		RefreshExpiresAt: now.Add(RefreshTokenTTL),
	}); err != nil {
		return nil, err
	}
	return &TokenResponse{
		AccessToken:  access.Token,
		TokenType:    "Bearer",
		ExpiresIn:    int64(AccessTokenTTL.Seconds()),
		RefreshToken: refresh.Token,
		Scope:        grant.Scope,
	}, nil
}

func (s *Service) revoke(grantID uuid.UUID) {
	if err := s.repo.RevokeOAuthGrant(grantID, s.now()); err != nil {
		log.Errorf("oauth: revoke grant %s: %v", grantID, err)
	}
}

// Verification

// VerifyAccessToken resolves a bearer token presented to /mcp to its grant.
// Every failure is ErrInvalidAccessToken so callers answer 401 without
// leaking which check failed.
func (s *Service) VerifyAccessToken(token string) (*ent.OAuthGrantToken, error) {
	if !IsAccessToken(token) {
		return nil, ErrInvalidAccessToken
	}
	now := s.now()
	stored, err := s.repo.GetOAuthTokenByHash(HashToken(token))
	if ent.IsNotFound(err) {
		return nil, ErrInvalidAccessToken
	}
	if err != nil {
		return nil, err
	}
	grant := stored.Edges.Grant
	if stored.Kind != oauthgranttoken.KindAccess || grant == nil {
		return nil, ErrInvalidAccessToken
	}
	if !stored.ExpiresAt.After(now) || grant.RevokedAt != nil || grant.Resource != s.resource {
		return nil, ErrInvalidAccessToken
	}
	if err := s.repo.TouchOAuthGrantLastUsed(grant.ID, now, lastUsedInterval); err != nil {
		log.Warnf("oauth: record grant use: %v", err)
	}
	return stored, nil
}

// Connected apps

type ConnectedApp struct {
	ID            uuid.UUID     `json:"id"`
	ClientName    string        `json:"client_name"`
	ClientID      string        `json:"client_id"`
	Kind          string        `json:"kind"`
	ClientHost    string        `json:"client_host"`
	RedirectHost  string        `json:"redirect_host"`
	VerifiedBrand VerifiedBrand `json:"verified_brand,omitempty"`
	Access        Access        `json:"access"`
	CreatedAt     time.Time     `json:"created_at"`
	LastUsedAt    *time.Time    `json:"last_used_at,omitempty"`
}

func (s *Service) ListGrants(userID uuid.UUID) ([]ConnectedApp, error) {
	grants, err := s.repo.ListOAuthGrantsByUser(userID)
	if err != nil {
		return nil, err
	}
	apps := make([]ConnectedApp, 0, len(grants))
	for _, g := range grants {
		kind := string(g.ClientKind)
		apps = append(apps, ConnectedApp{
			ID:            g.ID,
			ClientName:    g.ClientName,
			ClientID:      g.ClientID,
			Kind:          kind,
			ClientHost:    clientHost(kind, g.ClientID, g.ClientURI),
			RedirectHost:  HostOf(g.RedirectURI),
			VerifiedBrand: verifiedBrand(kind, g.ClientID, []string{g.RedirectURI}),
			Access:        Access(g.Access),
			CreatedAt:     g.CreatedAt,
			LastUsedAt:    g.LastUsedAt,
		})
	}
	return apps, nil
}

// RevokeGrant ends a connected app. Only its owner can.
func (s *Service) RevokeGrant(userID, id uuid.UUID) error {
	grant, err := s.repo.GetOAuthGrantByID(id)
	if ent.IsNotFound(err) || (err == nil && (grant.UserID != userID || grant.RevokedAt != nil)) {
		return ErrGrantNotFound
	}
	if err != nil {
		return err
	}
	return s.repo.RevokeOAuthGrant(id, s.now())
}

// Cleanup drops what nothing can use any more: expired codes, retired or
// expired tokens, and registrations that never led to a grant.
func (s *Service) Cleanup() error {
	now := s.now()
	var errs []error
	if _, err := s.repo.DeleteOAuthCodesExpiredBefore(now); err != nil {
		errs = append(errs, err)
	}
	if _, err := s.repo.DeleteOAuthTokensExpiredOrUsedBefore(now.Add(-retiredTokenKeep)); err != nil {
		errs = append(errs, err)
	}
	if _, err := s.repo.DeleteOrphanOAuthClientsBefore(now.Add(-orphanClientKeep)); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}
