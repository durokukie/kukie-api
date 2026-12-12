package testsupport

import (
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"time"
)

// FakeKubernetes 는 고객 클러스터의 Kubernetes API 흉내다 (TLS). Prometheus Operator 서비스 하나와,
// 서비스 프록시로 부르는 Prometheus 쿼리에 늘 같은 값을 준다. 비교 잡에서 두 서버가 같은 클러스터를 읽게 한다.
type FakeKubernetes struct {
	*httptest.Server
	// CAData 는 kubeconfig 의 certificate-authority-data 에 넣을 값이다.
	CAData string
	// Token 은 받아 주는 Bearer 토큰이다. 다른 토큰이면 401.
	Token    string
	calls    atomic.Int64
	okeCalls atomic.Int64
}

// StartFakeKubernetes 를 띄운다. 끝나면 Close 한다.
func StartFakeKubernetes(token string) *FakeKubernetes {
	f := &FakeKubernetes{Token: token}
	f.Server = httptest.NewTLSServer(http.HandlerFunc(f.serve))
	f.CAData = base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: f.Certificate().Raw}))
	return f
}

// Calls 는 받은 요청 수다.
func (f *FakeKubernetes) Calls() int64 { return f.calls.Load() }

// prometheusValues 는 쿼리에 든 글자 → 값이다. 위에서부터 처음 맞는 것을 준다.
var prometheusValues = []struct{ contains, value string }{
	{"count(kube_node_info)", "3"},
	{"kube_node_status_condition", "0.99984"},
	{`job="apiserver"`, "1"},
	{"kube_deployment_status_replicas_available", "0.995"},
	{"avg_over_time((1 - avg(rate(node_cpu_seconds_total", "0.342"},
	{"max_over_time((1 - avg(rate(node_cpu_seconds_total", "0.708"},
	{"avg_over_time((1 - sum(node_memory_MemAvailable_bytes)", "0.52"},
	{"max_over_time((1 - sum(node_memory_MemAvailable_bytes)", "0.68"},
	{"sum(increase(kube_pod_container_status_restarts_total", "12.4"},
}

func (f *FakeKubernetes) serve(w http.ResponseWriter, r *http.Request) {
	f.calls.Add(1)
	if r.Method != http.MethodGet || !f.authorized(r.Header.Get("Authorization")) {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	write := func(v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	switch {
	case r.URL.Path == "/api/v1/services" && r.URL.Query().Get("labelSelector") == "operated-prometheus=true":
		write(map[string]any{"items": []any{map[string]any{
			"metadata": map[string]any{"namespace": "monitoring", "name": "prometheus-operated"},
			"spec":     map[string]any{"ports": []any{map[string]any{"name": "web", "port": 9090}}},
		}}})
	case r.URL.Path == "/api/v1/namespaces/monitoring/services/prometheus-operated:web/proxy/api/v1/query":
		query := r.URL.Query().Get("query")
		result := []any{}
		if strings.HasPrefix(query, "topk(3,") {
			result = append(result,
				map[string]any{"metric": map[string]any{"namespace": "web", "pod": "worker-1"}, "value": []any{1.0, "5"}},
				map[string]any{"metric": map[string]any{"namespace": "web", "pod": "api-7d9f"}, "value": []any{1.0, "7.2"}})
		} else {
			for _, v := range prometheusValues {
				if strings.Contains(query, v.contains) {
					result = append(result, map[string]any{"metric": map[string]any{}, "value": []any{1.0, v.value}})
					break
				}
			}
		}
		write(map[string]any{"status": "success", "data": map[string]any{"resultType": "vector", "result": result}})
	default:
		write(map[string]any{"kind": "List", "items": []any{}})
	}
}

// authorized 는 정해 둔 토큰이거나, OKE 토큰 모양(containerengine 의 cluster_request 주소에 서명을 붙여 base64url 로 적은 것)이면 받는다.
// 서명은 고객 OCI 가 확인하는 것이라 여기서는 모양만 본다. 모양이 맞으면 OKE 로 센다.
func (f *FakeKubernetes) authorized(header string) bool {
	token, ok := strings.CutPrefix(header, "Bearer ")
	if !ok {
		return false
	}
	if token == f.Token {
		return true
	}
	raw, err := base64.URLEncoding.DecodeString(token)
	if err != nil {
		return false
	}
	u, err := url.Parse(string(raw))
	if err != nil || !strings.HasPrefix(u.Host, "containerengine.") || !strings.HasPrefix(u.Path, "/cluster_request/") {
		return false
	}
	authorization := u.Query().Get("authorization")
	if !strings.Contains(authorization, `headers="date (request-target) host",keyId="ST$`) || u.Query().Get("date") == "" {
		return false
	}
	f.okeCalls.Add(1)
	return true
}

// OKECalls 는 OKE 토큰으로 받은 요청 수다.
func (f *FakeKubernetes) OKECalls() int64 { return f.okeCalls.Load() }

// FakeOCIDomain 은 고객 OCI identity domain 의 토큰 교환(/oauth2/v1/token) 흉내다. UPST 모양의 토큰을 준다.
type FakeOCIDomain struct {
	*httptest.Server
	exchanges atomic.Int64
}

// StartFakeOCIDomain 을 띄운다.
func StartFakeOCIDomain() *FakeOCIDomain {
	f := &FakeOCIDomain{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.URL.Path != "/oauth2/v1/token" || r.PostForm.Get("requested_token_type") != "urn:oci:token-type:oci-upst" || r.PostForm.Get("public_key") == "" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid_request"}`))
			return
		}
		f.exchanges.Add(1)
		claims, _ := json.Marshal(map[string]any{"exp": time.Now().Add(time.Hour).Unix()})
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"token": "eyJhbGciOiJSUzI1NiJ9." + base64.RawURLEncoding.EncodeToString(claims) + ".sig"})
	}))
	return f
}

// Exchanges 는 받은 토큰 교환 수다.
func (f *FakeOCIDomain) Exchanges() int64 { return f.exchanges.Load() }
