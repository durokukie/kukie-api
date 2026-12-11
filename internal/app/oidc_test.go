package app

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// AWS STS 가 로그인 없이 가지러 오는 공개 경로
func TestOIDCPublicEndpoints(t *testing.T) {
	a := newTestApp(t, map[string]string{"WEB_APP_URL": "https://dev.durokukie.com/"})
	team := uuid.NewString()

	rec := a.do("GET", "/oidc/"+team+"/.well-known/openid-configuration", "")
	require.Equal(t, 200, rec.Code, rec.Body.String())
	assert.Equal(t, "max-age=300, public", rec.Header().Get("Cache-Control"))
	d := decode[map[string]any](t, rec)
	assert.Equal(t, "https://dev.durokukie.com/oidc/"+team, d["issuer"])
	assert.Equal(t, "https://dev.durokukie.com/oidc/"+team+"/jwks.json", d["jwks_uri"])
	assert.Equal(t, []any{"ES256"}, d["id_token_signing_alg_values_supported"])

	rec = a.do("GET", "/oidc/"+team+"/jwks.json", "")
	require.Equal(t, 200, rec.Code)
	keys := decode[map[string][]map[string]any](t, rec)["keys"]
	require.Len(t, keys, 1)
	assert.Equal(t, "EC", keys[0]["kty"])
	assert.Equal(t, "P-256", keys[0]["crv"])
	assert.NotContains(t, keys[0], "d", "개인 키는 절대 내보내지 않는다")

	st, cd := a.errCode("GET", "/oidc/not-a-uuid/jwks.json", "", nil)
	assert.Equal(t, []any{400, "BAD_REQUEST"}, []any{st, cd})
}
