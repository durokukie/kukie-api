package cluster

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"strings"

	"github.com/durokukie/kukie-api/internal/apperr"
	"github.com/durokukie/kukie-api/internal/store"
)

// 등록 전에 닿아 보다가 생기는 오류 (Kotlin ClusterErrorCode)
var (
	errClusterTokenRejected = func(reason string) *apperr.Error {
		return apperr.New(http.StatusBadRequest, "CLUSTER_TOKEN_REJECTED", reason)
	}
)

// clusterAPIUnreachableMessage 는 Kotlin CLUSTER_API_UNREACHABLE 의 기본 문구다.
const clusterAPIUnreachableMessage = "Kukie 서버가 클러스터 API 주소에 닿지 못했습니다. API 엔드포인트가 접근 허용 IP 목록(OKE 보안 규칙·NSG 등)으로 " +
	"막혀 있다면 Kukie 서버에서 나가는 IP 를 허용해 주세요. 사설 엔드포인트라면 Kukie 가 그 네트워크 안에 있어야 합니다."

// ErrClusterAPIUnreachable 은 Kotlin ClusterApiUnreachableException(apiServer, egressCidrs) 이다.
func ErrClusterAPIUnreachable(apiServer string, egress []string) *apperr.Error {
	hint := "나가는 IP 는 Kukie 에 문의해 주세요."
	if len(egress) > 0 {
		hint = "Kukie 주소 " + strings.Join(egress, ", ") + " 를 API 허용 목록에 넣어 주세요."
	}
	server := ""
	if apiServer != "" {
		server = " (주소: " + apiServer + ")"
	}
	return apperr.New(http.StatusBadGateway, "CLUSTER_API_UNREACHABLE", clusterAPIUnreachableMessage+" "+hint+server)
}

// Probe 는 등록하기 전에 Kukie 서버가 주소·자격증명으로 클러스터에 실제로 닿는지 본다 (Kotlin ClusterApiServerProbe).
// 등록 뒤 서버가 읽을 때(HTTPAPI)와 같은 길(주소 다시 확인, CA, 리다이렉트 안 따라감)로 namespace 의 Pod 목록을 한 번 읽는다.
type Probe interface {
	Check(ctx context.Context, k Kubeconfig, namespace string) error
}

// HTTPProbe 는 Probe 의 실제 구현이다.
type HTTPProbe struct {
	address *AddressChecker
	egress  []string
}

// NewHTTPProbe 를 만든다. egress 는 닿지 못했을 때 허용 목록에 넣으라고 적을 Kukie 나가는 주소다.
func NewHTTPProbe(address *AddressChecker, egress []string) *HTTPProbe {
	return &HTTPProbe{address: address, egress: egress}
}

// Check 는 닿지 못하면 CLUSTER_API_UNREACHABLE, 토큰이 거절되거나 권한이 없으면 CLUSTER_TOKEN_REJECTED, namespace 가 없으면 NAMESPACE_NOT_FOUND 다.
// 그 밖의 답(5xx 등)도 닿기는 했으므로 통과한다.
func (p *HTTPProbe) Check(ctx context.Context, k Kubeconfig, namespace string) error {
	// 인증서를 확인하지 않는 연결로는 자격증명을 보내지 않는다. 등록은 kubeconfig 검사대로 둔다
	if k.Insecure {
		return nil
	}
	// HttpClusterApi.read 와 같이 주소를 다시 본다 (kubeconfig 검사를 지났으면 걸리지 않는다)
	if reason := p.address.Rejection(ctx, k.APIServer); reason != "" {
		return errors.New(reason)
	}
	tlsConfig, err := clientTLS(store.TblCluster{CaData: k.CAData}, k.Credential)
	if err != nil {
		return err
	}
	transport := &http.Transport{TLSClientConfig: tlsConfig, DialContext: (&net.Dialer{Timeout: apiConnectTimeout}).DialContext}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: apiConnectTimeout + apiReadTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(k.APIServer, "/")+"/api/v1/namespaces/"+namespace+"/pods?limit=1", nil)
	if err != nil {
		return err
	}
	if token := k.Credential["token"]; token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := client.Do(req)
	if err != nil {
		if tlsFailure(err) {
			return errClusterTokenRejected("클러스터의 TLS 인증서를 kubeconfig 의 CA 로 확인하지 못했습니다.")
		}
		return ErrClusterAPIUnreachable(k.APIServer, p.egress)
	}
	_ = res.Body.Close()
	switch res.StatusCode {
	case http.StatusUnauthorized:
		return errClusterTokenRejected("클러스터가 Kukie 계정의 토큰을 받지 않았습니다. 토큰 Secret 이 지워졌는지 확인해 주세요.")
	case http.StatusForbidden:
		return errClusterTokenRejected("Kukie 계정에 namespace " + namespace + " 의 Pod 를 읽을 권한이 없습니다.")
	case http.StatusNotFound:
		return errNamespaceMissing(namespace)
	}
	return nil
}

// tlsFailure 는 JDK 의 SSLException 에 해당하는 것이다 (인증서 확인 실패, TLS 가 아닌 답 등).
func tlsFailure(err error) bool {
	var (
		verify    *tls.CertificateVerificationError
		unknown   x509.UnknownAuthorityError
		hostname  x509.HostnameError
		invalid   x509.CertificateInvalidError
		record    tls.RecordHeaderError
		alert     tls.AlertError
		echReject *tls.ECHRejectionError
	)
	return errors.As(err, &verify) || errors.As(err, &unknown) || errors.As(err, &hostname) || errors.As(err, &invalid) ||
		errors.As(err, &record) || errors.As(err, &alert) || errors.As(err, &echReject)
}
