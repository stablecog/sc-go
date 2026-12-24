package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stablecog/sc-go/database"
	"github.com/stablecog/sc-go/database/ent"
	"github.com/stablecog/sc-go/database/ent/generation"
	"github.com/stablecog/sc-go/database/ent/generationmodel"
	"github.com/stablecog/sc-go/database/ent/role"
	"github.com/stablecog/sc-go/database/ent/user"
	"github.com/stablecog/sc-go/database/repository"
	"github.com/stablecog/sc-go/server/api/rest"
	"github.com/stablecog/sc-go/server/middleware"
	"github.com/stablecog/sc-go/server/oauthserver"
	"github.com/stablecog/sc-go/shared"
	"github.com/stablecog/sc-go/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testRedirectURI = "http://127.0.0.1:33418/callback"

var (
	testRepo   *repository.Repository
	testOAuth  *oauthserver.Service
	testServer *httptest.Server
	testRouter chi.Router
)

func TestMain(m *testing.M) {
	os.Exit(run(m))
}

func run(m *testing.M) int {
	ctx := context.Background()
	dbconn, err := database.GetSqlDbConn(true)
	if err != nil {
		panic(err)
	}
	entClient, err := database.NewEntClient(dbconn)
	if err != nil {
		panic(err)
	}
	defer entClient.Close()
	if err := entClient.Schema.Create(ctx); err != nil {
		panic(err)
	}

	utils.GetEnv().MockRedis = true
	redis, err := database.NewRedis(ctx)
	if err != nil {
		panic(err)
	}

	testRepo = &repository.Repository{DB: entClient, ConnInfo: dbconn, Redis: redis, Ctx: ctx}
	if err := testRepo.CreateMockData(ctx); err != nil {
		panic(err)
	}
	if _, err := entClient.Role.Create().SetName("GALLERY_ADMIN").Save(ctx); err != nil {
		panic(err)
	}

	mux := chi.NewRouter()
	testServer = httptest.NewServer(mux)
	defer testServer.Close()

	testOAuth = oauthserver.NewService(testRepo, nil, testServer.URL, "https://web.example")
	hc := &rest.RestAPI{Repo: testRepo, Redis: redis, OAuth: testOAuth}
	mw := &middleware.Middleware{Repo: testRepo, Redis: redis}

	noLimit := func(int, string, time.Duration) func(http.Handler) http.Handler {
		return func(next http.Handler) http.Handler { return next }
	}
	oauthserver.NewHandler(testOAuth).Mount(mux, noLimit)
	New(Options{OAuth: testOAuth, Repo: testRepo, Router: mux, Version: "test"}).Mount(mux, noLimit)
	mux.Route("/v1/admin", func(r chi.Router) { hc.MountAdminRoutes(r, mw) })
	testRouter = mux

	return m.Run()
}

// newUser creates a user with the given roles.
func newUser(t *testing.T, roles ...string) *ent.User {
	t.Helper()
	ctx := context.Background()
	id := uuid.New()
	create := testRepo.DB.User.Create().
		SetID(id).
		SetEmail(id.String() + "@example.com").
		SetStripeCustomerID("cus_" + id.String()).
		SetUsername("u" + strings.ReplaceAll(id.String(), "-", "")[:12])
	for _, name := range roles {
		r, err := testRepo.DB.Role.Query().Where(role.NameEQ(name)).Only(ctx)
		require.NoError(t, err)
		create.AddRoles(r)
	}
	u, err := create.Save(ctx)
	require.NoError(t, err)
	return u
}

func pkcePair() (verifier, challenge string) {
	verifier = strings.Repeat("v", 20) + uuid.NewString()
	sum := sha256.Sum256([]byte(verifier))
	return verifier, base64.RawURLEncoding.EncodeToString(sum[:])
}

func registerClient(t *testing.T) string {
	t.Helper()
	body := `{"client_name":"Test Client","redirect_uris":["` + testRedirectURI + `"]}`
	resp, err := http.Post(testServer.URL+"/oauth/register", "application/json", strings.NewReader(body))
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusCreated, resp.StatusCode)
	var reg oauthserver.RegistrationResponse
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&reg))
	return reg.ClientID
}

type tokens struct {
	clientID string
	oauthserver.TokenResponse
}

func postToken(t *testing.T, form url.Values) (int, map[string]any) {
	t.Helper()
	resp, err := http.PostForm(testServer.URL+"/oauth/token", form)
	require.NoError(t, err)
	defer resp.Body.Close()
	var body map[string]any
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&body))
	return resp.StatusCode, body
}

