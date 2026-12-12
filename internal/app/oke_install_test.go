package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/durokukie/kukie-api/internal/cluster"
	"github.com/durokukie/kukie-api/internal/config"
	"github.com/durokukie/kukie-api/internal/testsupport"
)

// okeEnv 는 Kotlin OkeInstallIntegrationTest 를 옮긴 것이다. Kotlin 은 FakeApiServerProbe 로 클러스터에 닿지 않지만,
// 여기서는 TLS 가짜 Kubernetes API(사설 주소라 CLUSTER_ALLOW_LOCAL)에 진짜로 닿아 본다.
type okeEnv struct {
	testApp
	t       *testing.T
	kube    *testsupport.FakeKubernetes
	adminID uuid.UUID
	admin   []string
	teamID  string
}

const okeToken = "oke-sa-token"

func newOKEEnv(t *testing.T) *okeEnv {
	a := newTestApp(t, map[string]string{"CLUSTER_ALLOW_LOCAL": "true"})
	kube := testsupport.StartFakeKubernetes(okeToken)
	t.Cleanup(kube.Close)
	adminID, admin := a.user(t, "관리자", "admin@example.com")
	teamID := decode[teamBody](t, a.do("POST", "/teams", `{"name":"Kukie"}`, admin...)).ID
	return &okeEnv{testApp: a, t: t, kube: kube, adminID: adminID, admin: admin, teamID: teamID}
}

func (e *okeEnv) issue(h []string, body string) (int, map[string]any) {
	e.t.Helper()
	var m map[string]any
	require.NoError(e.t, json.Unmarshal([]byte(body), &m))
	m["teamId"] = e.teamID
	raw, _ := json.Marshal(m)
	rec := e.do("POST", "/clusters/oke/install-code", string(raw), h...)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func (e *okeEnv) code(body string) string {
	e.t.Helper()
	status, out := e.issue(e.admin, body)
	require.Equal(e.t, 200, status, out)
	return out["code"].(string)
}

// kubeconfig 는 가짜 Kubernetes API 에 ServiceAccount 토큰으로 붙는 kubeconfig 다 (스크립트가 만드는 모양).
func (e *okeEnv) kubeconfig(server string) string {
	return fmt.Sprintf("apiVersion: v1\nkind: Config\nclusters: [{name: target, cluster: {server: '%s', certificate-authority-data: '%s'}}]\n"+
		"users: [{name: kukie-agent, user: {token: '%s'}}]\ncontexts: [{name: kukie, context: {cluster: target, user: kukie-agent, namespace: 'ignored-by-ticket'}}]\n"+
		"current-context: kukie\n", server, e.kube.CAData, okeToken)
}

func (e *okeEnv) complete(code string, body map[string]any) (int, string) {
	e.t.Helper()
	raw, _ := json.Marshal(body)
	rec := e.do("POST", "/oke/install/"+code+"/complete", string(raw))
	if rec.Code < 500 {
		assert.Equal(e.t, "text/plain;charset=UTF-8", rec.Header().Get("Content-Type"))
	}
	return rec.Code, rec.Body.String()
}

func (e *okeEnv) completeAt(code, server string, okeName any) (int, string) {
	return e.complete(code, map[string]any{"kubeconfig": e.kubeconfig(server), "clusterName": okeName})
}

func (e *okeEnv) keys(pattern string) []string {
	keys, err := e.rdb.Keys(e.t.Context(), pattern).Result()
	require.NoError(e.t, err)
	return keys
}

func (e *okeEnv) clusterNames() []string {
	rows, err := e.pool.Query(e.t.Context(), `select name from tbl_cluster order by name collate "C"`)
	require.NoError(e.t, err)
	defer rows.Close()
	var names []string
	for rows.Next() {
		var n string
		require.NoError(e.t, rows.Scan(&n))
		names = append(names, n)
	}
	return names
}

func (e *okeEnv) demote(userID uuid.UUID) {
	_, err := e.pool.Exec(e.t.Context(), `update tbl_team_membership set role = 'MEMBER' where team_id = $1 and user_id = $2`, e.teamID, userID)
	require.NoError(e.t, err)
}

func bashRun(t *testing.T, flag, script string) (int, string) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "s.sh")
	require.NoError(t, os.WriteFile(file, []byte(script), 0o600))
	args := []string{file}
	if flag != "" {
		args = []string{flag, file}
	}
	out, err := exec.CommandContext(t.Context(), "bash", args...).CombinedOutput()
	if exitErr := (*exec.ExitError)(nil); errors.As(err, &exitErr) {
		return exitErr.ExitCode(), string(out)
	}
	require.NoError(t, err)
	return 0, string(out)
}

