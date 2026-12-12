package app

import (
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/durokukie/kukie-api/internal/testsupport"
)

const (
	installationID      = 7
	otherInstallationID = 8
)

type gitopsEnv struct {
	testApp
	t  *testing.T
	gh *testsupport.FakeGitHub
}

func newGitopsEnv(t *testing.T, extra map[string]string) *gitopsEnv {
	gh := testsupport.NewFakeGitHub(t)
	env := map[string]string{"GITHUB_APP_ID": strconv.FormatInt(gh.AppID, 10), "GITHUB_APP_PRIVATE_KEY": gh.PEM,
		"GITHUB_APP_API_URL": gh.URL, "GITHUB_APP_WEB_URL": gh.URL, "KUKIE_INTERNAL_TOKEN": agentToken}
	for k, v := range extra {
		env[k] = v
	}
	return &gitopsEnv{testApp: newTestApp(t, env), t: t, gh: gh}
}

func (e *gitopsEnv) team(h []string) string {
	return decode[teamBody](e.t, e.do("POST", "/teams", `{"name":"t-`+uuid.NewString()[:8]+`"}`, h...)).ID
}

// startInstall 은 설치를 시작하고 state 를 준다.
func (e *gitopsEnv) startInstall(h []string, teamID string) string {
	e.t.Helper()
	rec := e.do("POST", "/teams/"+teamID+"/github-app/installations", "", h...)
	require.Equal(e.t, 200, rec.Code, rec.Body.String())
	installURL := decode[map[string]string](e.t, rec)["installUrl"]
	_, state, _ := strings.Cut(installURL, "state=")
	return state
}

// setup 은 GitHub 이 Setup URL 로 보낸 것처럼 부르고, 돌려보낸 웹 앱 주소의 query 를 준다.
func (e *gitopsEnv) setup(installation int64, action, state string, extra ...string) map[string]string {
	e.t.Helper()
	q := url.Values{"setup_action": {action}}
	if installation != 0 {
		q.Set("installation_id", strconv.FormatInt(installation, 10))
	}
	if state != "" {
		q.Set("state", state)
	}
	for i := 0; i+1 < len(extra); i += 2 {
		q.Set(extra[i], extra[i+1])
	}
	rec := e.do("GET", "/github-app/setup?"+q.Encode(), "")
	require.Equal(e.t, 302, rec.Code, rec.Body.String())
	location := rec.Header().Get("Location")
	require.True(e.t, strings.HasPrefix(location, "http://localhost:5173/github-app/setup?"), location)
	u, err := url.Parse(location)
	require.NoError(e.t, err)
	out := map[string]string{}
	for k, v := range u.Query() {
		out[k] = v[0]
	}
	return out
}

func (e *gitopsEnv) installations() int {
	var n int
	require.NoError(e.t, e.pool.QueryRow(e.t.Context(), `select count(*) from tbl_github_installation`).Scan(&n))
	return n
}

func failed(code string) map[string]string {
	return map[string]string{"result": "failed", "error": code}
}