// connectApp runs the whole flow for a user: registration, authorize,
// consent and code exchange.
func connectApp(t *testing.T, u *ent.User, access oauthserver.Access) *tokens {
	t.Helper()
	clientID := registerClient(t)
	verifier, challenge := pkcePair()

	// authorize sends the browser to the consent page
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	authorize := testServer.URL + "/oauth/authorize?" + url.Values{
		"response_type":         {"code"},
		"client_id":             {clientID},
		"redirect_uri":          {testRedirectURI},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"state":                 {"xyz"},
	}.Encode()
	resp, err := noRedirect.Get(authorize)
	require.NoError(t, err)
	resp.Body.Close()
	require.Equal(t, http.StatusFound, resp.StatusCode)
	consent, err := url.Parse(resp.Header.Get("Location"))
	require.NoError(t, err)
	assert.Equal(t, "web.example", consent.Host)
	assert.Equal(t, "/oauth/consent", consent.Path)

	// the consent page approves
	approved, err := testOAuth.Approve(context.Background(), u.ID, &oauthserver.ApproveInput{
		ClientID:      clientID,
		RedirectURI:   testRedirectURI,
		State:         "xyz",
		CodeChallenge: consent.Query().Get("code_challenge"),
		Resource:      consent.Query().Get("resource"),
		Access:        access,
	})
	require.NoError(t, err)
	redirect, err := url.Parse(approved.RedirectURL)
	require.NoError(t, err)
	assert.Equal(t, "xyz", redirect.Query().Get("state"))
	assert.Equal(t, testOAuth.Issuer(), redirect.Query().Get("iss"))

	status, body := postToken(t, url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {clientID},
		"code":          {redirect.Query().Get("code")},
		"redirect_uri":  {testRedirectURI},
		"code_verifier": {verifier},
	})
	require.Equal(t, http.StatusOK, status, body)
	return &tokens{
		clientID: clientID,
		TokenResponse: oauthserver.TokenResponse{
			AccessToken:  body["access_token"].(string),
			RefreshToken: body["refresh_token"].(string),
		},
	}
}

type bearerTransport struct{ token string }

func (b bearerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(req)
}

func connect(t *testing.T, token string) (*mcp.ClientSession, error) {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	session, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint:   testServer.URL + "/mcp",
		HTTPClient: &http.Client{Transport: bearerTransport{token: token}},
	}, nil)
	if err == nil {
		t.Cleanup(func() { _ = session.Close() })
	}
	return session, err
}

func mustConnect(t *testing.T, token string) *mcp.ClientSession {
	t.Helper()
	session, err := connect(t, token)
	require.NoError(t, err)
	return session
}

func toolNames(t *testing.T, session *mcp.ClientSession) []string {
	t.Helper()
	listed, err := session.ListTools(context.Background(), nil)
	require.NoError(t, err)
	names := make([]string, len(listed.Tools))
	for i, tool := range listed.Tools {
		names[i] = tool.Name
	}
	return names
}

func call(t *testing.T, session *mcp.ClientSession, name string, args map[string]any) (*mcp.CallToolResult, string) {
	t.Helper()
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	require.NoError(t, err)
	require.NotEmpty(t, res.Content)
	return res, res.Content[0].(*mcp.TextContent).Text
}

func TestMissingTokenIsChallenged(t *testing.T) {
	resp, err := http.Post(testServer.URL+"/mcp", "application/json", strings.NewReader(`{}`))
	require.NoError(t, err)
	resp.Body.Close()
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	assert.Contains(t, resp.Header.Get("WWW-Authenticate"), testOAuth.Issuer()+"/.well-known/oauth-protected-resource")

	_, err = connect(t, "scmat_not-a-real-token")
	assert.Error(t, err)
}

func TestMetadataDocuments(t *testing.T) {
	resp, err := http.Get(testServer.URL + "/.well-known/oauth-authorization-server")
	require.NoError(t, err)
	var meta map[string]any
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&meta))
	resp.Body.Close()
	assert.Equal(t, testOAuth.Issuer(), meta["issuer"])
	assert.Equal(t, testOAuth.Issuer()+"/oauth/token", meta["token_endpoint"])

	for _, path := range []string{"/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/mcp"} {
		resp, err := http.Get(testServer.URL + path)
		require.NoError(t, err)
		var resource map[string]any
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&resource))
		resp.Body.Close()
		assert.Equal(t, testOAuth.Resource(), resource["resource"], path)
	}
}