func TestOKEInstallCode(t *testing.T) {
	e := newOKEEnv(t)
	before := time.Now()

	// 연결 명령을 만들면 코드와 Cloud Shell 한 줄 명령과 만료 시각을 준다
	status, out := e.issue(e.admin, `{"accessLevel":"full"}`)
	require.Equal(t, 200, status, out)
	code := out["code"].(string)
	assert.Regexp(t, `^[A-Za-z0-9_-]{43}$`, code)
	assert.Equal(t, "bash <(curl -sS 'http://localhost:5173/api/oke/install/"+code+"/script')", out["command"])
	assert.Equal(t, "https://cloud.oracle.com/?cloudshell=true", out["cloudShellUrl"])
	expires, err := time.Parse(time.RFC3339Nano, out["expiresAt"].(string))
	require.NoError(t, err)
	assert.InDelta(t, 3600, expires.Sub(before).Seconds(), 10)
	// 저장소에는 코드 원문이 없고 해시만 1시간 동안 있다 (Kotlin 과 같은 키)
	assert.Empty(t, e.keys("oke-install-code:"+code))
	ttl, err := e.rdb.TTL(t.Context(), "oke-install-code:"+cluster.HashInstallCode(code)).Result()
	require.NoError(t, err)
	assert.Greater(t, ttl, 3500*time.Second)
	assert.LessOrEqual(t, ttl, time.Hour)
	fields, err := e.rdb.HGetAll(t.Context(), "oke-install-code:"+cluster.HashInstallCode(code)).Result()
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"teamId": e.teamID, "issuedBy": e.adminID.String(), "accessLevel": "full", "namespaces": "", "defaultNamespace": "default"}, fields)
	require.NoError(t, e.rdb.Del(t.Context(), "oke-install-code:"+cluster.HashInstallCode(code), "oke-install-code:issuer:"+e.teamID+":"+e.adminID.String()).Err())

	// 시스템·컨트롤러 namespace 나 맞지 않는 값으로는 명령을 만들지 않는다
	many := make([]string, 21)
	for i := range many {
		many[i] = fmt.Sprintf(`"ns-%d"`, i+1)
	}
	for _, body := range []string{
		`{"accessLevel":"limited"}`,
		`{"accessLevel":"limited","namespaces":[]}`,
		`{"accessLevel":"limited","namespaces":["kube-system"]}`,
		`{"accessLevel":"limited","namespaces":["web","kukie-system"]}`,
		`{"accessLevel":"limited","namespaces":["argocd"]}`,
		`{"accessLevel":"limited","namespaces":["gke-managed-system"]}`,
		`{"accessLevel":"limited","namespaces":["Web"]}`,
		`{"accessLevel":"limited","namespaces":["web","web"]}`,
		`{"accessLevel":"limited","namespaces":["web"],"defaultNamespace":"api"}`,
		`{"accessLevel":"limited","namespaces":[` + strings.Join(many, ",") + `]}`,
		`{"accessLevel":"full","namespaces":["web"]}`,
		`{"accessLevel":"full","defaultNamespace":"kube-system"}`,
		`{"accessLevel":"admin"}`,
		`{"accessLevel":"full","name":"` + strings.Repeat("x", 101) + `"}`,
	} {
		status, out := e.issue(e.admin, body)
		assert.Equal(t, 400, status, body)
		assert.Contains(t, []string{"OKE_INSTALL_OPTIONS_INVALID", "BAD_REQUEST"}, out["code"], body)
	}
	assert.Empty(t, e.keys("oke-install-code:*"))
	status, out = e.issue(e.admin, `{"accessLevel":"limited","namespaces":["web","kukie-system"]}`)
	assert.Equal(t, []any{400, "OKE_INSTALL_OPTIONS_INVALID", "kukie-system 에는 권한을 묶을 수 없습니다. 클러스터 시스템·컨트롤러가 쓰는 namespace 입니다."},
		[]any{status, out["code"], out["message"]})
	status, out = e.issue(e.admin, `{"accessLevel":"full","name":"`+strings.Repeat("x", 101)+`"}`)
	assert.Equal(t, []any{400, "BAD_REQUEST", "클러스터 이름은 100자 이하여야 합니다."}, []any{status, out["code"], out["message"]})

	// 팀 관리자가 아니면 연결 명령을 만들 수 없다
	bobID, bob := e.user(t, "Bob", "bob@example.com")
	_, err = e.pool.Exec(t.Context(), `insert into tbl_team_membership (id, team_id, user_id, role, created_at, updated_at) values ($1, $2, $3, 'MEMBER', now(), now())`,
		uuid.Must(uuid.NewV7()), e.teamID, bobID)
	require.NoError(t, err)
	status, out = e.issue(bob, `{"accessLevel":"full"}`)
	assert.Equal(t, []any{403, "NOT_TEAM_ADMIN"}, []any{status, out["code"]})
}

