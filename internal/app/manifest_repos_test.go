package app

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const repository = "acme/manifests"

// teamCluster 는 관리자의 새 팀과 클러스터다.
func (e *gitopsEnv) teamCluster(adminID uuid.UUID, admin []string) (string, string) {
	teamID := e.team(admin)
	return teamID, e.cluster(e.t, uuid.MustParse(teamID), adminID, "dev-"+uuid.NewString()[:6], "GENERIC", "default")
}

// installed 는 그 팀에 설치를 묶는다 (설치 흐름 대신 DB 에 바로. Kotlin GitOpsFixture.installation).
func (e *gitopsEnv) installed(teamID string, by uuid.UUID, repos ...string) {
	e.t.Helper()
	e.gh.Install(installationID, time.Time{}, repos...)
	_, err := e.pool.Exec(e.t.Context(), `insert into tbl_github_installation
		(id, team_id, installation_id, account_login, account_type, repository_selection, repositories, suspended, installed_by, created_at, updated_at)
		values ($1, $2, $3, 'acme', 'Organization', 'selected', '[]', false, $4, now(), now())`,
		uuid.Must(uuid.NewV7()), teamID, installationID, by)
	require.NoError(e.t, err)
}

// manifestRepo 는 클러스터에 레포 연결을 바로 넣는다 (Kotlin GitOpsFixture.manifestRepo).
func (e *gitopsEnv) manifestRepo(teamID, clusterID string, by uuid.UUID) string {
	e.t.Helper()
	id := uuid.Must(uuid.NewV7())
	_, err := e.pool.Exec(e.t.Context(), `insert into tbl_manifest_repo
		(id, team_id, cluster_id, installation_id, repository_id, full_name, connected_by, created_at, updated_at)
		values ($1, $2, $3, $4, $5, $6, $7, now(), now())`,
		id, teamID, clusterID, installationID, e.gh.RepoID(installationID, repository), repository, by)
	require.NoError(e.t, err)
	return id.String()
}

func (e *gitopsEnv) count(table string) int {
	var n int
	require.NoError(e.t, e.pool.QueryRow(e.t.Context(), "select count(*) from "+table).Scan(&n))
	return n
}

func (e *gitopsEnv) reset() {
	for _, table := range []string{"tbl_manifest_repo", "tbl_github_installation"} {
		_, err := e.pool.Exec(e.t.Context(), "delete from "+table)
		require.NoError(e.t, err)
	}
	e.gh.Revoked = nil
	e.gh.TokenRequests = nil
}

