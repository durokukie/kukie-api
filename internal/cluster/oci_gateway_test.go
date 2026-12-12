package cluster

import (
	"context"
	"encoding/base64"
	"io"
	"log/slog"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/durokukie/kukie-api/internal/testsupport"
)

const (
	gwTenancy = "ocid1.tenancy.oc1..aaaaaaaatenancy"
	gwChild   = "ocid1.compartment.oc1..aaaaaaaachild"
)

// Kotlin HttpOciAccessGatewayTest 를 가짜 OCI(identity domain·Container Engine·검색·IAM)로 옮겼다.
// 가짜는 토큰 교환에서 받은 세션 공개 키로 모든 호출의 서명을 확인한다.
func newGatewayEnv(t *testing.T) (*OCIGateway, *testsupport.FakeOCIDomain, *fakeIdentity) {
	t.Helper()
	oci := testsupport.StartFakeOCIDomain()
	t.Cleanup(oci.Close)
	ce, identity, query := oci.Endpoints()
	id := &fakeIdentity{}
	gw := NewOCIGateway(nil, nil, id, OCIEndpoints{ContainerEngine: ce, Identity: identity, Query: query}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	oci.AddCompartment(gwTenancy, "root", "")
	oci.AddCompartment(gwChild, "child", gwTenancy)
	return gw, oci, id
}

func gwTarget(oci *testsupport.FakeOCIDomain, compartment string) OCITarget {
	return OCITarget{TeamID: uuid.MustParse("0190a8c4-0000-7000-8000-00000000abcd"), TenancyID: gwTenancy, HomeRegion: "ap-chuncheon-1",
		Regions: []string{"ap-chuncheon-1", "ap-seoul-1"}, DomainURL: oci.URL, CompartmentID: compartment, ClientID: "client-id", secret: "client-secret"}
}

func TestOCIGatewayVerify(t *testing.T) {
	gw, oci, id := newGatewayEnv(t)
	ctx := context.Background()

	// 들어가 보기는 팀 토큰을 client 인증으로 UPST 와 맞바꾸고 그 세션 키로 서명해 홈 리전의 범위에서 OKE 를 읽는다
	require.NoError(t, gw.Verify(ctx, gwTarget(oci, gwTenancy)))
	assert.Equal(t, int64(1), oci.Exchanges())
	assert.Equal(t, []string{oci.URL}, id.domains, "aud 는 고객 identity domain 주소")
	assert.Equal(t, []string{"GET /ce/ap-chuncheon-1/20180222/clusters?compartmentId=" + gwTenancy + "&lifecycleState=ACTIVE&limit=100"}, oci.Calls())
	assert.Zero(t, oci.BadSignatures())

	// 범위에 권한이 없으면(404) 접근 거부다
	oci.Deny(gwChild, true)
	assert.ErrorIs(t, gw.Verify(ctx, gwTarget(oci, gwChild)), ErrOCIAccessDenied)

	// 토큰 교환이 거절되면 OCI 의 까닭을 담는다
	bad := gwTarget(oci, gwTenancy)
	bad.DomainURL = oci.URL + "/nope"
	err := gw.Verify(ctx, bad)
	assert.ErrorContains(t, err, "OCI_TOKEN_EXCHANGE_FAILED: "+ociTokenExchangeFailedMessage)
}

func TestOCIGatewayListClusters(t *testing.T) {
	gw, oci, _ := newGatewayEnv(t)
	ctx := context.Background()
	oci.AddCluster(testsupport.FakeOKECluster{Region: "ap-seoul-1", Compartment: gwChild, ID: "ocid1.cluster.oc1.ap-seoul-1.bbb", Name: "seoul-oke"})
	oci.AddCluster(testsupport.FakeOKECluster{Region: "ap-chuncheon-1", Compartment: gwTenancy, ID: "ocid1.cluster.oc1.ap-chuncheon-1.aaa", Name: "chuncheon-oke", Public: true})
	oci.AddCluster(testsupport.FakeOKECluster{Region: "ap-chuncheon-1", Compartment: gwTenancy, ID: "ocid1.cluster.oc1.ap-chuncheon-1.ccc", Name: "new", State: "CREATING"})
	oci.SetSearch("ap-seoul-1", gwChild)

	// OKE 후보는 구독한 리전마다 검색으로 고른 컴파트먼트에서 찾고 세션은 다시 맞바꾸지 않는다
	first, err := gw.ListClusters(ctx, gwTarget(oci, gwTenancy))
	require.NoError(t, err)
	second, err := gw.ListClusters(ctx, gwTarget(oci, gwTenancy))
	require.NoError(t, err)
	assert.Equal(t, first, second)
	require.Len(t, first, 2)
	assert.Equal(t, []string{"chuncheon-oke", "ap-chuncheon-1", "root"}, []string{first[0].Name, first[0].Region, *first[0].CompartmentName})
	assert.Equal(t, []string{"seoul-oke", "ap-seoul-1", "child"}, []string{first[1].Name, first[1].Region, *first[1].CompartmentName})
	assert.Equal(t, []bool{true, false}, []bool{first[0].PublicEndpoint, first[1].PublicEndpoint})
	assert.Equal(t, "v1.33.1", *first[0].KubernetesVersion)
	assert.Equal(t, int64(1), oci.Exchanges())
	assert.Zero(t, oci.BadSignatures())

	// OCI 가 세션을 거절하면 한 번 다시 맞바꿔 부른다
	oci.RejectNextSession()
	_, err = gw.ListClusters(ctx, gwTarget(oci, gwTenancy))
	require.NoError(t, err)
	assert.Equal(t, int64(2), oci.Exchanges())
}

func TestOCIGatewayDescribeCluster(t *testing.T) {
	gw, oci, _ := newGatewayEnv(t)
	ctx := context.Background()
	oci.SetKubernetes("https://93.184.216.34:6443", "Q0EtREFUQQ==")
	oci.AddCluster(testsupport.FakeOKECluster{Region: "ap-chuncheon-1", Compartment: gwTenancy, ID: "ocid1.cluster.oc1.ap-chuncheon-1.aaa", Name: "prod", Public: true})
	oci.AddCluster(testsupport.FakeOKECluster{Region: "ap-chuncheon-1", Compartment: gwTenancy, ID: "ocid1.cluster.oc1.ap-chuncheon-1.ccc", Name: "new", State: "CREATING"})

	// 클러스터 조회는 kubeconfig 에서 주소와 CA 를 읽고 ACTIVE 가 아니거나 범위 밖이면 거절한다
	endpoint, err := gw.DescribeCluster(ctx, gwTarget(oci, gwTenancy), "ap-chuncheon-1", "ocid1.cluster.oc1.ap-chuncheon-1.aaa")
	require.NoError(t, err)
	assert.Equal(t, OKEEndpoint{Name: "prod", APIServer: "https://93.184.216.34:6443", CAData: "Q0EtREFUQQ=="}, endpoint)
	_, err = gw.DescribeCluster(ctx, gwTarget(oci, gwTenancy), "ap-chuncheon-1", "ocid1.cluster.oc1.ap-chuncheon-1.ccc")
	assert.ErrorIs(t, err, ErrOKEClusterNotReady)
	_, err = gw.DescribeCluster(ctx, gwTarget(oci, gwTenancy), "ap-chuncheon-1", "ocid1.cluster.oc1.ap-chuncheon-1.zzz")
	assert.ErrorIs(t, err, ErrOKEClusterNotFound)
	assert.Zero(t, oci.BadSignatures(), "본문 있는 POST 도 content-length·content-type·x-content-sha256 까지 서명한다")
	assert.Contains(t, oci.Calls(), "POST /ce/ap-chuncheon-1/20180222/clusters/ocid1.cluster.oc1.ap-chuncheon-1.aaa/kubeconfig/content")

	// OKE 토큰은 진짜 Container Engine 주소에 세션 키로 서명한다 (세션은 다시 쓴다)
	token, err := gw.IssueToken(ctx, gwTarget(oci, gwTenancy), "ap-chuncheon-1", "ocid1.cluster.oc1.ap-chuncheon-1.aaa")
	require.NoError(t, err)
	raw, err := base64.URLEncoding.DecodeString(token)
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(string(raw), "https://containerengine.ap-chuncheon-1.oraclecloud.com/cluster_request/ocid1.cluster.oc1.ap-chuncheon-1.aaa?authorization="))
	u, err := url.Parse(string(raw))
	require.NoError(t, err)
	assert.Contains(t, u.Query().Get("authorization"), `keyId="ST$eyJ`)
	assert.Equal(t, int64(1), oci.Exchanges())
}