// Kotlin GitHubAppIntegrationTest
func TestGitHubAppInstall(t *testing.T) {
	e := newGitopsEnv(t, nil)
	adminID, admin := e.user(t, "관리자", "admin@example.com")
	_, member := e.user(t, "Bob", "bob@example.com")

	t.Run("설치를 시작하면 서명한 1회용 state 를 실은 GitHub 설치 링크를 준다", func(t *testing.T) {
		teamID := e.team(admin)
		rec := e.do("POST", "/teams/"+teamID+"/github-app/installations", "", admin...)
		require.Equal(t, 200, rec.Code)
		link := decode[map[string]string](t, rec)
		assert.True(t, strings.HasPrefix(link["installUrl"], e.gh.URL+"/apps/kukie-gitops/installations/new?state="), link["installUrl"])
		assert.Regexp(t, `^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z$`, link["expiresAt"])
		_, state, _ := strings.Cut(link["installUrl"], "state=")
		var c jwt.MapClaims
		_, err := jwt.ParseWithClaims(state, &c, func(*jwt.Token) (any, error) { return []byte(testSecret), nil })
		require.NoError(t, err)
		assert.Equal(t, teamID, c["sub"])
		assert.Equal(t, adminID.String(), c["uid"])
		assert.Equal(t, "github_install", c["type"])
	})

	t.Run("팀 관리자가 아니면 설치를 시작할 수 없다", func(t *testing.T) {
		teamID := e.team(admin)
		inv := decode[map[string]any](t, e.do("POST", "/teams/"+teamID+"/invitations", `{"email":"bob@example.com"}`, admin...))
		require.Equal(t, 204, e.do("POST", "/teams/invitations/"+inv["id"].(string)+"/accept", "", member...).Code)
		st, cd := e.errCode("POST", "/teams/"+teamID+"/github-app/installations", "", member)
		assert.Equal(t, []any{403, "INSUFFICIENT_TEAM_ROLE"}, []any{st, cd})
		assert.Equal(t, 200, e.do("GET", "/teams/"+teamID+"/github-app", "", member...).Code, "보기는 팀원도 된다")
	})

	t.Run("설치 콜백을 받으면 우리 앱의 설치인지 확인하고 팀과 묶은 뒤 앱으로 보낸다", func(t *testing.T) {
		teamID := e.team(admin)
		e.gh.Install(installationID, time.Time{}, "Acme/Manifests", "acme/apps")
		landing := e.setup(installationID, "install", e.startInstall(admin, teamID))
		assert.Equal(t, map[string]string{"result": "installed", "teamId": teamID}, landing)

		rec := e.do("GET", "/teams/"+teamID+"/github-app", "", admin...)
		require.Equal(t, 200, rec.Code)
		s := decode[map[string]any](t, rec)
		assert.Equal(t, "INSTALLED", s["status"])
		assert.Nil(t, s["requestedAt"])
		in := s["installations"].([]any)[0].(map[string]any)
		assert.Equal(t, float64(installationID), in["installationId"])
		assert.Equal(t, "acme", in["account"])
		assert.Equal(t, []any{"acme/manifests", "acme/apps"}, in["repositories"])
		var by uuid.UUID
		require.NoError(t, e.pool.QueryRow(t.Context(), `select installed_by from tbl_github_installation where installation_id = $1`, installationID).Scan(&by))
		assert.Equal(t, adminID, by)

		// 다른 팀에 묶인 설치는 가져갈 수 없다
		_, intruder := e.user(t, "Mallory", "mallory@example.com")
		other := e.team(intruder)
		assert.Equal(t, failed("INSTALLATION_TAKEN"), e.setup(installationID, "install", e.startInstall(intruder, other)))

		// 팀 관리자가 다시 읽으면 묶인 설치의 레포 목록을 GitHub 에서 새로 읽는다
		e.gh.Install(installationID, time.Time{}, "acme/manifests", "acme/apps", "acme/infra")
		rec = e.do("POST", "/teams/"+teamID+"/github-app/refresh", "", admin...)
		require.Equal(t, 200, rec.Code, rec.Body.String())
		assert.Len(t, decode[map[string]any](t, rec)["installations"].([]any)[0].(map[string]any)["repositories"], 3)

		// state 없이 온 설정 변경은 GitHub 를 부르지 않고 앱으로만 보낸다
		before := e.gh.Count()
		assert.Equal(t, map[string]string{"result": "updated"}, e.setup(installationID, "update", ""))
		assert.Equal(t, before, e.gh.Count())

		// 이미 묶인 설치의 설정 변경은 state 가 있으면 다시 읽는다
		assert.Equal(t, map[string]string{"result": "updated", "teamId": teamID}, e.setup(installationID, "update", e.startInstall(admin, teamID)))
		_, err := e.pool.Exec(t.Context(), `delete from tbl_github_installation`)
		require.NoError(t, err)
	})

	t.Run("위조한 state 는 거부한다", func(t *testing.T) {
		teamID := e.team(admin)
		e.gh.Install(installationID, time.Time{}, "acme/manifests")
		state := e.startInstall(admin, teamID)
		other := e.startInstall(admin, e.team(admin))
		forged := state[:strings.LastIndex(state, ".")] + other[strings.LastIndex(other, "."):]
		assert.Equal(t, failed("INVALID_INSTALL_STATE"), e.setup(installationID, "install", forged))
		assert.Zero(t, e.installations())
	})

	t.Run("만료된 state 는 거부한다", func(t *testing.T) {
		teamID := e.team(admin)
		now := time.Now()
		expired, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
			"jti": "expired-nonce", "sub": teamID, "type": "github_install", "uid": adminID.String(),
			"iat": now.Add(-1801 * time.Second).Unix(), "exp": now.Add(-time.Second).Unix(),
		}).SignedString([]byte(testSecret))
		require.NoError(t, err)
		require.NoError(t, e.rdb.Client.Set(t.Context(), "github-install-state:expired-nonce", teamID, time.Hour).Err())
		assert.Equal(t, failed("INVALID_INSTALL_STATE"), e.setup(installationID, "install", expired))
		assert.Zero(t, e.installations())
	})

	t.Run("한 번 쓴 state 는 다시 쓸 수 없다", func(t *testing.T) {
		teamID := e.team(admin)
		e.gh.Install(installationID, time.Time{}, "acme/manifests")
		e.gh.Install(otherInstallationID, time.Time{}, "acme/apps")
		state := e.startInstall(admin, teamID)
		assert.Equal(t, "installed", e.setup(installationID, "install", state)["result"])
		assert.Equal(t, failed("INVALID_INSTALL_STATE"), e.setup(otherInstallationID, "install", state))
		assert.Equal(t, 1, e.installations())
		_, err := e.pool.Exec(t.Context(), `delete from tbl_github_installation`)
		require.NoError(t, err)
	})

	t.Run("다른 앱의 설치나 없는 설치는 묶지 않는다", func(t *testing.T) {
		teamID := e.team(admin)
		e.gh.Other(otherInstallationID, "other/repo")
		assert.Equal(t, failed("INSTALLATION_NOT_FOUND"), e.setup(404, "install", e.startInstall(admin, teamID)))
		assert.Equal(t, failed("INSTALLATION_NOT_FOUND"), e.setup(otherInstallationID, "install", e.startInstall(admin, teamID)))
		assert.Equal(t, failed("INSTALLATION_NOT_FOUND"), e.setup(0, "install", e.startInstall(admin, teamID)), "installation_id 가 없다")
		assert.Zero(t, e.installations())
	})

	t.Run("조직 관리자 승인을 기다리면 대기 중으로 보여 준다", func(t *testing.T) {
		teamID := e.team(admin)
		assert.Equal(t, map[string]string{"result": "requested", "teamId": teamID}, e.setup(0, "request", e.startInstall(admin, teamID)))
		s := decode[map[string]any](t, e.do("GET", "/teams/"+teamID+"/github-app", "", admin...))
		assert.Equal(t, "PENDING", s["status"])
		assert.NotNil(t, s["requestedAt"])
		assert.Equal(t, []any{}, s["installations"])
	})

	t.Run("설치가 없고 기다리는 요청도 없으면 없음으로 보여 준다", func(t *testing.T) {
		s := decode[map[string]any](t, e.do("GET", "/teams/"+e.team(admin)+"/github-app", "", admin...))
		assert.Equal(t, map[string]any{"status": "NONE", "requestedAt": nil, "installations": []any{}}, s)
	})

	t.Run("state 가 없거나 틀리면 GitHub 를 부르지 않는다", func(t *testing.T) {
		before := e.gh.Count()
		assert.Equal(t, failed("INVALID_INSTALL_STATE"), e.setup(installationID, "install", ""))
		assert.Equal(t, failed("INVALID_INSTALL_STATE"), e.setup(installationID, "install", "not-a-state"))
		assert.Equal(t, failed("INVALID_INSTALL_STATE"), e.setup(installationID, "delete", e.startInstall(admin, e.team(admin))), "모르는 setup_action")
		assert.Equal(t, before, e.gh.Count())
	})

	t.Run("state 를 받기 전부터 있던 설치는 묶지 않는다", func(t *testing.T) {
		e.gh.Install(installationID, time.Now().Add(-72*time.Hour), "victim/manifests")
		assert.Equal(t, failed("INSTALLATION_NOT_VERIFIED"), e.setup(installationID, "install", e.startInstall(admin, e.team(admin))))
		assert.Zero(t, e.installations())
	})

	t.Run("묶이지 않은 설치의 설정 변경은 state 가 있어도 묶지 않는다", func(t *testing.T) {
		e.gh.Install(otherInstallationID+100, time.Time{}, "acme/manifests")
		assert.Equal(t, failed("INSTALLATION_NOT_VERIFIED"), e.setup(otherInstallationID+100, "update", e.startInstall(admin, e.team(admin))))
		assert.Zero(t, e.installations())
	})
}