func TestSuperAdminWithWriteAccess(t *testing.T) {
	admin := newUser(t, "SUPER_ADMIN")
	target := newUser(t)
	session := mustConnect(t, connectApp(t, admin, oauthserver.AccessWrite).AccessToken)

	names := toolNames(t, session)
	assert.Len(t, names, len(allTools()))
	assert.Contains(t, names, "ban-users")
	assert.Contains(t, names, "query-logs")

	res, text := call(t, session, "whoami", nil)
	require.False(t, res.IsError, text)
	assert.Contains(t, text, admin.Email)
	assert.Contains(t, text, `"access":"write"`)
	assert.Contains(t, text, "SUPER_ADMIN")

	res, text = call(t, session, "get-user", map[string]any{"email": target.Email})
	require.False(t, res.IsError, text)
	assert.Contains(t, text, target.ID.String())

	res, text = call(t, session, "ban-users", map[string]any{"user_ids": []string{target.ID.String()}})
	require.False(t, res.IsError, text)
	assert.Contains(t, text, `"updated":1`)
	banned, err := testRepo.GetUser(target.ID)
	require.NoError(t, err)
	assert.NotNil(t, banned.BannedAt)
	assert.Nil(t, banned.ScheduledForDeletionOn)

	res, text = call(t, session, "unban-users", map[string]any{"user_ids": []string{target.ID.String()}})
	require.False(t, res.IsError, text)
	unbanned, err := testRepo.GetUser(target.ID)
	require.NoError(t, err)
	assert.Nil(t, unbanned.BannedAt)

	// Every call is audited, with its arguments.
	audit, err := testRepo.QueryMcpAuditLogs(50, nil, &admin.ID, "")
	require.NoError(t, err)
	tools := []string{}
	for _, e := range audit.Entries {
		tools = append(tools, e.Tool)
	}
	assert.ElementsMatch(t, []string{"whoami", "get-user", "ban-users", "unban-users"}, tools)
	assert.Contains(t, audit.Entries[0].Arguments, target.ID.String())
}

func TestReadOnlyConnectionHasNoWriteTools(t *testing.T) {
	admin := newUser(t, "SUPER_ADMIN")
	session := mustConnect(t, connectApp(t, admin, oauthserver.AccessRead).AccessToken)

	names := toolNames(t, session)
	for _, tool := range allTools() {
		assert.Equal(t, !tool.write, slices.Contains(names, tool.definition.Name), tool.definition.Name)
	}

	res, text := call(t, session, "whoami", nil)
	require.False(t, res.IsError, text)
	assert.Contains(t, text, `"access":"read"`)

	_, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "ban-users", Arguments: map[string]any{"user_ids": []string{uuid.NewString()}}})
	assert.Error(t, err)
}

func TestReadOnlyCallerIsRefusedWritesByTheRoutes(t *testing.T) {
	// Defense in depth: even a dispatched write is refused for a read only caller.
	admin := newUser(t, "SUPER_ADMIN")
	target := newUser(t)
	body := fmt.Sprintf(`{"action":"ban","user_ids":["%s"]}`, target.ID)
	req := httptest.NewRequest(http.MethodPost, "/v1/admin/users/ban", strings.NewReader(body))
	req = req.WithContext(middleware.WithMCPCaller(req.Context(), &middleware.MCPCaller{UserID: admin.ID, ReadOnly: true}))
	rec := httptest.NewRecorder()
	testRouter.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusForbidden, rec.Code)
	assert.Contains(t, rec.Body.String(), "read only")

	stored, err := testRepo.GetUser(target.ID)
	require.NoError(t, err)
	assert.Nil(t, stored.BannedAt)
}

func TestGalleryAdminOnlyGetsGalleryTools(t *testing.T) {
	galleryAdmin := newUser(t, "GALLERY_ADMIN")
	session := mustConnect(t, connectApp(t, galleryAdmin, oauthserver.AccessWrite).AccessToken)
	assert.ElementsMatch(t, []string{"whoami", "list-generations", "get-generation", "review-gallery"}, toolNames(t, session))

	res, text := call(t, session, "whoami", nil)
	require.False(t, res.IsError, text)
	assert.Contains(t, text, "GALLERY_ADMIN")
}

func TestOnlyAdminsCanApprove(t *testing.T) {
	normal := newUser(t)
	clientID := registerClient(t)
	_, challenge := pkcePair()
	_, err := testOAuth.Approve(context.Background(), normal.ID, &oauthserver.ApproveInput{
		ClientID:      clientID,
		RedirectURI:   testRedirectURI,
		CodeChallenge: challenge,
		Access:        oauthserver.AccessRead,
	})
	assert.ErrorIs(t, err, oauthserver.ErrNotAdmin)
}

