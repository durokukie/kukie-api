package testsupport

import (
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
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
	eksCalls atomic.Int64

	mu sync.Mutex
	// namespaceStatus 는 namespace → default ServiceAccount 를 읽을 때 줄 상태 코드다. 없으면 200 (namespace 가 있다).
	namespaceStatus map[string]int
	// jobs 는 만든 Job 이름 → 받은 본문, jobConditions 는 Job 이름 → status.conditions, pods 는 Job 이름 → 그 Pod 다.
	jobs          map[string]map[string]any
	jobConditions map[string][]any
	pods          map[string]map[string]any
	// gpuStatus 가 0 이 아니면 Job·Pod 요청에 이 상태 코드만 준다 (권한 없음·고장 흉내).
	gpuStatus int
}

// Jobs 는 받은 Job 본문들이다 (이름 → 본문).
func (f *FakeKubernetes) Jobs() map[string]map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]map[string]any{}
	for k, v := range f.jobs {
		out[k] = v
	}
	return out
}

// SetPrecheckPod 은 그 Job 의 Pod 를 정한다. nil 이면 Pod 가 없다.
func (f *FakeKubernetes) SetPrecheckPod(job string, pod map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.pods == nil {
		f.pods = map[string]map[string]any{}
	}
	if pod == nil {
		delete(f.pods, job)
		return
	}
	f.pods[job] = pod
}

// SetJobConditions 는 그 Job 의 status.conditions 다. Job 이 없으면 만든다.
func (f *FakeKubernetes) SetJobConditions(job string, conditions ...map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.jobs == nil {
		f.jobs = map[string]map[string]any{}
	}
	if f.jobs[job] == nil {
		f.jobs[job] = map[string]any{"metadata": map[string]any{"name": job}}
	}
	if f.jobConditions == nil {
		f.jobConditions = map[string][]any{}
	}
	f.jobConditions[job] = nil
	for _, c := range conditions {
		f.jobConditions[job] = append(f.jobConditions[job], c)
	}
}

// SetGPUStatus 는 Job·Pod 요청에 줄 상태 코드다. 0 이면 정상으로 돌린다.
func (f *FakeKubernetes) SetGPUStatus(status int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gpuStatus = status
}

// ResetGPU 는 Job·Pod 상태를 비운다.
func (f *FakeKubernetes) ResetGPU() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.jobs, f.jobConditions, f.pods, f.gpuStatus = nil, nil, nil, 0
}

// gpu 는 사전 검사 Job·Pod 요청이면 답하고 true 다.
func (f *FakeKubernetes) gpu(w http.ResponseWriter, r *http.Request) bool {
	path := r.URL.Path
	isJobs := strings.HasPrefix(path, "/apis/batch/v1/namespaces/") && strings.Contains(path, "/jobs")
	isPods := strings.HasPrefix(path, "/api/v1/namespaces/") && strings.HasSuffix(path, "/pods")
	if !isJobs && !isPods {
		return false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.gpuStatus != 0 {
		w.WriteHeader(f.gpuStatus)
		return true
	}
	write := func(status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	switch {
	case isJobs && r.Method == http.MethodPost && strings.HasSuffix(path, "/jobs"):
		var job map[string]any
		if json.NewDecoder(r.Body).Decode(&job) != nil {
			write(http.StatusBadRequest, map[string]any{"kind": "Status", "code": 400})
			return true
		}
		name, _ := job["metadata"].(map[string]any)["name"].(string)
		if f.jobs == nil {
			f.jobs = map[string]map[string]any{}
		}
		if _, ok := f.jobs[name]; ok {
			write(http.StatusConflict, map[string]any{"kind": "Status", "code": 409, "reason": "AlreadyExists"})
			return true
		}
		f.jobs[name] = job
		write(http.StatusCreated, job)
	case isJobs && r.Method == http.MethodGet:
		name := path[strings.LastIndex(path, "/")+1:]
		job, ok := f.jobs[name]
		if !ok {
			write(http.StatusNotFound, map[string]any{"kind": "Status", "code": 404, "reason": "NotFound"})
			return true
		}
		out := map[string]any{"metadata": job["metadata"], "status": map[string]any{}}
		if c := f.jobConditions[name]; c != nil {
			out["status"] = map[string]any{"conditions": c}
		}
		write(http.StatusOK, out)
	case isPods && r.Method == http.MethodGet:
		job, _ := strings.CutPrefix(r.URL.Query().Get("labelSelector"), "batch.kubernetes.io/job-name=")
		items := []any{}
		if pod, ok := f.pods[job]; ok {
			items = append(items, pod)
		}
		write(http.StatusOK, map[string]any{"kind": "PodList", "items": items})
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
	return true
}

// SetNamespaceStatus 는 그 namespace 의 default ServiceAccount 를 읽을 때 줄 상태 코드를 정한다 (404 면 namespace 가 없다).
func (f *FakeKubernetes) SetNamespaceStatus(namespace string, status int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.namespaceStatus == nil {
		f.namespaceStatus = map[string]int{}
	}
	f.namespaceStatus[namespace] = status
}

// EKSCalls 는 EKS 토큰으로 받은 요청 수다.
func (f *FakeKubernetes) EKSCalls() int64 { return f.eksCalls.Load() }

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
	if !f.authorized(r.Header.Get("Authorization")) {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if f.gpu(w, r) {
		return
	}
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if ns, ok := strings.CutPrefix(r.URL.Path, "/api/v1/namespaces/"); ok && strings.HasSuffix(ns, "/serviceaccounts/default") {
		f.mu.Lock()
		status, set := f.namespaceStatus[strings.TrimSuffix(ns, "/serviceaccounts/default")]
		f.mu.Unlock()
		if set {
			w.WriteHeader(status)
			return
		}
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
	if eks, ok := strings.CutPrefix(token, "k8s-aws-v1."); ok {
		// aws eks get-token 모양: x-k8s-aws-id 를 서명에 넣은 STS GetCallerIdentity presigned URL (base64url, 패딩 없음)
		raw, err := base64.RawURLEncoding.DecodeString(eks)
		if err != nil {
			return false
		}
		u, err := url.Parse(string(raw))
		if err != nil || !strings.HasPrefix(u.Host, "sts.") || u.Query().Get("Action") != "GetCallerIdentity" ||
			!strings.Contains(u.Query().Get("X-Amz-SignedHeaders"), "x-k8s-aws-id") {
			return false
		}
		f.eksCalls.Add(1)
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
