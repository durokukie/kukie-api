package app

import (
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/durokukie/kukie-api/internal/cluster"
	"github.com/durokukie/kukie-api/internal/testsupport"
)

// Kotlin OciConnectionIntegrationTest 를 옮겼다. Kotlin 은 FakeOciAccessGateway·FakeApiServerProbe 로 OCI·클러스터에 닿지 않지만,
// 여기서는 가짜 OCI(토큰 교환·Container Engine·IAM, 서명 확인)와 TLS 가짜 Kubernetes API 에 진짜로 닿는다.
// 고객 identity domain 주소(https://idcs-….identity.oraclecloud.com)는 가짜 OCI 로 돌린다.
const (
	ociTenancy     = "ocid1.tenancy.oc1..aaaaaaaatenancyaaaaaaaaaaaaaaaaaa"
	ociCompartment = "ocid1.compartment.oc1..aaaaaaaacompartmentaaaaaaaaaa"
	ociDomain      = "https://idcs-0123456789abcdef0123456789abcdef.identity.oraclecloud.com"
	ociSecret      = "idcscs-test-secret-value"
	okeClusterID   = "ocid1.cluster.oc1.ap-chuncheon-1.aaaaaaaaclusteraaaaaaaaaaaaaaaaaaaa"
)

type ociEnv struct {
	testApp
	t       *testing.T
	oci     *testsupport.FakeOCIDomain
	kube    *testsupport.FakeKubernetes
	adminID uuid.UUID
	admin   []string
	teamID  string
}

func newOCIEnv(t *testing.T) *ociEnv {
	oci := testsupport.StartFakeOCIDomain()
	t.Cleanup(oci.Close)
	kube := testsupport.StartFakeKubernetes("unused-token")
	t.Cleanup(kube.Close)
	ce, identity, query := oci.Endpoints()
	a := newTestApp(t, map[string]string{"CLUSTER_ALLOW_LOCAL": "true", "KUKIE_INTERNAL_TOKEN": agentToken,
		"CLUSTER_OCI_CONTAINERENGINEENDPOINT": ce, "CLUSTER_OCI_IDENTITYENDPOINT": identity, "CLUSTER_OCI_QUERYENDPOINT": query})
	a.OCI.WithTransport(oci.Transport())
	oci.SetKubernetes(kube.URL, kube.CAData)
	oci.AddCompartment(ociTenancy, "root", "")
	oci.AddCompartment(ociCompartment, "prod", ociTenancy)
	oci.AddCluster(testsupport.FakeOKECluster{Region: "ap-chuncheon-1", Compartment: ociCompartment, ID: okeClusterID, Name: "prod-oke", Public: true})
	adminID, admin := a.user(t, "관리자", "admin@example.com")
	teamID := decode[teamBody](t, a.do("POST", "/teams", `{"name":"Kukie"}`, admin...)).ID
	return &ociEnv{testApp: a, t: t, oci: oci, kube: kube, adminID: adminID, admin: admin, teamID: teamID}
}