func TestDemotedAdminLosesAccess(t *testing.T) {
	admin := newUser(t, "SUPER_ADMIN")
	token := connectApp(t, admin, oauthserver.AccessWrite).AccessToken
	mustConnect(t, token)

	require.NoError(t, testRepo.DB.User.UpdateOneID(admin.ID).ClearRoles().Exec(context.Background()))
	_, err := connect(t, token)
	assert.Error(t, err)
}

func TestRevokedConnectionLosesAccess(t *testing.T) {
	admin := newUser(t, "SUPER_ADMIN")
	token := connectApp(t, admin, oauthserver.AccessWrite).AccessToken
	mustConnect(t, token)

	apps, err := testOAuth.ListGrants(admin.ID)
	require.NoError(t, err)
	require.Len(t, apps, 1)
	assert.Equal(t, "Test Client", apps[0].ClientName)
	assert.Equal(t, oauthserver.AccessWrite, apps[0].Access)

	// Another user can't revoke it, and learns nothing about it.
	other := newUser(t, "SUPER_ADMIN")
	assert.ErrorIs(t, testOAuth.RevokeGrant(other.ID, apps[0].ID), oauthserver.ErrGrantNotFound)

	require.NoError(t, testOAuth.RevokeGrant(admin.ID, apps[0].ID))
	_, err = connect(t, token)
	assert.Error(t, err)
	apps, err = testOAuth.ListGrants(admin.ID)
	require.NoError(t, err)
	assert.Empty(t, apps)
}

func TestRefreshRotatesAndReuseRevokes(t *testing.T) {
	admin := newUser(t, "SUPER_ADMIN")
	first := connectApp(t, admin, oauthserver.AccessWrite)

	status, body := postToken(t, url.Values{"grant_type": {"refresh_token"}, "client_id": {first.clientID}, "refresh_token": {first.RefreshToken}})
	require.Equal(t, http.StatusOK, status, body)
	second := body["access_token"].(string)
	mustConnect(t, second)

	// Presenting the retired refresh token again revokes the whole connection.
	status, body = postToken(t, url.Values{"grant_type": {"refresh_token"}, "client_id": {first.clientID}, "refresh_token": {first.RefreshToken}})
	assert.Equal(t, http.StatusBadRequest, status)
	assert.Equal(t, "invalid_grant", body["error"])
	_, err := connect(t, second)
	assert.Error(t, err)
}

func TestCodeCannotBeExchangedTwice(t *testing.T) {
	admin := newUser(t, "SUPER_ADMIN")
	clientID := registerClient(t)
	verifier, challenge := pkcePair()
	approved, err := testOAuth.Approve(context.Background(), admin.ID, &oauthserver.ApproveInput{
		ClientID: clientID, RedirectURI: testRedirectURI, CodeChallenge: challenge, Access: oauthserver.AccessWrite,
	})
	require.NoError(t, err)
	redirect, _ := url.Parse(approved.RedirectURL)
	form := url.Values{
		"grant_type": {"authorization_code"}, "client_id": {clientID}, "code": {redirect.Query().Get("code")},
		"redirect_uri": {testRedirectURI}, "code_verifier": {verifier},
	}
	status, body := postToken(t, form)
	require.Equal(t, http.StatusOK, status, body)
	token := body["access_token"].(string)

	status, body = postToken(t, form)
	assert.Equal(t, http.StatusBadRequest, status)
	assert.Equal(t, "invalid_grant", body["error"])
	_, err = connect(t, token)
	assert.Error(t, err, "replaying the code revokes the grant it minted")
}

func TestWrongVerifierIsRefused(t *testing.T) {
	admin := newUser(t, "SUPER_ADMIN")
	clientID := registerClient(t)
	_, challenge := pkcePair()
	approved, err := testOAuth.Approve(context.Background(), admin.ID, &oauthserver.ApproveInput{
		ClientID: clientID, RedirectURI: testRedirectURI, CodeChallenge: challenge, Access: oauthserver.AccessRead,
	})
	require.NoError(t, err)
	redirect, _ := url.Parse(approved.RedirectURL)
	otherVerifier, _ := pkcePair()
	status, body := postToken(t, url.Values{
		"grant_type": {"authorization_code"}, "client_id": {clientID}, "code": {redirect.Query().Get("code")},
		"redirect_uri": {testRedirectURI}, "code_verifier": {otherVerifier},
	})
	assert.Equal(t, http.StatusBadRequest, status)
	assert.Equal(t, "invalid_grant", body["error"])
}

func TestUnregisteredRedirectIsNotFollowed(t *testing.T) {
	clientID := registerClient(t)
	_, challenge := pkcePair()
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := noRedirect.Get(testServer.URL + "/oauth/authorize?" + url.Values{
		"response_type": {"code"}, "client_id": {clientID}, "redirect_uri": {"https://evil.example/cb"},
		"code_challenge": {challenge}, "code_challenge_method": {"S256"},
	}.Encode())
	require.NoError(t, err)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
	assert.Empty(t, resp.Header.Get("Location"))
	assert.Contains(t, string(body), "redirect_uri")
}