// Kotlin ManifestRepoIntegrationTest·InternalManifestRepoIntegrationTest
func TestManifestRepos(t *testing.T) {
	e := newGitopsEnv(t, nil)
	adminID, admin := e.user(t, "관리자", "admin@example.com")
	_, member := e.user(t, "Bob", "bob@example.com")
	agent := []string{"X-Kukie-Internal-Token", agentToken}
	connect := func(cluster string, h []string, url string) (int, map[string]any) {
		rec := e.do("POST", "/clusters/"+cluster+"/manifest-repos", `{"url":"`+url+`"}`, h...)
		return rec.Code, decode[map[string]any](t, rec)
	}
	token := func(cluster, repo string, h []string) (int, map[string]any) {
		rec := e.do("POST", "/internal/clusters/"+cluster+"/manifest-repos/token", `{"repository":"`+repo+`"}`, h...)
		return rec.Code, decode[map[string]any](t, rec)
	}

	t.Run("팀 설치가 볼 수 있는 레포를 정규화한 이름으로 클러스터에 연결한다", func(t *testing.T) {
		e.reset()
		teamID, cl := e.teamCluster(adminID, admin)
		e.installed(teamID, adminID, "Acme/Manifests")
		st, r := connect(cl, admin, "git@github.com:Acme/Manifests.git")
		require.Equal(t, 201, st, r)
		assert.Equal(t, cl, r["clusterId"])
		assert.Equal(t, repository, r["repository"])
		assert.Equal(t, float64(e.gh.RepoID(installationID, repository)), r["repositoryId"])
		assert.Equal(t, float64(installationID), r["installationId"])
		assert.Equal(t, adminID.String(), r["connectedBy"])
		assert.Len(t, r, 7)

		// 모양만 다른 같은 레포를 다시 연결하면 기존 연결을 준다
		st, again := connect(cl, admin, "https://github.com/acme/manifests.git")
		assert.Equal(t, 200, st)
		assert.Equal(t, r["id"], again["id"])
		assert.Equal(t, 1, e.count("tbl_manifest_repo"))
	})

	t.Run("GitHub 레포 링크가 아니거나 앱이 없는 레포는 연결하지 않는다", func(t *testing.T) {
		e.reset()
		teamID, cl := e.teamCluster(adminID, admin)
		e.installed(teamID, adminID, repository)
		st, r := connect(cl, admin, "https://gitlab.com/acme/manifests")
		assert.Equal(t, []any{400, "INVALID_REPO_URL"}, []any{st, r["code"]})
		st, r = connect(cl, admin, "acme/elsewhere")
		assert.Equal(t, []any{409, "GITHUB_APP_NOT_INSTALLED"}, []any{st, r["code"]})
		st, _ = connect(cl, admin, " ")
		assert.Equal(t, 400, st)
		assert.Zero(t, e.count("tbl_manifest_repo"))
	})

	t.Run("다른 팀에 묶인 설치의 레포는 연결하지 않는다", func(t *testing.T) {
		e.reset()
		owner, _ := e.teamCluster(adminID, admin)
		e.installed(owner, adminID, repository)
		otherID, other := e.user(t, "Other", "other-"+uuid.NewString()[:6]+"@example.com")
		_, cl := e.teamCluster(otherID, other)
		st, r := connect(cl, other, repository)
		assert.Equal(t, []any{409, "GITHUB_APP_NOT_INSTALLED"}, []any{st, r["code"]})
		assert.Empty(t, e.gh.TokenRequests, "토큰을 받지 않는다")
	})

	t.Run("팀원은 연결할 수 없고 목록은 본다", func(t *testing.T) {
		e.reset()
		teamID, cl := e.teamCluster(adminID, admin)
		inv := decode[map[string]any](t, e.do("POST", "/teams/"+teamID+"/invitations", `{"email":"bob@example.com"}`, admin...))
		require.Equal(t, 204, e.do("POST", "/teams/invitations/"+inv["id"].(string)+"/accept", "", member...).Code)
		e.installed(teamID, adminID, repository)
		st, r := connect(cl, member, repository)
		assert.Equal(t, []any{403, "NOT_TEAM_ADMIN"}, []any{st, r["code"]})
		e.manifestRepo(teamID, cl, adminID)
		list := decode[[]map[string]any](t, e.do("GET", "/clusters/"+cl+"/manifest-repos", "", member...))
		require.Len(t, list, 1)
		assert.Equal(t, repository, list[0]["repository"])
		_, outsider := e.user(t, "Out", "out-"+uuid.NewString()[:6]+"@example.com")
		st2, cd := e.errCode("GET", "/clusters/"+cl+"/manifest-repos", "", outsider)
		assert.Equal(t, []any{404, "NOT_FOUND"}, []any{st2, cd}, "남의 팀 클러스터는 없는 것과 같다")
	})

	t.Run("연결을 끊으면 지우고 서버가 들고 있던 토큰을 거둔다", func(t *testing.T) {
		e.reset()
		teamID, cl := e.teamCluster(adminID, admin)
		e.installed(teamID, adminID, repository)
		repo := e.manifestRepo(teamID, cl, adminID)
		st, tok := token(cl, repository, agent)
		require.Equal(t, 200, st, tok)
		require.Equal(t, 204, e.do("DELETE", "/clusters/"+cl+"/manifest-repos/"+repo, "", admin...).Code)
		assert.Zero(t, e.count("tbl_manifest_repo"))
		assert.Equal(t, []string{tok["token"].(string)}, e.gh.Revoked)
		// 연결을 끊은 레포의 토큰은 주지 않는다
		st, r := token(cl, repository, agent)
		assert.Equal(t, []any{404, "MANIFEST_REPO_NOT_CONNECTED", nil}, []any{st, r["code"], r["token"]})
		assert.Len(t, e.gh.TokenRequests, 1)
	})

	t.Run("다른 클러스터가 같은 레포를 쓰면 연결을 끊어도 토큰은 거두지 않는다", func(t *testing.T) {
		e.reset()
		teamID, cl := e.teamCluster(adminID, admin)
		e.installed(teamID, adminID, repository)
		other := e.cluster(t, uuid.MustParse(teamID), adminID, "검증", "GENERIC", "verify")
		repo := e.manifestRepo(teamID, cl, adminID)
		otherRepo := e.manifestRepo(teamID, other, adminID)
		_, _ = token(cl, repository, agent)
		require.Equal(t, 204, e.do("DELETE", "/clusters/"+cl+"/manifest-repos/"+repo, "", admin...).Code)
		assert.Equal(t, 1, e.count("tbl_manifest_repo"))
		assert.Empty(t, e.gh.Revoked)

		// 다른 클러스터의 연결은 끊을 수 없다
		st, cd := e.errCode("DELETE", "/clusters/"+cl+"/manifest-repos/"+otherRepo, "", admin)
		assert.Equal(t, []any{404, "MANIFEST_REPO_NOT_CONNECTED"}, []any{st, cd})
		// 다른 클러스터에 연결된 레포의 토큰은 주지 않는다
		st, r := token(cl, repository, agent)
		assert.Equal(t, []any{404, "MANIFEST_REPO_NOT_CONNECTED"}, []any{st, r["code"]})
	})

	t.Run("에이전트: 연결된 레포 목록과 그 레포 하나로 좁힌 설치 토큰", func(t *testing.T) {
		e.reset()
		teamID, cl := e.teamCluster(adminID, admin)
		e.installed(teamID, adminID, repository, "acme/apps")
		e.manifestRepo(teamID, cl, adminID)
		list := decode[[]map[string]any](t, e.do("GET", "/internal/clusters/"+cl+"/manifest-repos", "", agent...))
		require.Len(t, list, 1)
		assert.Equal(t, []any{repository, float64(installationID)}, []any{list[0]["repository"], list[0]["installationId"]})

		st, tok := token(cl, "https://github.com/Acme/Manifests.git", agent)
		require.Equal(t, 200, st, tok)
		assert.Equal(t, repository, tok["repository"])
		assert.Equal(t, float64(e.gh.RepoID(installationID, repository)), tok["repositoryId"])
		assert.True(t, strings.HasPrefix(tok["token"].(string), "ghs_"))
		assert.Regexp(t, `^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z$`, tok["expiresAt"])
		assert.Equal(t, []string{`{"repositories":null,"repository_ids":[` + jsonInt(e.gh.RepoID(installationID, repository)) + `]}`}, e.gh.TokenRequests)

		// 연결하지 않은 레포, 레포 링크가 아닌 값, 없는 클러스터
		st, r := token(cl, "acme/apps", agent)
		assert.Equal(t, []any{404, "MANIFEST_REPO_NOT_CONNECTED", nil}, []any{st, r["code"], r["token"]})
		st, r = token(cl, "https://gitlab.com/a/b", agent)
		assert.Equal(t, []any{400, "INVALID_REPO_URL"}, []any{st, r["code"]})
		st, r = token(uuid.NewString(), repository, agent)
		assert.Equal(t, []any{404, "NOT_FOUND"}, []any{st, r["code"]})
		// 내부 토큰이 없으면 주지 않는다
		st, r = token(cl, repository, nil)
		assert.Equal(t, []any{401, "INVALID_INTERNAL_TOKEN"}, []any{st, r["code"]})
		assert.Len(t, e.gh.TokenRequests, 1)
	})

	t.Run("클러스터나 팀을 지우면 레포 연결·설치도 함께 지운다", func(t *testing.T) {
		e.reset()
		teamID, cl := e.teamCluster(adminID, admin)
		e.manifestRepo(teamID, cl, adminID)
		require.Equal(t, 204, e.do("DELETE", "/clusters/"+cl, "", admin...).Code)
		assert.Zero(t, e.count("tbl_manifest_repo"))

		teamID, cl = e.teamCluster(adminID, admin)
		e.installed(teamID, adminID, repository)
		e.manifestRepo(teamID, cl, adminID)
		require.Equal(t, 204, e.do("DELETE", "/teams/"+teamID, "", admin...).Code)
		assert.Zero(t, e.count("tbl_manifest_repo"))
		assert.Zero(t, e.count("tbl_github_installation"))
	})
}

func jsonInt(n int64) string { return strconv.FormatInt(n, 10) }