func (e *ociEnv) issue(h []string, teamID string) (int, map[string]any) {
	rec := e.do("POST", "/clusters/oci/install-code", `{"teamId":"`+teamID+`"}`, h...)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func (e *ociEnv) code(h []string, teamID string) string {
	e.t.Helper()
	status, out := e.issue(h, teamID)
	require.Equal(e.t, 200, status, out)
	return out["code"].(string)
}

func installBody(change func(map[string]any)) map[string]any {
	b := map[string]any{"tenancyId": ociTenancy, "homeRegion": "ap-chuncheon-1", "regions": []string{"ap-chuncheon-1", "ap-seoul-1"},
		"domainUrl": ociDomain + ":443", "compartmentId": ociTenancy, "serviceUserId": "ocid1.user.oc1..aaaaaaaauseraaaaaaaaaaaaaaaaaaaa",
		"clientId": "0123456789abcdef0123456789abcdef", "clientSecret": ociSecret, "trustId": "fedcba9876543210fedcba9876543210"}
	if change != nil {
		change(b)
	}
	return b
}

func (e *ociEnv) complete(code string, body map[string]any) (int, string) {
	e.t.Helper()
	rec := e.do("POST", "/oci/install/"+code+"/complete", mustJSON(body))
	if rec.Code < 500 || rec.Code == 502 || rec.Code == 503 {
		assert.Equal(e.t, "text/plain;charset=UTF-8", rec.Header().Get("Content-Type"))
	}
	return rec.Code, rec.Body.String()
}

// connected 는 연결 명령을 만들고 마친 뒤 그 연결 id 다.
func (e *ociEnv) connected(h []string, teamID string) string {
	e.t.Helper()
	status, text := e.complete(e.code(h, teamID), installBody(nil))
	require.Equal(e.t, 200, status, text)
	var id string
	require.NoError(e.t, e.pool.QueryRow(e.t.Context(), `select id from tbl_oci_connection where team_id = $1`, teamID).Scan(&id))
	return id
}

func (e *ociEnv) register(connectionID, name, region string) *httptest.ResponseRecorder {
	return e.do("POST", "/clusters/oci/connections/"+connectionID+"/clusters",
		mustJSON(map[string]string{"region": region, "clusterId": okeClusterID, "namespace": "default", "name": name}), e.admin...)
}

func (e *ociEnv) count(table string) int {
	var n int
	require.NoError(e.t, e.pool.QueryRow(e.t.Context(), `select count(*) from `+table).Scan(&n))
	return n
}

func resourceName(teamID string) string {
	hex := strings.ReplaceAll(teamID, "-", "")
	return "kukie-" + hex[len(hex)-12:]
}

func TestOCIInstallCodeAndScript(t *testing.T) {
	e := newOCIEnv(t)

	// 연결 명령을 만들면 코드와 Cloud Shell 한 줄 명령과 고객 테넌시에 만들 이름을 준다
	status, out := e.issue(e.admin, e.teamID)
	require.Equal(t, 200, status, out)
	code := out["code"].(string)
	assert.Equal(t, "https://cloud.oracle.com/?cloudshell=true", out["cloudShellUrl"])
	assert.Equal(t, resourceName(e.teamID), out["resourceName"])
	assert.Equal(t, "bash <(curl -sS 'http://localhost:5173/api/oci/install/"+code+"/script')", out["command"])
	n, err := e.rdb.Exists(t.Context(), "oci-install-code:"+cluster.HashInstallCode(code)).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(1), n)

	// 팀 관리자가 아니면 연결 명령을 만들 수 없다
	bobID, bob := e.user(t, "Bob", "bob@example.com")
	_, err = e.pool.Exec(t.Context(), `insert into tbl_team_membership (id, team_id, user_id, role, created_at, updated_at) values ($1, $2, $3, 'MEMBER', now(), now())`,
		uuid.Must(uuid.NewV7()), e.teamID, bobID)
	require.NoError(t, err)
	status, out = e.issue(bob, e.teamID)
	assert.Equal(t, []any{403, "NOT_TEAM_ADMIN"}, []any{status, out["code"]})

	// 로그인 없이 받은 스크립트에는 팀 발급자와 sub 와 JWKS 주소가 들어 있고 bash 로 읽힌다
	rec := e.do("GET", "/oci/install/"+code+"/script", "")
	require.Equal(t, 200, rec.Code, rec.Body.String())
	assert.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
	script := rec.Body.String()
	assert.True(t, strings.HasPrefix(script, "#!/usr/bin/env bash\n"))
	assert.Contains(t, script, "KUKIE_INSTALL_URL='http://localhost:5173/api/oci/install/"+code+"'\n")
	assert.Contains(t, script, "ISSUER='http://localhost:5173/oidc/"+e.teamID+"'\n")
	assert.Contains(t, script, "SUBJECT='kukie:team:"+e.teamID+"'\n")
	assert.Contains(t, script, "KEY_MODE='jwks'\n")
	assert.Contains(t, script, "JWKS_URL='http://localhost:5173/oidc/"+e.teamID+"/jwks.json'\n")
	assert.NotContains(t, script, "{{")
	exit, _ := bashRun(t, "-n", script)
	assert.Equal(t, 0, exit)

	// 없거나 만료된 코드로는 까닭을 찍고 실패하는 스크립트를 준다
	rec = e.do("GET", "/oci/install/"+cluster.NewInstallCode()+"/script", "")
	assert.Equal(t, 404, rec.Code)
	assert.Contains(t, rec.Body.String(), "OCI_INSTALL_CODE_NOT_FOUND")
	exit, _ = bashRun(t, "", rec.Body.String())
	assert.Equal(t, 1, exit)

	// 지우기 스크립트는 로그인 없이 Kukie 이름에만 주고 bash 로 읽힌다
	rec = e.do("GET", "/oci/uninstall/kukie-0123456789ab/script", "")
	require.Equal(t, 200, rec.Code)
	assert.Contains(t, rec.Body.String(), "NAME='kukie-0123456789ab'\n")
	exit, _ = bashRun(t, "-n", rec.Body.String())
	assert.Equal(t, 0, exit)
	assert.Equal(t, 404, e.do("GET", "/oci/uninstall/other-name/script", "").Code)
}