func TestOKEInstallScript(t *testing.T) {
	e := newOKEEnv(t)

	// 로그인 없이 코드로 받은 스크립트에는 이 코드의 주소와 고른 권한이 들어 있고 bash 로 읽힌다
	code := e.code(`{"accessLevel":"limited","namespaces":["web","api"],"defaultNamespace":"api"}`)
	rec := e.do("GET", "/oke/install/"+code+"/script", "")
	require.Equal(t, 200, rec.Code, rec.Body.String())
	assert.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
	assert.Equal(t, "text/plain;charset=UTF-8", rec.Header().Get("Content-Type"))
	script := rec.Body.String()
	assert.True(t, strings.HasPrefix(script, "#!/usr/bin/env bash\n"))
	assert.Contains(t, script, "KUKIE_INSTALL_URL='http://localhost:5173/api/oke/install/"+code+"'\n")
	assert.Contains(t, script, "ACCESS_LEVEL='limited'\n")
	assert.Contains(t, script, "NAMESPACES='web api'\n")
	assert.Contains(t, script, "DEFAULT_NS='api'\n")
	assert.NotContains(t, script, "{{")
	exit, _ := bashRun(t, "-n", script)
	assert.Equal(t, 0, exit)
	// 받아도 코드는 남는다
	assert.Equal(t, 200, e.do("GET", "/oke/install/"+code+"/script", "").Code)

	// 같은 관리자가 다시 만들면 앞 코드는 못 쓴다
	second := e.code(`{"accessLevel":"full"}`)
	assert.Equal(t, 404, e.do("GET", "/oke/install/"+code+"/script", "").Code)
	assert.Equal(t, 200, e.do("GET", "/oke/install/"+second+"/script", "").Code)

	// 없거나 만료된 코드로는 까닭을 찍고 실패하는 스크립트를 준다
	require.NoError(t, e.rdb.Del(t.Context(), "oke-install-code:"+cluster.HashInstallCode(second)).Err())
	for _, wrong := range []string{second, cluster.NewInstallCode(), "short"} {
		rec := e.do("GET", "/oke/install/"+wrong+"/script", "")
		require.Equal(t, 404, rec.Code)
		exit, output := bashRun(t, "", rec.Body.String())
		assert.Equal(t, 1, exit)
		assert.Equal(t, "Kukie: 연결 코드가 없거나 만료되었습니다. Kukie 화면에서 명령을 다시 만들어 주세요. (OKE_INSTALL_CODE_NOT_FOUND)\n", output)
	}
}