func TestInvalidArgumentsAreRejected(t *testing.T) {
	admin := newUser(t, "SUPER_ADMIN")
	session := mustConnect(t, connectApp(t, admin, oauthserver.AccessWrite).AccessToken)

	res, text := call(t, session, "get-user", map[string]any{"nickname": "x"})
	assert.True(t, res.IsError)
	assert.Contains(t, text, "invalid arguments")

	res, text = call(t, session, "review-gallery", map[string]any{"generation_output_ids": []string{uuid.NewString()}, "gallery_status": "published"})
	assert.True(t, res.IsError)
	assert.Contains(t, text, "invalid arguments")

	ids := make([]string, maxIDsPerCall+1)
	for i := range ids {
		ids[i] = uuid.NewString()
	}
	res, text = call(t, session, "ban-users", map[string]any{"user_ids": ids})
	assert.True(t, res.IsError)
	assert.Contains(t, text, "invalid arguments")
}

func TestUpdateGenerationModel(t *testing.T) {
	admin := newUser(t, "SUPER_ADMIN")
	session := mustConnect(t, connectApp(t, admin, oauthserver.AccessWrite).AccessToken)

	res, text := call(t, session, "update-generation-model", map[string]any{"model_id": repository.MOCK_GENERATION_MODEL_ID, "is_hidden": true, "display_weight": 7})
	require.False(t, res.IsError, text)
	assert.Contains(t, text, `"is_hidden":true`)
	assert.Contains(t, text, `"display_weight":7`)

	res, text = call(t, session, "list-generation-models", nil)
	require.False(t, res.IsError, text)
	assert.Contains(t, text, repository.MOCK_GENERATION_MODEL_ID)

	res, text = call(t, session, "update-generation-model", map[string]any{"model_id": repository.MOCK_GENERATION_MODEL_ID, "is_hidden": false})
	require.False(t, res.IsError, text)
}

func TestGenerationModelLifecycle(t *testing.T) {
	admin := newUser(t, "SUPER_ADMIN")
	session := mustConnect(t, connectApp(t, admin, oauthserver.AccessWrite).AccessToken)
	id := uuid.NewString()

	// A scheduler that doesn't exist is refused.
	res, text := call(t, session, "create-generation-model", map[string]any{
		"id": id, "name_in_worker": "Test Model", "short_name": "test", "default_scheduler_id": uuid.NewString(),
	})
	assert.True(t, res.IsError)
	assert.Contains(t, text, "no scheduler with id")

	res, text = call(t, session, "create-generation-model", map[string]any{
		"id": id, "name_in_worker": "Test Model", "short_name": "test", "default_scheduler_id": repository.MOCK_SCHEDULER_ID,
		"default_width": 1024, "default_height": 1024, "default_inference_steps": 28,
	})
	require.False(t, res.IsError, text)
	assert.Contains(t, text, `"is_active":true`)
	assert.Contains(t, text, `"is_hidden":true`)
	assert.Contains(t, text, `"is_default":false`)
	assert.Contains(t, text, `"scheduler_ids":["`+repository.MOCK_SCHEDULER_ID+`"]`)

	// The server sees it at once, with a default scheduler generations can use.
	model := shared.GetCache().GetGenerationModelByID(uuid.MustParse(id))
	require.NotNil(t, model)
	assert.Equal(t, uuid.MustParse(repository.MOCK_SCHEDULER_ID), shared.GetCache().GetDefaultSchedulerIDForModel(model.ID))
	assert.True(t, shared.GetCache().IsValidGenerationModelID(model.ID))

	res, text = call(t, session, "create-generation-model", map[string]any{
		"name_in_worker": "Test Model", "short_name": "again", "default_scheduler_id": repository.MOCK_SCHEDULER_ID,
	})
	assert.True(t, res.IsError)
	assert.Contains(t, text, "already exists")

	res, text = call(t, session, "list-generation-models", nil)
	require.False(t, res.IsError, text)
	assert.Contains(t, text, id)

	res, text = call(t, session, "delete-generation-model", map[string]any{"model_id": id})
	require.False(t, res.IsError, text)
	assert.Nil(t, shared.GetCache().GetGenerationModelByID(uuid.MustParse(id)))
	exists, err := testRepo.DB.GenerationModel.Query().Where(generationmodel.IDEQ(uuid.MustParse(id))).Exist(context.Background())
	require.NoError(t, err)
	assert.False(t, exists)

	res, text = call(t, session, "delete-generation-model", map[string]any{"model_id": id})
	assert.True(t, res.IsError)
	assert.Contains(t, text, "not found")

	// A model with generations keeps them: deleting it is refused.
	_, err = testRepo.CreateMockGenerationForDeletion(context.Background())
	require.NoError(t, err)
	res, text = call(t, session, "delete-generation-model", map[string]any{"model_id": repository.MOCK_GENERATION_MODEL_ID})
	assert.True(t, res.IsError)
	assert.Contains(t, text, "deactivate and hide it instead")
	n, err := testRepo.DB.Generation.Query().Where(generation.ModelIDEQ(uuid.MustParse(repository.MOCK_GENERATION_MODEL_ID))).Count(context.Background())
	require.NoError(t, err)
	assert.Positive(t, n)
}