func TestOCIInstallComplete(t *testing.T) {
	e := newOCIEnv(t)
	code := e.code(e.admin, e.teamID)

	// OCI 주소 꼴이 아니거나 홈 리전이 목록에 없으면 받지 않는다
	for i, body := range []map[string]any{
		installBody(func(b map[string]any) { b["domainUrl"] = "https://evil.example.com" }),
		installBody(func(b map[string]any) {
			b["domainUrl"] = "http://idcs-0123456789abcdef0123456789abcdef.identity.oraclecloud.com"
		}),
		installBody(func(b map[string]any) { b["tenancyId"] = "ocid1.compartment.oc1..aaaaaaaaaaaaaaaaaaaaaaaaaaaa" }),
		installBody(func(b map[string]any) { b["regions"] = []string{"ap-seoul-1"} }),
		installBody(func(b map[string]any) { b["regions"] = []string{"ap-chuncheon-1", "evil.com/x"} }),
		installBody(func(b map[string]any) { b["clientSecret"] = "has space in it" }),
		installBody(func(b map[string]any) { delete(b, "trustId") }),
	} {
		status, text := e.complete(code, body)
		assert.Equal(t, 400, status, "%d: %s", i, text)
	}
	_, text := e.complete(code, installBody(func(b map[string]any) { delete(b, "trustId") }))
	assert.Equal(t, "Kukie: trustId 가 필요합니다. (BAD_REQUEST)\n", text)
	_, text = e.complete(code, installBody(func(b map[string]any) { b["regions"] = []string{"ap-seoul-1"} }))
	assert.Equal(t, "Kukie: 홈 리전이 구독한 리전 목록에 없습니다. (OCI_INSTALL_INVALID)\n", text)
	assert.Zero(t, e.oci.Exchanges(), "들어가 보지 않았다")

	// 토큰 교환이나 정책이 아직 퍼지지 않았으면 503 이라 스크립트가 다시 부르고 코드는 남는다
	e.oci.RejectExchange(true)
	status, text := e.complete(code, installBody(nil))
	assert.Equal(t, 503, status)
	assert.True(t, strings.HasPrefix(text, "Kukie: 방금 만든 설정이"), text)
	assert.Contains(t, text, "(OCI: invalid_grant: trust not found) (OCI_TOKEN_EXCHANGE_FAILED)")
	e.oci.RejectExchange(false)
	e.oci.Deny(ociTenancy, true)
	status, text = e.complete(code, installBody(nil))
	assert.Equal(t, 503, status)
	assert.True(t, strings.HasSuffix(text, "(OCI_ACCESS_DENIED)\n"), text)
	assert.Zero(t, e.count("tbl_oci_connection"))
	n, _ := e.rdb.Exists(t.Context(), "oci-install-code:"+cluster.HashInstallCode(code)).Result()
	assert.Equal(t, int64(1), n)

	// 연결을 마치면 OCI 에 들어가 본 뒤 secret 을 암호화해 저장하고 코드를 지운다
	e.oci.Deny(ociTenancy, false)
	exchanges := e.oci.Exchanges()
	status, text = e.complete(code, installBody(nil))
	require.Equal(t, 200, status, text)
	assert.Equal(t, "Kukie: Oracle 계정(테넌시 …aaaaaaaa, 범위 테넌시 전체)을 연결했습니다. Kukie 화면으로 돌아가 OKE 클러스터를 고르세요.\n", text)
	assert.NotContains(t, text, ociSecret)
	assert.Equal(t, exchanges+1, e.oci.Exchanges())
	assert.Zero(t, e.oci.BadSignatures())
	var tenancy, regions, domain, secret, createdBy string
	require.NoError(t, e.pool.QueryRow(t.Context(), `select tenancy_id, regions, domain_url, client_secret, created_by from tbl_oci_connection`).
		Scan(&tenancy, &regions, &domain, &secret, &createdBy))
	assert.Equal(t, []string{ociTenancy, "ap-chuncheon-1,ap-seoul-1", ociDomain, e.adminID.String()}, []string{tenancy, regions, domain, createdBy})
	assert.NotContains(t, secret, ociSecret)
	n, _ = e.rdb.Exists(t.Context(), "oci-install-code:"+cluster.HashInstallCode(code)).Result()
	assert.Zero(t, n)
	status, _ = e.complete(code, installBody(nil))
	assert.Equal(t, 404, status)

	// 같은 테넌시를 다시 연결하면 그 연결을 새 값으로 바꾼다
	status, text = e.complete(e.code(e.admin, e.teamID), installBody(func(b map[string]any) {
		b["compartmentId"], b["clientSecret"] = ociCompartment, "other-secret-value"
	}))
	require.Equal(t, 200, status, text)
	assert.Contains(t, text, "범위 컴파트먼트 하나")
	assert.Equal(t, 1, e.count("tbl_oci_connection"))
	var compartment string
	require.NoError(t, e.pool.QueryRow(t.Context(), `select compartment_id, client_secret from tbl_oci_connection`).Scan(&compartment, &secret))
	assert.Equal(t, ociCompartment, compartment)
	cipher, err := cluster.NewCipher(testCredentialKey)
	require.NoError(t, err)
	plain, err := cipher.Decrypt(secret)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"clientSecret": "other-secret-value"}, plain)

	// 코드를 만든 사람이 더는 관리자가 아니면 연결하지 않는다
	code = e.code(e.admin, e.teamID)
	_, err = e.pool.Exec(t.Context(), `update tbl_team_membership set role = 'MEMBER' where user_id = $1`, e.adminID)
	require.NoError(t, err)
	before := e.oci.Exchanges()
	status, _ = e.complete(code, installBody(nil))
	assert.Equal(t, 403, status)
	assert.Equal(t, before, e.oci.Exchanges())
}

