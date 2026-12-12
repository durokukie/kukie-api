package cluster

import (
	"context"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/durokukie/kukie-api/internal/apperr"
)

// Kotlin OkeInstallOptionsTest
func TestOKEInstallOptionsProblem(t *testing.T) {
	ok := func(level string, ns []string, def string) string {
		return OKEInstallOptions{AccessLevel: level, Namespaces: ns, DefaultNamespace: def}.Problem()
	}
	assert.Empty(t, ok(AccessFull, nil, "default"))
	assert.Empty(t, ok(AccessLimited, []string{"web", "api"}, "api"))
	assert.Empty(t, ok(AccessLimited, []string{"default"}, "default"))

	for _, ns := range []string{"kube-system", "kube-public", "kukie-system", "argocd", "cert-manager", "gke-managed-x", "openshift-x"} {
		assert.NotEmpty(t, ok(AccessLimited, []string{"web", ns}, "web"), ns)
	}
	assert.Contains(t, ok(AccessLimited, []string{"argocd"}, "argocd"), "argocd")

	many := make([]string, 21)
	for i := range many {
		many[i] = fmt.Sprintf("ns-%d", i+1)
	}
	for _, p := range []string{
		ok(AccessLimited, nil, "default"),
		ok(AccessLimited, []string{"web"}, "api"),
		ok(AccessLimited, []string{"web", "web"}, "web"),
		ok(AccessLimited, []string{"Web"}, "Web"),
		ok(AccessLimited, many, "ns-1"),
		ok(AccessFull, []string{"web"}, "web"),
		ok(AccessFull, nil, "kube-system"),
	} {
		assert.NotEmpty(t, p)
	}
	// Kotlin 과 같은 문구
	assert.Equal(t, "기본 namespace 이름이 올바르지 않습니다: kube-system", ok(AccessFull, nil, "kube-system"))
	assert.Equal(t, "namespace 는 20개까지 고를 수 있습니다.", ok(AccessLimited, many, "ns-1"))
	assert.Equal(t, "kukie-system 에는 권한을 묶을 수 없습니다. 클러스터 시스템·컨트롤러가 쓰는 namespace 입니다.",
		ok(AccessLimited, []string{"web", "kukie-system"}, "web"))
}

// Kotlin OkeInstallScriptTest
func TestRenderOKEInstallScript(t *testing.T) {
	url := OKEInstallURL("https://dev.durokukie.com/", "abc_-DEF")
	assert.Equal(t, "https://dev.durokukie.com/api/oke/install/abc_-DEF", url)

	rendered, err := RenderOKEInstallScript(url, OKEInstallOptions{AccessLevel: AccessLimited, Namespaces: []string{"web", "api"}, DefaultNamespace: "web"})
	require.NoError(t, err)
	assert.Contains(t, rendered, "KUKIE_INSTALL_URL='https://dev.durokukie.com/api/oke/install/abc_-DEF'\n")
	assert.Contains(t, rendered, "ACCESS_LEVEL='limited'\n")
	assert.Contains(t, rendered, "NAMESPACES='web api'\n")
	assert.Contains(t, rendered, "DEFAULT_NS='web'\n")
	assert.NotContains(t, rendered, "{{")
	code, _ := runBash(t, "-n", rendered)
	assert.Equal(t, 0, code)

	full, err := RenderOKEInstallScript("http://localhost:5173/api/oke/install/x", OKEInstallOptions{AccessLevel: AccessFull, DefaultNamespace: "default"})
	require.NoError(t, err)
	assert.Contains(t, full, "ACCESS_LEVEL='full'\n")
	assert.Contains(t, full, "NAMESPACES=''\n")
	assert.Contains(t, full, "DEFAULT_NS='default'\n")

	for _, bad := range []string{"https://a.com/'; rm -rf ~; '", "https://a.com/$(id)", "ftp://a.com", "https://a.com/x y"} {
		_, err := RenderOKEInstallScript(bad, OKEInstallOptions{AccessLevel: AccessFull, DefaultNamespace: "default"})
		assert.Error(t, err, bad)
	}

	exit, out := runBash(t, "", FailureScript("Kukie: it's $HOME `id` (X)"))
	assert.Equal(t, 1, exit)
	assert.Equal(t, "Kukie: it's $HOME `id` (X)\n", out)
}