func TestNewModelWithNewScheduler(t *testing.T) {
	admin := newUser(t, "SUPER_ADMIN")
	session := mustConnect(t, connectApp(t, admin, oauthserver.AccessWrite).AccessToken)

	res, text := call(t, session, "create-scheduler", map[string]any{"name_in_worker": "test_scheduler"})
	require.False(t, res.IsError, text)
	var sched struct {
		ID string `json:"id"`
	}
	require.NoError(t, json.Unmarshal([]byte(text), &sched))
	assert.True(t, shared.GetCache().IsValidShedulerID(uuid.MustParse(sched.ID)))

	res, text = call(t, session, "create-scheduler", map[string]any{"name_in_worker": "test_scheduler"})
	assert.True(t, res.IsError)
	assert.Contains(t, text, "already exists")

	modelID := uuid.NewString()
	res, text = call(t, session, "create-generation-model", map[string]any{
		"id": modelID, "name_in_worker": "Scheduler Test Model", "short_name": "stm",
		"default_scheduler_id": sched.ID, "scheduler_ids": []string{repository.MOCK_SCHEDULER_ID},
	})
	require.False(t, res.IsError, text)
	assert.Equal(t, uuid.MustParse(sched.ID), shared.GetCache().GetDefaultSchedulerIDForModel(uuid.MustParse(modelID)))
	assert.ElementsMatch(t, []uuid.UUID{uuid.MustParse(sched.ID), uuid.MustParse(repository.MOCK_SCHEDULER_ID)},
		shared.GetCache().GetCompatibleSchedulerIDsForModel(context.Background(), uuid.MustParse(modelID)))

	// In use by the model: refused.
	res, text = call(t, session, "delete-scheduler", map[string]any{"scheduler_id": sched.ID})
	assert.True(t, res.IsError)
	assert.Contains(t, text, "used by generations or models")

	res, text = call(t, session, "update-generation-model", map[string]any{"model_id": modelID, "scheduler_ids": []string{uuid.NewString()}})
	assert.True(t, res.IsError)
	assert.Contains(t, text, "no scheduler with id")

	// Changing the default keeps it among the compatible schedulers; the old one goes with the new list.
	res, text = call(t, session, "update-generation-model", map[string]any{
		"model_id": modelID, "default_scheduler_id": repository.MOCK_SCHEDULER_ID, "scheduler_ids": []string{},
		"short_name": "stm2", "default_inference_steps": 30,
	})
	require.False(t, res.IsError, text)
	assert.Contains(t, text, `"scheduler_ids":["`+repository.MOCK_SCHEDULER_ID+`"]`)
	assert.Contains(t, text, `"short_name":"stm2"`)
	assert.Contains(t, text, `"default_inference_steps":30`)
	assert.Equal(t, []uuid.UUID{uuid.MustParse(repository.MOCK_SCHEDULER_ID)},
		shared.GetCache().GetCompatibleSchedulerIDsForModel(context.Background(), uuid.MustParse(modelID)))

	res, text = call(t, session, "delete-scheduler", map[string]any{"scheduler_id": sched.ID})
	require.False(t, res.IsError, text)
	assert.False(t, shared.GetCache().IsValidShedulerID(uuid.MustParse(sched.ID)))

	// A scheduler that generations were made with keeps them.
	_, err := testRepo.CreateMockGenerationForDeletion(context.Background())
	require.NoError(t, err)
	res, text = call(t, session, "delete-scheduler", map[string]any{"scheduler_id": repository.MOCK_SCHEDULER_ID})
	assert.True(t, res.IsError)
	assert.Contains(t, text, "used by generations or models")

	res, text = call(t, session, "delete-generation-model", map[string]any{"model_id": modelID})
	require.False(t, res.IsError, text)
}