func TestOCIConnectionsAndOKE(t *testing.T) {
	e := newOCIEnv(t)
	connectionID := e.connected(e.admin, e.teamID)
	agentAdmin := append([]string{"X-Kukie-Internal-Token", agentToken}, e.admin...)

	// OKE 를 등록하면 토큰으로 기본 namespace 를 읽어 본 뒤 토큰 없이 저장하고 연결할 때마다 새 토큰을 준다
	okeCalls := e.kube.OKECalls()
	rec := e.register(connectionID, "운영 OKE", "ap-chuncheon-1")
	require.Equal(t, 201, rec.Code, rec.Body.String())
	c := decode[map[string]any](t, rec)
	assert.Equal(t, []any{"OKE", "full", e.kube.URL, "prod-oke", "default"}, []any{c["provider"], c["accessLevel"], c["apiServer"], c["context"], c["namespace"]})
	assert.Greater(t, e.kube.OKECalls(), okeCalls, "OKE 토큰으로 기본 namespace 를 읽어 봤다")
	var credential string
	require.NoError(t, e.pool.QueryRow(t.Context(), `select credential from tbl_cluster where id = $1`, c["id"]).Scan(&credential))
	cipher, err := cluster.NewCipher(testCredentialKey)
	require.NoError(t, err)
	stored, err := cipher.Decrypt(credential)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"type": "oke", "tenancyId": ociTenancy, "region": "ap-chuncheon-1", "clusterId": okeClusterID}, stored)
	clusterID := c["id"].(string)
	rec = e.do("GET", "/internal/clusters/"+clusterID+"/connection", "", agentAdmin...)
	require.Equal(t, 200, rec.Code, rec.Body.String())
	token := decode[map[string]any](t, rec)["credential"].(map[string]any)["token"].(string)
	raw, err := base64.URLEncoding.DecodeString(token)
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(string(raw), "https://containerengine.ap-chuncheon-1.oraclecloud.com/cluster_request/"+okeClusterID+"?authorization="))

	// 연결 목록에는 secret 이 없고 후보에는 이미 등록한 이름이 붙는다
	rec = e.do("GET", "/clusters/oci/connections?teamId="+e.teamID, "", e.admin...)
	require.Equal(t, 200, rec.Code, rec.Body.String())
	assert.NotContains(t, rec.Body.String(), ociSecret)
	assert.NotContains(t, rec.Body.String(), "clientSecret")
	list := decode[[]map[string]any](t, rec)
	require.Len(t, list, 1)
	assert.Equal(t, []any{ociTenancy, true, []any{"ap-chuncheon-1", "ap-seoul-1"}, resourceName(e.teamID), ociDomain},
		[]any{list[0]["tenancyId"], list[0]["wholeTenancy"], list[0]["regions"], list[0]["resourceName"], list[0]["domainUrl"]})
	rec = e.do("GET", "/clusters/oci/connections/"+connectionID+"/candidates", "", e.admin...)
	require.Equal(t, 200, rec.Code, rec.Body.String())
	candidates := decode[[]map[string]any](t, rec)
	require.Len(t, candidates, 1)
	assert.Equal(t, []any{okeClusterID, "prod", true, "ACTIVE", []any{"운영 OKE"}},
		[]any{candidates[0]["clusterId"], candidates[0]["compartmentName"], candidates[0]["publicEndpoint"], candidates[0]["lifecycleState"], candidates[0]["registeredAs"]})
	assert.Zero(t, e.oci.BadSignatures())

	// 구독하지 않은 리전, 이미 있는 이름, 같은 대상은 등록하지 않는다
	st, cd := e.errCode("POST", "/clusters/oci/connections/"+connectionID+"/clusters",
		mustJSON(map[string]string{"region": "us-ashburn-1", "clusterId": okeClusterID, "namespace": "default", "name": "a"}), e.admin)
	assert.Equal(t, [2]any{400, "OKE_REGION_NOT_SUBSCRIBED"}, [2]any{st, cd})
	st, cd = e.errCode("POST", "/clusters/oci/connections/"+connectionID+"/clusters",
		mustJSON(map[string]string{"region": "ap-chuncheon-1", "clusterId": okeClusterID, "namespace": "default", "name": "운영 OKE"}), e.admin)
	assert.Equal(t, [2]any{409, "CLUSTER_NAME_TAKEN"}, [2]any{st, cd})
	st, cd = e.errCode("POST", "/clusters/oci/connections/"+connectionID+"/clusters",
		mustJSON(map[string]string{"region": "ap-chuncheon-1", "clusterId": okeClusterID, "namespace": "default", "name": "b"}), e.admin)
	assert.Equal(t, [2]any{409, "CLUSTER_ALREADY_REGISTERED"}, [2]any{st, cd})
	st, cd = e.errCode("POST", "/clusters/oci/connections/"+connectionID+"/clusters",
		mustJSON(map[string]string{"region": "ap-chuncheon-1", "clusterId": "ocid1.cluster.oc1.ap-chuncheon-1.aaaaaaaaotheraaaaaaaaaaaaaaaaaaaaa", "namespace": "web", "name": "b"}), e.admin)
	assert.Equal(t, [2]any{404, "OKE_CLUSTER_NOT_FOUND"}, [2]any{st, cd})
	st, cd = e.errCode("POST", "/clusters/oci/connections/"+connectionID+"/clusters",
		mustJSON(map[string]string{"region": "ap-chuncheon-1", "clusterId": "not-an-ocid", "namespace": "web", "name": "b"}), e.admin)
	assert.Equal(t, [2]any{400, "BAD_REQUEST"}, [2]any{st, cd})

	// 클러스터에 닿지 못하거나 권한이 아직 퍼지지 않았으면 등록하지 않는다
	e.oci.SetKubernetes("https://127.0.0.1:1", e.kube.CAData)
	st, cd = e.errCode("POST", "/clusters/oci/connections/"+connectionID+"/clusters",
		mustJSON(map[string]string{"region": "ap-chuncheon-1", "clusterId": okeClusterID, "namespace": "web", "name": "a"}), e.admin)
	assert.Equal(t, [2]any{502, "CLUSTER_API_UNREACHABLE"}, [2]any{st, cd})
	denying := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) }))
	defer denying.Close()
	e.oci.SetKubernetes(denying.URL, caOf(denying))
	st, cd = e.errCode("POST", "/clusters/oci/connections/"+connectionID+"/clusters",
		mustJSON(map[string]string{"region": "ap-chuncheon-1", "clusterId": okeClusterID, "namespace": "web", "name": "a"}), e.admin)
	assert.Equal(t, [2]any{409, "OKE_ACCESS_PENDING"}, [2]any{st, cd})
	// 사설·로컬이 아니어도 https 가 아닌 주소는 받지 않는다
	e.oci.SetKubernetes("http://93.184.216.34:6443", e.kube.CAData)
	st, cd = e.errCode("POST", "/clusters/oci/connections/"+connectionID+"/clusters",
		mustJSON(map[string]string{"region": "ap-chuncheon-1", "clusterId": okeClusterID, "namespace": "web", "name": "a"}), e.admin)
	assert.Equal(t, [2]any{400, "OKE_ENDPOINT_REJECTED"}, [2]any{st, cd})
	e.oci.SetKubernetes(e.kube.URL, e.kube.CAData)
	assert.Equal(t, 1, e.count("tbl_cluster"))

	// 다른 팀의 연결은 없는 것과 같다
	_, stranger := e.user(t, "Stranger", "stranger@example.com")
	decode[teamBody](t, e.do("POST", "/teams", `{"name":"Other"}`, stranger...))
	st, cd = e.errCode("GET", "/clusters/oci/connections/"+connectionID+"/candidates", "", stranger)
	assert.Equal(t, [2]any{404, "OCI_CONNECTION_NOT_FOUND"}, [2]any{st, cd})
	st, _ = e.errCode("DELETE", "/clusters/oci/connections/"+connectionID, "", stranger)
	assert.Equal(t, 404, st)

	// 연결을 해제하면 연결을 지우고 지우기 명령을 주며 등록한 OKE 는 다시 연결할 때까지 쓸 수 없다
	rec = e.do("DELETE", "/clusters/oci/connections/"+connectionID, "", e.admin...)
	require.Equal(t, 200, rec.Code, rec.Body.String())
	name := resourceName(e.teamID)
	assert.Equal(t, map[string]any{"resourceName": name, "cloudShellUrl": "https://cloud.oracle.com/?cloudshell=true",
		"uninstallCommand": "bash <(curl -sS 'http://localhost:5173/api/oci/uninstall/" + name + "/script')"}, decode[map[string]any](t, rec))
	assert.Zero(t, e.count("tbl_oci_connection"))
	assert.Empty(t, decode[[]map[string]any](t, e.do("GET", "/clusters/oci/connections?teamId="+e.teamID, "", e.admin...)))
	st, cd = e.errCode("GET", "/internal/clusters/"+clusterID+"/connection", "", agentAdmin)
	assert.Equal(t, [2]any{409, "OCI_CONNECTION_MISSING"}, [2]any{st, cd})
	// 같은 테넌시를 다시 연결하면 그대로 이어진다
	e.connected(e.admin, e.teamID)
	assert.Equal(t, 200, e.do("GET", "/internal/clusters/"+clusterID+"/connection", "", agentAdmin...).Code)

	// 팀을 지우면 Oracle 계정 연결도 지운다
	require.Equal(t, 204, e.do("DELETE", "/teams/"+e.teamID, "", e.admin...).Code)
	assert.Zero(t, e.count("tbl_oci_connection"))
}

func caOf(s *httptest.Server) string {
	return base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.Certificate().Raw}))
}
