package app

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/durokukie/kukie-api/internal/config"
	"github.com/durokukie/kukie-api/internal/testsupport"
)

// fakeGitHub 는 GitHub OAuth·API 를 흉내 낸다. code 가 "good" 일 때만 토큰을 준다.
func fakeGitHub(t *testing.T) *httptest.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /login/oauth/access_token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.Form.Get("code") != "good" || r.Form.Get("client_id") != "cid" {
			_, _ = io.WriteString(w, `{"error":"bad_verification_code"}`) // GitHub 은 틀려도 200 이다
			return
		}
		_, _ = io.WriteString(w, `{"access_token":"gho_test"}`)
	})
	mux.HandleFunc("GET /user", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"id":42,"login":"octo","name":"Octo Cat","avatar_url":"https://avatars.example/octo"}`)
	})
	mux.HandleFunc("GET /user/emails", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `[{"email":"other@example.com","primary":false,"verified":true},{"email":" Octo@Example.com ","primary":true,"verified":true}]`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

type client struct {
	t *testing.T
	h http.Handler
}

func (c client) do(method, path, body string, headers ...string) *httptest.ResponseRecorder {
	c.t.Helper()
	req := httptest.NewRequestWithContext(c.t.Context(), method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	rec := httptest.NewRecorder()
	c.h.ServeHTTP(rec, req)
	return rec
}

func decode[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &v), rec.Body.String())
	return v
}

// cookieHeader 는 Set-Cookie 응답을 다음 요청의 Cookie 헤더로 바꾼다 (값이 빈 지우기 쿠키는 뺀다).
func cookieHeader(rec *httptest.ResponseRecorder) string {
	var parts []string
	for _, c := range rec.Result().Cookies() {
		if c.Value != "" {
			parts = append(parts, c.Name+"="+c.Value)
		}
	}
	return strings.Join(parts, "; ")
}

type tokens struct {
	AccessToken  string `json:"accessToken"`
	RefreshToken string `json:"refreshToken"`
	SignedUp     *bool  `json:"signedUp"`
}

// 2단계의 끝난 기준을 서버 안에서 시험한다: GitHub 로그인 → 쿠키 → /users/me → 재발급 → 로그아웃.
func TestGitHubLoginFlow(t *testing.T) {
	pool := testsupport.Postgres(t)
	rdb := testsupport.Redis(t)
	gh := fakeGitHub(t)

	cfg, err := config.LoadFrom(func(k string) string {
		return map[string]string{
			"JWT_SECRET": "kukie-test-secret-0123456789abcdef", "GITHUB_CLIENT_ID": "cid", "GITHUB_CLIENT_SECRET": "cs",
		}[k]
	})
	require.NoError(t, err)
	a := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), pool, rdb)
	a.GitHub.TokenURL = gh.URL + "/login/oauth/access_token"
	a.GitHub.APIURL = gh.URL
	c := client{t, a.Echo}
	sameOrigin := []string{"Sec-Fetch-Site", "same-origin"}

	// 1. 첫 로그인 = 가입
	rec := c.do("POST", "/auth/oauth/github", `{"code":"good","redirectUri":"https://dev.durokukie.com/auth/callback"}`)
	require.Equal(t, 200, rec.Code, rec.Body.String())
	first := decode[tokens](t, rec)
	assert.True(t, *first.SignedUp)
	assert.Len(t, rec.Result().Cookies(), 4, "access·refresh + 접두사 없는 옛 쿠키 지우기 둘")
	browser := cookieHeader(rec)
	assert.Contains(t, browser, "__Host-kukie_access=")

	// 2. 쿠키로 /users/me
	rec = c.do("GET", "/users/me", "", append([]string{"Cookie", browser}, sameOrigin...)...)
	require.Equal(t, 200, rec.Code, rec.Body.String())
	me := decode[map[string]any](t, rec)
	assert.Equal(t, "Octo Cat", me["name"])
	assert.Equal(t, "octo@example.com", me["email"], "이메일은 trim + 소문자")
	assert.Equal(t, false, me["hasPassword"])
	assert.Equal(t, "octo", me["githubLogin"])
	assert.Equal(t, false, me["servingEnabled"])
	assert.Equal(t, false, me["hostingEnabled"])
	assert.Len(t, me, 7, "Kotlin UserResponse 필드 7개 그대로")

	// 3. Bearer 헤더로도 된다 (에이전트가 이 길을 쓴다)
	assert.Equal(t, 200, c.do("GET", "/users/me", "", "Authorization", "Bearer "+first.AccessToken).Code)

	// 4. 인증 실패 모양
	unauth := []struct {
		name    string
		headers []string
		code    int
		errCode string
	}{
		{"nothing", nil, 401, "UNAUTHORIZED"},
		{"cross-site cookie", []string{"Cookie", browser, "Sec-Fetch-Site", "cross-site"}, 403, "CROSS_SITE_COOKIE"},
		{"broken bearer", []string{"Authorization", "Bearer abc"}, 401, "INVALID_TOKEN"},
		{"refresh token as access", []string{"Authorization", "Bearer " + first.RefreshToken}, 401, "INVALID_TOKEN"},
		{"not bearer, cookie ignored", append([]string{"Authorization", "Basic x", "Cookie", browser}, sameOrigin...), 401, "UNAUTHORIZED"},
	}
	for _, tt := range unauth {
		rec := c.do("GET", "/users/me", "", tt.headers...)
		assert.Equal(t, tt.code, rec.Code, tt.name)
		assert.Equal(t, tt.errCode, decode[map[string]string](t, rec)["code"], tt.name)
	}

	// 5. 두 번째 로그인은 가입이 아니다
	rec = c.do("POST", "/auth/oauth/github", `{"code":"good","redirectUri":"x"}`)
	require.Equal(t, 200, rec.Code)
	assert.False(t, *decode[tokens](t, rec).SignedUp)

	// 6. 재발급: 쿠키로
	rec = c.do("POST", "/auth/refresh", "", append([]string{"Cookie", browser}, sameOrigin...)...)
	require.Equal(t, 200, rec.Code, rec.Body.String())
	second := decode[tokens](t, rec)
	assert.NotEqual(t, first.RefreshToken, second.RefreshToken)

	// 7. 방금 바뀐 옛 토큰이 10초 안에 다시 오면(다른 탭) 지금 토큰을 그대로 준다
	rec = c.do("POST", "/auth/refresh", `{"refreshToken":"`+first.RefreshToken+`"}`)
	require.Equal(t, 200, rec.Code, rec.Body.String())
	assert.Equal(t, second.RefreshToken, decode[tokens](t, rec).RefreshToken)

	// 8. 한 번 더 돌린 뒤 맨 처음 토큰이 오면 재사용(도난 의심) → 그 세션을 지운다
	rec = c.do("POST", "/auth/refresh", `{"refreshToken":"`+second.RefreshToken+`"}`)
	require.Equal(t, 200, rec.Code)
	third := decode[tokens](t, rec)
	rec = c.do("POST", "/auth/refresh", `{"refreshToken":"`+first.RefreshToken+`"}`)
	assert.Equal(t, 401, rec.Code)
	rec = c.do("POST", "/auth/refresh", `{"refreshToken":"`+third.RefreshToken+`"}`)
	assert.Equal(t, 401, rec.Code, "세션이 지워져 지금 토큰도 더는 못 쓴다")

	// 9. 로그아웃은 그 세션만 끊고 쿠키를 지운다
	rec = c.do("POST", "/auth/oauth/github", `{"code":"good","redirectUri":"x"}`)
	login := decode[tokens](t, rec)
	rec = c.do("DELETE", "/auth/logout", "", "Authorization", "Bearer "+login.AccessToken)
	require.Equal(t, 204, rec.Code, rec.Body.String())
	for _, ck := range rec.Result().Cookies() {
		assert.Empty(t, ck.Value)
		assert.Equal(t, -1, ck.MaxAge, "Max-Age=0")
	}
	assert.Equal(t, 401, c.do("POST", "/auth/refresh", `{"refreshToken":"`+login.RefreshToken+`"}`).Code)

	// 10. 그 밖의 실패
	rec = c.do("POST", "/auth/oauth/github", `{"code":"bad","redirectUri":"x"}`)
	assert.Equal(t, 401, rec.Code)
	assert.Equal(t, "OAUTH_LOGIN_FAILED", decode[map[string]string](t, rec)["code"])
	assert.Equal(t, 400, c.do("POST", "/auth/oauth/google", `{"code":"x","redirectUri":"x"}`).Code, "google 은 아직 옮기지 않았다")
	assert.Equal(t, 400, c.do("POST", "/auth/oauth/github", `{"code":"  ","redirectUri":"x"}`).Code, "@NotBlank 처럼 공백만 있는 값은 거절")
	assert.Equal(t, 401, c.do("POST", "/auth/refresh", "").Code, "본문도 쿠키도 없으면 UNAUTHORIZED")

	// 11. Redis 키가 Kotlin 과 같은 모양이다
	var userID string
	require.NoError(t, pool.QueryRow(t.Context(), `select id::text from tbl_user where github_id = 42`).Scan(&userID))
	n, err := rdb.Exists(t.Context(), "refresh-token:{"+userID+"}:sessions").Result()
	require.NoError(t, err)
	assert.Equal(t, int64(1), n)
	keys, err := rdb.Keys(t.Context(), "active-users:m:*").Result()
	require.NoError(t, err)
	assert.NotEmpty(t, keys, "인증된 요청은 활성 사용자로 기록된다")
}

// 그 GitHub 계정이 이미 다른 회원에게 연결돼 있으면, 가입은 시키되 연결은 하지 않는다 (Kotlin linkGitHubIfFree).
func TestGitHubAccountAlreadyLinkedElsewhere(t *testing.T) {
	pool := testsupport.Postgres(t)
	rdb := testsupport.Redis(t)
	gh := fakeGitHub(t)
	_, err := pool.Exec(t.Context(), `insert into tbl_user (id, name, email, github_id, github_login, created_at, updated_at)
		values (gen_random_uuid(), 'someone', 'someone@example.com', 42, 'octo', now(), now())`)
	require.NoError(t, err)

	cfg, err := config.LoadFrom(func(k string) string {
		return map[string]string{"JWT_SECRET": "kukie-test-secret-0123456789abcdef", "GITHUB_CLIENT_ID": "cid", "GITHUB_CLIENT_SECRET": "cs", "AUTH_COOKIE_SECURE": "false"}[k]
	})
	require.NoError(t, err)
	a := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), pool, rdb)
	a.GitHub.TokenURL, a.GitHub.APIURL = gh.URL+"/login/oauth/access_token", gh.URL
	c := client{t, a.Echo}

	rec := c.do("POST", "/auth/oauth/github", `{"code":"good","redirectUri":"x"}`)
	require.Equal(t, 200, rec.Code, rec.Body.String())
	assert.True(t, *decode[tokens](t, rec).SignedUp)
	assert.Contains(t, cookieHeader(rec), "kukie_access=", "로컬 http 는 __Host- 접두사 없이")
	assert.NotContains(t, cookieHeader(rec), "__Host-")

	rec = c.do("GET", "/users/me", "", "Cookie", cookieHeader(rec), "Sec-Fetch-Site", "same-origin")
	require.Equal(t, 200, rec.Code)
	me := decode[map[string]any](t, rec)
	assert.Equal(t, "octo@example.com", me["email"])
	assert.Nil(t, me["githubLogin"], "연결은 하지 않는다 (null)")
}