func TestUpscaleModelLifecycle(t *testing.T) {
	admin := newUser(t, "SUPER_ADMIN")
	session := mustConnect(t, connectApp(t, admin, oauthserver.AccessWrite).AccessToken)

	res, text := call(t, session, "create-upscale-model", map[string]any{"name_in_worker": "TestUpscaler"})
	require.False(t, res.IsError, text)
	var created struct {
		ID string `json:"id"`
	}
	require.NoError(t, json.Unmarshal([]byte(text), &created))
	assert.Contains(t, text, `"is_hidden":true`)
	assert.True(t, shared.GetCache().IsValidUpscaleModelID(uuid.MustParse(created.ID)))

	res, text = call(t, session, "update-upscale-model", map[string]any{"model_id": created.ID, "is_default": true, "is_hidden": false})
	require.False(t, res.IsError, text)
	assert.Contains(t, text, `"is_default":true`)
	mock, err := testRepo.DB.UpscaleModel.Get(context.Background(), uuid.MustParse(repository.MOCK_UPSCALE_MODEL_ID))
	require.NoError(t, err)
	assert.False(t, mock.IsDefault)

	// The default can't be deleted.
	res, text = call(t, session, "delete-upscale-model", map[string]any{"model_id": created.ID})
	assert.True(t, res.IsError)
	assert.Contains(t, text, "make another model the default first")

	res, text = call(t, session, "update-upscale-model", map[string]any{"model_id": created.ID, "is_default": false})
	require.False(t, res.IsError, text)
	res, text = call(t, session, "delete-upscale-model", map[string]any{"model_id": created.ID})
	require.False(t, res.IsError, text)
	assert.False(t, shared.GetCache().IsValidUpscaleModelID(uuid.MustParse(created.ID)))

	// A model with upscales keeps them: deleting it is refused.
	_, err = testRepo.CreateMockUpscaleForDeletion(context.Background())
	require.NoError(t, err)
	res, text = call(t, session, "delete-upscale-model", map[string]any{"model_id": repository.MOCK_UPSCALE_MODEL_ID})
	assert.True(t, res.IsError)
	assert.Contains(t, text, "deactivate and hide it instead")
}

func TestBannedAdminLosesAccess(t *testing.T) {
	admin := newUser(t, "SUPER_ADMIN")
	token := connectApp(t, admin, oauthserver.AccessWrite).AccessToken
	require.NoError(t, testRepo.DB.User.Update().Where(user.IDEQ(admin.ID)).SetBannedAt(time.Now()).Exec(context.Background()))
	_, err := connect(t, token)
	assert.Error(t, err)
}

// Every tool must point at a route that exists, with a schema clients can use.
func TestEveryToolIsRouted(t *testing.T) {
	require.False(t, testRouter.Match(chi.NewRouteContext(), http.MethodGet, "/v1/admin/no-such-route"))
	seen := map[string]bool{}
	for _, tool := range allTools() {
		name := tool.definition.Name
		assert.False(t, seen[name], "duplicate tool %s", name)
		seen[name] = true
		assert.True(t, testRouter.Match(chi.NewRouteContext(), tool.method, tool.path), "%s: %s %s is not routed", name, tool.method, tool.path)
		assert.NotEmpty(t, tool.definition.Description, name)
		schema, err := json.Marshal(tool.definition.InputSchema)
		require.NoError(t, err)
		assert.Contains(t, string(schema), `"type":"object"`, name)
		if tool.write {
			assert.False(t, tool.definition.Annotations.ReadOnlyHint, name)
			assert.NotNil(t, tool.definition.Annotations.DestructiveHint, name)
		} else {
			assert.True(t, tool.definition.Annotations.ReadOnlyHint, name)
			assert.Equal(t, http.MethodGet, tool.method, "%s: read only tools must be GET routes", name)
		}
	}
}