func TestOKEInstallComplete(t *testing.T) {
	e := newOKEEnv(t)

	// 등록을 마치면 kubeconfig 등록과 같은 클러스터가 생기고 코드는 지워진다
	code := e.code(`{"accessLevel":"limited","namespaces":["web"]}`)
	calls := e.kube.Calls()
	status, text := e.completeAt(code, e.kube.URL, "prod-oke")
	require.Equal(t, 200, status, text)
	assert.Equal(t, "Kukie: OKE 클러스터를 'prod-oke' 이름으로 등록했습니다(기본 namespace web). Kukie 화면으로 돌아가세요.\n", text)
	assert.Greater(t, e.kube.Calls(), calls, "등록 전에 그 주소와 기본 namespace 로 닿아 봤다")
	list := decode[[]map[string]any](t, e.do("GET", "/clusters?teamId="+e.teamID, "", e.admin...))
	require.Len(t, list, 1)
	c := list[0]
	assert.Equal(t, []any{"prod-oke", "GENERIC", e.kube.URL, "web", e.adminID.String()}, []any{c["name"], c["provider"], c["apiServer"], c["namespace"], c["registeredBy"]})
	ca := e.kube.CAData
	assert.Equal(t, cluster.Fingerprint(e.kube.URL, &ca), c["fingerprint"])
	var credential string
	require.NoError(t, e.pool.QueryRow(t.Context(), `select credential from tbl_cluster`).Scan(&credential))
	assert.NotContains(t, credential, okeToken)
	cipher, err := cluster.NewCipher(testCredentialKey)
	require.NoError(t, err)
	stored, err := cipher.Decrypt(credential)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"token": okeToken}, stored)
	// 코드는 지워졌다
	status, _ = e.completeAt(code, e.kube.URL, "prod-oke")
	assert.Equal(t, 404, status)
	assert.Equal(t, 404, e.do("GET", "/oke/install/"+code+"/script", "").Code)
	assert.Empty(t, e.keys("oke-install-code:*"))
}

func TestOKEInstallNames(t *testing.T) {
	e := newOKEEnv(t)
	e.cluster(t, uuid.MustParse(e.teamID), e.adminID, "prod-oke", "GENERIC", "default")

	// 화면에서 정한 이름이 있으면 그 이름으로, 없으면 OKE 이름이 겹칠 때 뒤에 번호를 붙인다
	named := e.code(`{"accessLevel":"full","name":"운영 OKE"}`)
	status, text := e.completeAt(named, e.kube.URL, "prod-oke")
	require.Equal(t, 200, status, text)
	// 같은 주소·namespace 는 다시 등록할 수 없으니 namespace 를 바꿔 다른 대상으로 만든다
	unnamed := e.code(`{"accessLevel":"limited","namespaces":["web"]}`)
	status, text = e.completeAt(unnamed, e.kube.URL, "prod-oke")
	require.Equal(t, 200, status, text)
	assert.Equal(t, []string{"prod-oke", "prod-oke-2", "운영 OKE"}, e.clusterNames())
	var ns string
	require.NoError(t, e.pool.QueryRow(t.Context(), `select default_namespace from tbl_cluster where name = '운영 OKE'`).Scan(&ns))
	assert.Equal(t, "default", ns)

	// 화면에서 정한 이름이 이미 있으면 등록하지 않고 코드를 남긴다
	taken := e.code(`{"accessLevel":"limited","namespaces":["api"],"name":"운영 OKE"}`)
	status, text = e.completeAt(taken, e.kube.URL, "x")
	assert.Equal(t, 409, status)
	assert.True(t, strings.HasPrefix(text, "Kukie: 같은 이름의 클러스터가 이미 있습니다. (CLUSTER_NAME_TAKEN)"), text)
	assert.Equal(t, 200, e.do("GET", "/oke/install/"+taken+"/script", "").Code)
}

