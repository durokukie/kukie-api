package app

import (
	"crypto/sha256"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func fakeGoogle(t *testing.T, verified string) *httptest.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.Form.Get("code") != "good" || r.Form.Get("client_id") != "gid" || r.Form.Get("grant_type") != "authorization_code" {
			w.WriteHeader(400) // Google 은 틀린 코드에 400 invalid_grant
			_, _ = io.WriteString(w, `{"error":"invalid_grant"}`)
			return
		}
		_, _ = io.WriteString(w, `{"access_token":"ya29.test"}`)
	})
	mux.HandleFunc("GET /userinfo", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"email":"Goo@Example.com","email_verified":`+verified+`,"picture":"https://lh3.example/goo"}`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// Kotlin AuthIntegrationTest 의 Google 로그인·GitHub 연결·앱 넘겨주기 경우를 옮겼다.
func TestGoogleLogIn(t *testing.T) {
	a := newTestApp(t, nil)
	g := fakeGoogle(t, "true")
	a.Google.TokenURL, a.Google.UserInfoURL = g.URL+"/token", g.URL+"/userinfo"

	rec := a.do("POST", "/auth/oauth/google", `{"code":"good","redirectUri":"x"}`)
	require.Equal(t, 200, rec.Code, rec.Body.String())
	assert.True(t, *decode[tokens](t, rec).SignedUp)
	me := decode[map[string]any](t, a.do("GET", "/users/me", "", "Authorization", "Bearer "+decode[tokens](t, rec).AccessToken))
	assert.Equal(t, "goo@example.com", me["email"])
	assert.Equal(t, "Goo", me["name"], "이름이 없으면 이메일 앞부분")
	assert.Nil(t, me["githubLogin"], "Google 로그인은 GitHub 을 연결하지 않는다")

	again := a.do("POST", "/auth/oauth/google", `{"code":"good","redirectUri":"x"}`)
	assert.False(t, *decode[tokens](t, again).SignedUp)

	st, cd := a.errCode("POST", "/auth/oauth/google", `{"code":"bad","redirectUri":"x"}`, nil)
	assert.Equal(t, [2]any{401, "OAUTH_LOGIN_FAILED"}, [2]any{st, cd})
	st, _ = a.errCode("POST", "/auth/oauth/kakao", `{"code":"good","redirectUri":"x"}`, nil)
	assert.Equal(t, 400, st, "모르는 제공자")

	unverified := fakeGoogle(t, "false")
	a.Google.TokenURL, a.Google.UserInfoURL = unverified.URL+"/token", unverified.URL+"/userinfo"
	st, cd = a.errCode("POST", "/auth/oauth/google", `{"code":"good","redirectUri":"x"}`, nil)
	assert.Equal(t, [2]any{401, "OAUTH_LOGIN_FAILED"}, [2]any{st, cd}, "확인되지 않은 이메일")
}

func TestGitHubLink(t *testing.T) {
	a := newTestApp(t, nil)
	gh := fakeGitHub(t)
	a.GitHub.TokenURL, a.GitHub.APIURL = gh.URL+"/login/oauth/access_token", gh.URL
	// GitHub 계정 42 가 옛 회원에게 남아 있다
	_, err := a.pool.Exec(t.Context(), `insert into tbl_user (id, name, email, github_id, github_login, created_at, updated_at)
		values ('00000000-0000-7000-8000-0000000000aa', 'old', 'old@example.com', 42, 'octo', now(), now())`)
	require.NoError(t, err)
	_, me := a.user(t, "새사람", "new@example.com")

	st, cd := a.errCode("POST", "/auth/oauth/github/link", `{"code":"good","redirectUri":"x"}`, me)
	assert.Equal(t, 400, st, "연결에는 codeVerifier 가 필수: %s", cd)
	st, cd = a.errCode("POST", "/auth/oauth/github/link", `{"code":"bad","redirectUri":"x","codeVerifier":"v"}`, me)
	assert.Equal(t, [2]any{400, "GITHUB_LINK_FAILED"}, [2]any{st, cd})

	rec := a.do("POST", "/auth/oauth/github/link", `{"code":"good","redirectUri":"x","codeVerifier":"v"}`, me...)
	require.Equal(t, 200, rec.Code, rec.Body.String())
	assert.Equal(t, "octo", decode[map[string]any](t, rec)["githubLogin"])
	var oldID *int64
	require.NoError(t, a.pool.QueryRow(t.Context(), `select github_id from tbl_user where email = 'old@example.com'`).Scan(&oldID))
	assert.Nil(t, oldID, "옛 회원의 연결은 이 회원으로 옮겨진다")

	_, err = a.pool.Exec(t.Context(), `update tbl_user set github_id = 7, github_login = 'other' where email = 'new@example.com'`)
	require.NoError(t, err)
	st, cd = a.errCode("POST", "/auth/oauth/github/link", `{"code":"good","redirectUri":"x","codeVerifier":"v"}`, me)
	assert.Equal(t, [2]any{409, "GITHUB_ALREADY_LINKED"}, [2]any{st, cd})

	require.Equal(t, 204, a.do("DELETE", "/auth/oauth/github/link", "", me...).Code)
	assert.Nil(t, decode[map[string]any](t, a.do("GET", "/users/me", "", me...))["githubLogin"])
	assert.Equal(t, 204, a.do("DELETE", "/auth/oauth/github/link", "", me...).Code, "연결이 없어도 204")
}

func TestHandoff(t *testing.T) {
	a := newTestApp(t, nil)
	_, me := a.user(t, "앱", "app@example.com")
	verifier := "a-very-long-random-verifier-made-by-the-desktop-app"
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	st, _ := a.errCode("POST", "/auth/handoff", `{"codeChallenge":"x"}`, nil)
	assert.Equal(t, 401, st, "로그인한 웹 페이지만 발급한다")
	rec := a.do("POST", "/auth/handoff", `{"codeChallenge":"`+challenge+`"}`, me...)
	require.Equal(t, 200, rec.Code, rec.Body.String())
	issued := decode[map[string]any](t, rec)
	assert.Equal(t, float64(60), issued["expiresIn"])
	code := issued["code"].(string)
	assert.Len(t, code, 43, "32바이트 base64url")

	st, cd := a.errCode("POST", "/auth/exchange", `{"code":"`+code+`","codeVerifier":"wrong"}`, nil)
	assert.Equal(t, [2]any{401, "INVALID_HANDOFF_CODE"}, [2]any{st, cd})
	st, _ = a.errCode("POST", "/auth/exchange", `{"code":"`+code+`","codeVerifier":"`+verifier+`"}`, nil)
	assert.Equal(t, 401, st, "틀린 검증값으로 한 번 꺼내면 코드는 지워진다 (Kotlin GETDEL)")

	code = decode[map[string]any](t, a.do("POST", "/auth/handoff", `{"codeChallenge":"`+challenge+`"}`, me...))["code"].(string)
	rec = a.do("POST", "/auth/exchange", `{"code":"`+code+`","codeVerifier":"`+verifier+`"}`)
	require.Equal(t, 200, rec.Code, rec.Body.String())
	assert.NotEmpty(t, cookieHeader(rec))
	got := decode[tokens](t, rec)
	assert.Equal(t, "app@example.com", decode[map[string]any](t, a.do("GET", "/users/me", "", "Authorization", "Bearer "+got.AccessToken))["email"])
	st, cd = a.errCode("POST", "/auth/exchange", `{"code":"`+code+`","codeVerifier":"`+verifier+`"}`, nil)
	assert.Equal(t, [2]any{401, "INVALID_HANDOFF_CODE"}, [2]any{st, cd}, "두 번 쓸 수 없다")
}
