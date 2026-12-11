package cluster

import (
	"context"
	"net/netip"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/durokukie/kukie-api/internal/apperr"
)

func publicChecker() *AddressChecker {
	c := NewAddressChecker(false)
	c.resolve = func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("8.8.8.8")}, nil
	}
	return c
}

const tokenKubeconfig = `
apiVersion: v1
kind: Config
current-context: prod
clusters:
- name: c1
  cluster:
    server: https://k8s.example.com:6443/
    certificate-authority-data: Q0E=
contexts:
- name: prod
  context: {cluster: c1, user: u1, namespace: " team-a "}
- name: dev
  context: {cluster: c1, user: u2}
users:
- name: u1
  user: {token: " abc "}
- name: u2
  user: {client-certificate-data: Y2VydA==, client-key-data: a2V5}
`

func TestParseKubeconfig(t *testing.T) {
	ctx := t.Context()
	k, err := ParseKubeconfig(ctx, tokenKubeconfig, "", publicChecker())
	require.NoError(t, err)
	assert.Equal(t, "prod", k.ContextName, "current-context 를 쓴다")
	assert.Equal(t, "https://k8s.example.com:6443", k.APIServer, "끝의 / 를 뗀다")
	assert.Equal(t, "Q0E=", *k.CAData)
	assert.Equal(t, "team-a", k.Namespace)
	assert.Equal(t, map[string]string{"token": "abc"}, k.Credential)
	assert.False(t, k.Insecure)

	k, err = ParseKubeconfig(ctx, tokenKubeconfig, "dev", publicChecker())
	require.NoError(t, err)
	assert.Equal(t, "default", k.Namespace)
	assert.Equal(t, map[string]string{"client_certificate_data": "Y2VydA==", "client_key_data": "a2V5"}, k.Credential)

	// 지문은 Kotlin 과 같은 계산 (sha256("주소\nCA"))
	assert.Equal(t, Fingerprint("https://k8s.example.com:6443", k.CAData), Fingerprint("https://k8s.example.com:6443", ptr("Q0E=")))
	assert.Len(t, Fingerprint("x", nil), 64)
}

func TestParseKubeconfigRejects(t *testing.T) {
	base := func(cluster, user string) string {
		return "clusters:\n- name: c\n  cluster: " + cluster + "\ncontexts:\n- name: x\n  context: {cluster: c, user: u}\nusers:\n- name: u\n  user: " + user + "\n"
	}
	tests := map[string]string{
		"not yaml: [":  "YAML 오류",
		"- a\n- b":     "kubeconfig 형식이 아닙니다",
		"contexts: []": "context 가 없습니다",
		base(`{server: "https://a.example.com"}`, `{exec: {command: aws}}`):                                                       "exec",
		base(`{server: "https://a.example.com"}`, `{auth-provider: {name: oidc}}`):                                                "auth-provider",
		base(`{server: "https://a.example.com"}`, `{tokenFile: /x}`):                                                              "파일 경로(tokenFile)",
		base(`{server: "https://a.example.com"}`, `{username: a, password: b}`):                                                   "아이디·비밀번호",
		base(`{server: "https://a.example.com"}`, `{}`):                                                                           "자격증명",
		base(`{server: "https://a.example.com"}`, `{client-certificate-data: "not base64!", client-key-data: a2V5}`):              "base64 가 아닙니다",
		base(`{server: "https://a.example.com", certificate-authority: /ca}`, `{token: t}`):                                       "certificate-authority",
		base(`{server: "http://a.example.com"}`, `{token: t}`):                                                                    "https 여야",
		base(`{server: "https://10.0.0.1"}`, `{token: t}`):                                                                        "사설·로컬",
		base(`{server: "https://a.example.com", insecure-skip-tls-verify: true, certificate-authority-data: Q0E=}`, `{token: t}`): "함께 쓸 수 없습니다",
		base(`{}`, `{token: t}`): "server",
	}
	for in, want := range tests {
		_, err := ParseKubeconfig(t.Context(), in, "", publicChecker())
		var appErr *apperr.Error
		require.ErrorAs(t, err, &appErr, in)
		assert.Equal(t, "KUBECONFIG_REJECTED", appErr.Code, in)
		assert.Contains(t, appErr.Message, want, in)
	}

	_, err := ParseKubeconfig(t.Context(), tokenKubeconfig, "nope", publicChecker())
	assert.ErrorContains(t, err, "그런 context 가 없습니다: nope (있는 것: dev, prod)")
	multi := "clusters: [{name: c, cluster: {server: 'https://a.example.com'}}]\ncontexts: [{name: b, context: {cluster: c, user: u}}, {name: a, context: {cluster: c, user: u}}]\nusers: [{name: u, user: {token: t}}]"
	_, err = ParseKubeconfig(t.Context(), multi, "", publicChecker())
	assert.ErrorContains(t, err, "context 가 여럿입니다. 하나를 골라 주세요: a, b")
}

func ptr(s string) *string { return &s }