func TestOKEInstallRejections(t *testing.T) {
	e := newOKEEnv(t)

	// Kukie 가 클러스터 주소에 닿지 못하면 등록하지 않고 허용 IP 를 안내하며 코드는 남긴다
	code := e.code(`{"accessLevel":"full"}`)
	status, text := e.completeAt(code, "https://127.0.0.1:1", "oke")
	assert.Equal(t, 502, status)
	assert.True(t, strings.HasPrefix(text, "Kukie: Kukie 서버가 클러스터 API 주소에 닿지 못했습니다."), text)
	assert.Contains(t, text, "Kukie 서버에서 나가는 IP 를 허용해 주세요")
	assert.True(t, strings.HasSuffix(text, "(CLUSTER_API_UNREACHABLE)\n"), text)
	assert.Empty(t, e.clusterNames())
	// 허용 목록을 고친 뒤 같은 명령을 다시 돌리면 된다
	status, text = e.completeAt(code, e.kube.URL, "oke")
	require.Equal(t, 200, status, text)

	// 받을 수 없는 kubeconfig 는 한 줄 글로 거절한다
	code = e.code(`{"accessLevel":"full"}`)
	execConfig := "apiVersion: v1\nkind: Config\nclusters: [{name: c, cluster: {server: 'https://k8s.example.com'}}]\n" +
		"users: [{name: u, user: {exec: {apiVersion: client.authentication.k8s.io/v1beta1, command: oci}}}]\n" +
		"contexts: [{name: x, context: {cluster: c, user: u}}]\ncurrent-context: x\n"
	status, text = e.complete(code, map[string]any{"kubeconfig": execConfig, "clusterName": "x"})
	assert.Equal(t, 400, status)
	assert.True(t, strings.HasPrefix(text, "Kukie: 외부 인증 프로그램(exec)"), text)
	status, text = e.complete(code, map[string]any{"clusterName": "x"})
	assert.Equal(t, []any{400, "Kukie: kubeconfig 가 필요합니다. (BAD_REQUEST)\n"}, []any{status, text})
	rec := e.do("POST", "/oke/install/"+code+"/complete", "")
	assert.Equal(t, []any{400, "Kukie: 잘못된 요청입니다. (BAD_REQUEST)\n"}, []any{rec.Code, rec.Body.String()})
	// 사설 주소는 CLUSTER_ALLOW_LOCAL 이 아닌 서버에서 거절한다 (같은 DB·Redis 에 두 번째 서버를 붙인다)
	strict := e.strictApp(t)
	rec = strict.do("POST", "/oke/install/"+code+"/complete", mustJSON(map[string]any{"kubeconfig": e.kubeconfig("https://10.0.0.5:6443")}))
	assert.Equal(t, 400, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), "(KUBECONFIG_REJECTED)")
	assert.Equal(t, []string{"oke"}, e.clusterNames())

	// 코드를 만든 사람이 더는 관리자가 아니면 등록하지 않는다
	e.demote(e.adminID)
	calls := e.kube.Calls()
	status, text = e.completeAt(code, e.kube.URL, "x")
	assert.Equal(t, 403, status, text)
	assert.True(t, strings.HasSuffix(text, "(NOT_TEAM_ADMIN)\n"), text)
	assert.Equal(t, calls, e.kube.Calls(), "클러스터에 닿아 보지 않았다")
	assert.Equal(t, []string{"oke"}, e.clusterNames())
}

func TestOKEInstallTooManyAttempts(t *testing.T) {
	e := newOKEEnv(t)
	code := e.code(`{"accessLevel":"full"}`)
	for range cluster.InstallCodeMaxAttempts {
		status, _ := e.completeAt(code, "https://127.0.0.1:1", "oke")
		require.Equal(t, 502, status)
	}
	status, text := e.completeAt(code, e.kube.URL, "oke")
	assert.Equal(t, 429, status)
	assert.Contains(t, text, "(OKE_INSTALL_TOO_MANY_ATTEMPTS)")
}

// strictApp 은 같은 DB·Redis 에 붙은, 사설 주소를 막는 서버다.
func (e *okeEnv) strictApp(t *testing.T) client {
	all := map[string]string{"JWT_SECRET": testSecret, "GITHUB_CLIENT_ID": "cid", "GITHUB_CLIENT_SECRET": "cs",
		"KUKIE_CREDENTIAL_KEY": testCredentialKey, "MAIL_SENDER": "log"}
	cfg, err := config.LoadFrom(func(k string) string { return all[k] })
	require.NoError(t, err)
	a, err := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), e.pool, e.rdb)
	require.NoError(t, err)
	return client{t, a.Echo}
}

func mustJSON(v any) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}