func TestReadToolsAnswer(t *testing.T) {
	admin := newUser(t, "SUPER_ADMIN")
	target := newUser(t)
	session := mustConnect(t, connectApp(t, admin, oauthserver.AccessRead).AccessToken)

	var lokiQuery url.Values
	loki := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user, pass, ok := r.BasicAuth(); !ok || user != "pusher" || pass != "s3cret" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch {
		case r.URL.Path == "/loki/api/v1/query_range":
			lokiQuery = r.URL.Query()
			now := time.Now().UnixNano()
			fmt.Fprintf(w, `{"status":"success","data":{"resultType":"streams","result":[
				{"stream":{"application":"sc-server","severity":"error"},"values":[["%d","older line"],["%d","newest line"]]}]}}`, now-2000, now-1000)
		case strings.HasPrefix(r.URL.Path, "/loki/api/v1/label/"):
			fmt.Fprint(w, `{"status":"success","data":["b","a"]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer loki.Close()
	// Production only sets the push URL the services log to; queries go to
	// the same Loki with its credentials.
	pushURL, err := url.Parse(loki.URL + "/loki/api/v1/push")
	require.NoError(t, err)
	pushURL.User = url.UserPassword("pusher", "s3cret")
	env := utils.GetEnv()
	origPush, origQuery := env.LokiPushUrl, env.LokiQueryUrl
	env.LokiPushUrl, env.LokiQueryUrl = pushURL.String(), ""
	defer func() { env.LokiPushUrl, env.LokiQueryUrl = origPush, origQuery }()

	for _, c := range []struct {
		tool string
		args map[string]any
		want string
	}{
		{"list-users", map[string]any{"per_page": 5}, `"users"`},
		{"get-user", map[string]any{"user_id": target.ID.String()}, `"counts"`},
		{"list-user-operations", map[string]any{"user_id": target.ID.String()}, `"operations"`},
		{"list-credit-types", nil, `[`},
		{"search-banned-domains", map[string]any{"search": "mail"}, `"domains"`},
		{"get-stats", map[string]any{"hours": 48}, `"activity"`},
		{"get-system-health", nil, `"sc_worker_healthy"`},
		{"list-generation-models", nil, `"models"`},
		{"list-schedulers", nil, repository.MOCK_SCHEDULER_ID},
		{"list-upscale-models", nil, repository.MOCK_UPSCALE_MODEL_ID},
		{"list-log-sources", nil, `"applications":["a","b"]`},
		{"query-logs", map[string]any{"applications": []string{"sc-server"}, "search": "panic (x)", "since": "2h", "limit": 10}, `"line":"newest line"`},
		{"list-mcp-audit-log", map[string]any{"per_page": 5}, `"entries"`},
	} {
		res, text := call(t, session, c.tool, c.args)
		if assert.False(t, res.IsError, "%s: %s", c.tool, text) {
			assert.Contains(t, text, c.want, c.tool)
		}
	}

	require.NotNil(t, lokiQuery)
	assert.Empty(t, lokiQuery.Get("token"))
	assert.Equal(t, `{logger="root",application=~"sc-server"} |~ "(?i)panic \\(x\\)"`, lokiQuery.Get("query"))
	assert.Equal(t, "10", lokiQuery.Get("limit"))

	res, text := call(t, session, "get-user", map[string]any{"user_id": uuid.NewString()})
	assert.True(t, res.IsError)
	assert.Contains(t, text, "User not found")

	res, text = call(t, session, "get-generation", map[string]any{"output_id": uuid.NewString()})
	assert.True(t, res.IsError)
	assert.Contains(t, text, "not found")

	res, text = call(t, session, "query-logs", map[string]any{"applications": []string{`sc"} or {x="`}})
	assert.True(t, res.IsError)
	assert.Contains(t, text, "invalid application")
}

func TestCreateGenerationChecksItsInput(t *testing.T) {
	admin := newUser(t, "SUPER_ADMIN")
	session := mustConnect(t, connectApp(t, admin, oauthserver.AccessWrite).AccessToken)

	res, text := call(t, session, "create-generation", map[string]any{"model_id": uuid.NewString()})
	assert.True(t, res.IsError)
	assert.Contains(t, text, "invalid arguments")

	res, text = call(t, session, "create-generation", map[string]any{"prompt": "a red apple", "model_id": uuid.NewString()})
	assert.True(t, res.IsError)
	assert.Contains(t, text, "unknown model_id")

	res, text = call(t, session, "create-generation", map[string]any{"prompt": "a red apple", "width": 4096})
	assert.True(t, res.IsError)
	assert.Contains(t, text, "invalid arguments")

	res, text = call(t, session, "create-generation", map[string]any{"prompt": "a red apple", "model_id": repository.MOCK_GENERATION_MODEL_ID, "guidance_scale": 50})
	assert.True(t, res.IsError)
	assert.Contains(t, text, "guidance_scale")
}

func TestCreateGenerationIsForSuperAdminsWithWriteAccess(t *testing.T) {
	gallery := newUser(t, "GALLERY_ADMIN")
	assert.NotContains(t, toolNames(t, mustConnect(t, connectApp(t, gallery, oauthserver.AccessWrite).AccessToken)), "create-generation")

	admin := newUser(t, "SUPER_ADMIN")
	assert.NotContains(t, toolNames(t, mustConnect(t, connectApp(t, admin, oauthserver.AccessRead).AccessToken)), "create-generation")
}
