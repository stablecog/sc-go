package oauthserver

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIssuerAndDerivedURLs(t *testing.T) {
	issuer := Issuer("https://api.stablecog.example/")
	assert.Equal(t, "https://api.stablecog.example", issuer)
	assert.Equal(t, "https://api.stablecog.example/mcp", ResourceURL(issuer))
	assert.Equal(t, "https://api.stablecog.example/.well-known/oauth-protected-resource", ResourceMetadataURL(issuer))
	assert.Equal(t, "https://api.stablecog.example/oauth/consent", ConsentURL(issuer))
}

func TestAuthorizationServerMetadataJSON(t *testing.T) {
	raw, err := json.Marshal(NewAuthorizationServerMetadata("https://api.stablecog.example"))
	require.NoError(t, err)
	var doc map[string]any
	require.NoError(t, json.Unmarshal(raw, &doc))

	assert.Equal(t, "https://api.stablecog.example", doc["issuer"])
	assert.Equal(t, "https://api.stablecog.example/oauth/authorize", doc["authorization_endpoint"])
	assert.Equal(t, "https://api.stablecog.example/oauth/token", doc["token_endpoint"])
	assert.Equal(t, "https://api.stablecog.example/oauth/register", doc["registration_endpoint"])
	assert.Equal(t, []any{"S256"}, doc["code_challenge_methods_supported"])
	assert.Equal(t, []any{"none"}, doc["token_endpoint_auth_methods_supported"])
	assert.Equal(t, []any{"authorization_code", "refresh_token"}, doc["grant_types_supported"])
	assert.Equal(t, true, doc["client_id_metadata_document_supported"])
	assert.Equal(t, true, doc["authorization_response_iss_parameter_supported"])
	assert.NotContains(t, doc, "scopes_supported")
}