func TestInstallCode(t *testing.T) {
	code := NewInstallCode()
	assert.Regexp(t, `^[A-Za-z0-9_-]{43}$`, code)
	assert.NotEqual(t, code, NewInstallCode())
	// Kotlin InstallCodes.hash: SHA-256 16진수
	assert.Equal(t, "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824", HashInstallCode("hello"))
}

// runBash 는 스크립트를 파일로 써서 bash 로 돌린다. flag 가 -n 이면 문법만 본다.
func runBash(t *testing.T, flag, script string) (int, string) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "script.sh")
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

// Kotlin ClusterApiServerProbe 의 경우들을 진짜 TLS 가짜 서버로 본다 (Kotlin 에는 FakeApiServerProbe 만 있다).
func TestHTTPProbe(t *testing.T) {
	status := http.StatusOK
	var gotPath, gotAuth string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotAuth = r.URL.String(), r.Header.Get("Authorization")
		w.WriteHeader(status)
	}))
	defer srv.Close()
	ca := base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
	probe := NewHTTPProbe(NewAddressChecker(true), []string{"203.0.113.10/32"})
	k := Kubeconfig{APIServer: srv.URL, CAData: &ca, Credential: map[string]string{"token": "tok"}}
	ctx := context.Background()

	require.NoError(t, probe.Check(ctx, k, "web"))
	assert.Equal(t, "/api/v1/namespaces/web/pods?limit=1", gotPath)
	assert.Equal(t, "Bearer tok", gotAuth)

	code := func(err error) string {
		var e *apperr.Error
		require.ErrorAs(t, err, &e)
		return e.Code + " " + e.Message
	}
	status = http.StatusUnauthorized
	assert.Equal(t, "CLUSTER_TOKEN_REJECTED 클러스터가 Kukie 계정의 토큰을 받지 않았습니다. 토큰 Secret 이 지워졌는지 확인해 주세요.", code(probe.Check(ctx, k, "web")))
	status = http.StatusForbidden
	assert.Equal(t, "CLUSTER_TOKEN_REJECTED Kukie 계정에 namespace web 의 Pod 를 읽을 권한이 없습니다.", code(probe.Check(ctx, k, "web")))
	status = http.StatusNotFound
	assert.True(t, strings.HasPrefix(code(probe.Check(ctx, k, "web")), "NAMESPACE_NOT_FOUND 클러스터에서 web 네임스페이스를"))
	status = http.StatusInternalServerError
	assert.NoError(t, probe.Check(ctx, k, "web"), "5xx 도 닿기는 했다")

	// CA 가 없으면 시스템 신뢰 저장소로 확인하다 실패한다 (JDK SSLException)
	noCA := Kubeconfig{APIServer: srv.URL, Credential: map[string]string{"token": "tok"}}
	assert.Equal(t, "CLUSTER_TOKEN_REJECTED 클러스터의 TLS 인증서를 kubeconfig 의 CA 로 확인하지 못했습니다.", code(probe.Check(ctx, noCA, "web")))

	// 닿지 못하면 Kukie 나가는 주소를 적는다
	dead := Kubeconfig{APIServer: "https://127.0.0.1:1", CAData: &ca, Credential: map[string]string{"token": "tok"}}
	assert.Equal(t, "CLUSTER_API_UNREACHABLE "+clusterAPIUnreachableMessage+" Kukie 주소 203.0.113.10/32 를 API 허용 목록에 넣어 주세요. (주소: https://127.0.0.1:1)",
		code(probe.Check(ctx, dead, "web")))

	// TLS 검증을 끈 kubeconfig 로는 닿아 보지 않는다
	assert.NoError(t, probe.Check(ctx, Kubeconfig{APIServer: "https://127.0.0.1:1", Insecure: true}, "web"))
}