func TestOCIRenderScripts(t *testing.T) {
	teamID := uuid.MustParse("0190a8c4-0000-7000-8000-0123456789ab")
	id := scriptIdentity{base: "https://dev.durokukie.com/oidc"}
	installURL := OCIInstallURL("https://dev.durokukie.com/", "abc_-DEF")
	assert.Equal(t, "https://dev.durokukie.com/api/oci/install/abc_-DEF", installURL)

	// 연결 스크립트에 주소와 이름과 팀 발급자를 채우고 bash 로 읽힌다
	rendered, err := RenderOCIInstallScript(installURL, teamID, id)
	require.NoError(t, err)
	assert.Contains(t, rendered, "NAME='kukie-0123456789ab'\n")
	assert.Contains(t, rendered, "ISSUER='https://dev.durokukie.com/oidc/"+teamID.String()+"'\n")
	assert.Contains(t, rendered, "SUBJECT='kukie:team:"+teamID.String()+"'\n")
	assert.Contains(t, rendered, "KEY_MODE='jwks'\n")
	assert.Contains(t, rendered, "JWKS_URL='https://dev.durokukie.com/oidc/"+teamID.String()+"/jwks.json'\n")
	assert.Contains(t, rendered, "PUBLIC_CERTIFICATE=''\n")
	assert.NotContains(t, rendered, "{{")
	exit, _ := runBash(t, "-n", rendered)
	assert.Equal(t, 0, exit)

	id.certificate = "MIIBkTCB+wIJAL/x="
	withCert, err := RenderOCIInstallScript(installURL, teamID, id)
	require.NoError(t, err)
	assert.Contains(t, withCert, "KEY_MODE='certificate'\n")
	assert.Contains(t, withCert, "PUBLIC_CERTIFICATE='MIIBkTCB+wIJAL/x='\n")

	// 셸이 특별히 읽는 글자가 든 주소나 Kukie 이름이 아닌 값은 넣지 않는다
	_, err = RenderOCIInstallScript("https://a.com/'; id; '", teamID, id)
	assert.Error(t, err)
	_, err = RenderOCIUninstallScript("kukie-0123456789ab; id")
	assert.Error(t, err)
	_, err = RenderOCIUninstallScript("other")
	assert.Error(t, err)
	uninstall, err := RenderOCIUninstallScript("kukie-0123456789ab")
	require.NoError(t, err)
	assert.Contains(t, uninstall, "NAME='kukie-0123456789ab'\n")
	exit, _ = runBash(t, "-n", uninstall)
	assert.Equal(t, 0, exit)

	assert.Equal(t, "kukie-0123456789ab", OCIResourceName(teamID))
	assert.Equal(t, "bash <(curl -sS 'https://dev.durokukie.com/api/oci/uninstall/kukie-0123456789ab/script')",
		OCIUninstallCommand("https://dev.durokukie.com/", "kukie-0123456789ab"))
}

type scriptIdentity struct{ base, certificate string }

func (s scriptIdentity) URL(teamID uuid.UUID) string     { return s.base + "/" + teamID.String() }
func (s scriptIdentity) JWKSURL(teamID uuid.UUID) string { return s.URL(teamID) + "/jwks.json" }
func (s scriptIdentity) OCIPublicCertificate() string    { return s.certificate }