// Kotlin HandleGitHubSetupServiceTest: 설치 때 사용자 인증(client id·secret)을 켜면 설치한 사람이 그 설치에 접근할 수 있는지 본다.
func TestGitHubAppInstallVerifiesInstaller(t *testing.T) {
	e := newGitopsEnv(t, map[string]string{"GITHUB_APP_CLIENT_ID": "cid", "GITHUB_APP_CLIENT_SECRET": "cs"})
	_, admin := e.user(t, "관리자", "admin@example.com")
	e.gh.Install(installationID, time.Now().Add(-72*time.Hour), "acme/manifests")
	e.gh.UserCode("good", installationID)
	e.gh.UserCode("someone-else")

	// 설치한 사람이 접근할 수 있는 설치면 전부터 있던 설치도 팀에 묶는다
	teamID := e.team(admin)
	assert.Equal(t, map[string]string{"result": "installed", "teamId": teamID},
		e.setup(installationID, "install", e.startInstall(admin, teamID), "code", "good"))
	_, err := e.pool.Exec(t.Context(), `delete from tbl_github_installation`)
	require.NoError(t, err)

	// 접근할 수 없거나 code 가 없으면 묶지 않는다
	assert.Equal(t, failed("INSTALLATION_NOT_VERIFIED"), e.setup(installationID, "install", e.startInstall(admin, teamID), "code", "someone-else"))
	assert.Equal(t, failed("INSTALLATION_NOT_VERIFIED"), e.setup(installationID, "install", e.startInstall(admin, teamID)))
	assert.Zero(t, e.installations())
}
