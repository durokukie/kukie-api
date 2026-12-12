package report

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/durokukie/kukie-api/internal/cluster"
	"github.com/durokukie/kukie-api/internal/store"
)

// Kotlin PrometheusClusterMetricsReaderTest 를 옮겼다.

// fakeAPI 는 요청 경로(쿼리를 푼 것)를 받아 답을 준다.
type fakeAPI struct {
	answer func(path string) (cluster.APIResponse, error)
	paths  []string
}

func (f *fakeAPI) Read(_ context.Context, _ store.TblCluster, fn func(cluster.Session) error) error {
	return fn(f)
}

func (f *fakeAPI) Get(_ context.Context, path string) (cluster.APIResponse, error) {
	decoded, _ := url.QueryUnescape(path)
	f.paths = append(f.paths, decoded)
	return f.answer(decoded)
}

func ok(body string) (cluster.APIResponse, error) {
	return cluster.APIResponse{Status: 200, Body: body}, nil
}

func servicesBody(namespace, name string, ports ...any) string {
	items := []any{}
	if name != "" {
		var ps []any
		for i := 0; i+1 < len(ports); i += 2 {
			ps = append(ps, map[string]any{"name": ports[i], "port": ports[i+1]})
		}
		items = append(items, map[string]any{"metadata": map[string]any{"namespace": namespace, "name": name}, "spec": map[string]any{"ports": ps}})
	}
	b, _ := json.Marshal(map[string]any{"items": items})
	return string(b)
}

type series struct {
	value  string
	labels map[string]string
}

func vectorBody(s ...series) string {
	result := []any{}
	for _, x := range s {
		labels := x.labels
		if labels == nil {
			labels = map[string]string{}
		}
		result = append(result, map[string]any{"metric": labels, "value": []any{1.0, x.value}})
	}
	b, _ := json.Marshal(map[string]any{"status": "success", "data": map[string]any{"resultType": "vector", "result": result}})
	return string(b)
}

func TestPrometheusReader(t *testing.T) {
	c := store.TblCluster{ID: uuid.New(), Provider: "GENERIC", DefaultNamespace: "web"}
	from, to := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC), time.Date(2026, 11, 9, 0, 0, 0, 0, time.UTC)
	logger := slog.New(slog.DiscardHandler)
	read := func(api cluster.API) MetricsResult {
		return NewPrometheusReader(api, logger).Read(context.Background(), c, from, to)
	}

	t.Run("Prometheus 서비스를 찾아 프록시로 일주일치 지표를 읽는다", func(t *testing.T) {
		api := &fakeAPI{answer: func(path string) (cluster.APIResponse, error) {
			switch {
			case strings.HasPrefix(path, "/api/v1/services?labelSelector=operated-prometheus=true"):
				return ok(servicesBody("monitoring", "prometheus-operated", "web", 9090))
			case strings.Contains(path, "query=count(kube_node_info)"):
				return ok(vectorBody(series{value: "3"}))
			case strings.Contains(path, "kube_node_status_condition"):
				return ok(vectorBody(series{value: "0.99984"}))
			case strings.Contains(path, `job="apiserver"`):
				return ok(vectorBody(series{value: "1"}))
			case strings.Contains(path, "kube_deployment_status_replicas_available"):
				return ok(vectorBody(series{value: "NaN"}))
			case strings.Contains(path, "query=avg_over_time((1 - avg(rate(node_cpu_seconds_total"):
				return ok(vectorBody(series{value: "0.342"}))
			case strings.Contains(path, "query=max_over_time((1 - avg(rate(node_cpu_seconds_total"):
				return ok(vectorBody(series{value: "0.708"}))
			case strings.Contains(path, "query=avg_over_time((1 - sum(node_memory_MemAvailable_bytes)"):
				return ok(vectorBody(series{value: "0.52"}))
			case strings.Contains(path, "query=max_over_time((1 - sum(node_memory_MemAvailable_bytes)"):
				return ok(vectorBody(series{value: "0.68"}))
			case strings.Contains(path, "query=sum(increase(kube_pod_container_status_restarts_total"):
				return ok(vectorBody(series{value: "12.4"}))
			case strings.Contains(path, "query=topk(3,"):
				return ok(vectorBody(series{"5", map[string]string{"namespace": "web", "pod": "worker-1"}}, series{"7.2", map[string]string{"namespace": "web", "pod": "api-7d9f"}}))
			}
			return cluster.APIResponse{Status: 404}, nil
		}}

		result := read(api)

		assert.Equal(t, MetricsResult{Available: &Metrics{
			Nodes: ptr(3), NodeReady: ptr(0.99984), APIServerUp: ptr(1.0), WorkloadsAvailable: nil,
			CPUAverage: ptr(0.342), CPUPeak: ptr(0.708), MemoryAverage: ptr(0.52), MemoryPeak: ptr(0.68),
			Restarts: ptr(int64(12)), TopRestarts: []PodRestarts{{"web", "api-7d9f", 7}, {"web", "worker-1", 5}},
		}}, result)
		var q string
		for _, p := range api.paths {
			if strings.Contains(p, "kube_node_status_condition") {
				q = p
			}
		}
		assert.True(t, strings.HasPrefix(q, "/api/v1/namespaces/monitoring/services/prometheus-operated:web/proxy/api/v1/query?query="), q)
		assert.Contains(t, q, "[604800s]")
		assert.Contains(t, q, "&time="+strconv.FormatInt(to.Unix(), 10))
	})

	t.Run("모든 namespace 를 볼 권한이 없으면 흔히 쓰는 namespace 에서 찾는다", func(t *testing.T) {
		api := &fakeAPI{answer: func(path string) (cluster.APIResponse, error) {
			switch {
			case strings.HasPrefix(path, "/api/v1/services?"):
				return cluster.APIResponse{Status: 403}, nil
			case strings.HasPrefix(path, "/api/v1/namespaces/monitoring/services?labelSelector=app.kubernetes.io/name=prometheus,app.kubernetes.io/component=server"):
				return ok(servicesBody("monitoring", "prometheus-server", "http", 80))
			case strings.HasPrefix(path, "/api/v1/namespaces/monitoring/services?"):
				return ok(servicesBody("", ""))
			case strings.Contains(path, "query=count(kube_node_info)"):
				return ok(vectorBody(series{value: "2"}))
			}
			return ok(vectorBody())
		}}

		result := read(api)

		require.NotNil(t, result.Available)
		assert.Equal(t, ptr(2), result.Available.Nodes)
		var bases []string
		for _, p := range api.paths {
			bases = append(bases, strings.SplitN(p, "?", 2)[0])
		}
		assert.Contains(t, bases, "/api/v1/namespaces/monitoring/services/prometheus-server:http/proxy/api/v1/query")
	})

	t.Run("Prometheus 가 없거나 클러스터를 읽지 못하면 그 까닭을 돌려준다", func(t *testing.T) {
		none := &fakeAPI{answer: func(string) (cluster.APIResponse, error) { return ok(servicesBody("", "")) }}
		broken := &fakeAPI{answer: func(string) (cluster.APIResponse, error) {
			return cluster.APIResponse{}, errors.New("connection refused")
		}}

		assert.Equal(t, MetricsResult{Reason: MetricsNoPrometheus}, read(none))
		assert.Equal(t, MetricsResult{Reason: MetricsUnreadable}, read(broken))
	})

	t.Run("이름 모양이 아닌 서비스는 경로에 넣지 않는다", func(t *testing.T) {
		evil := &fakeAPI{answer: func(string) (cluster.APIResponse, error) {
			return ok(servicesBody("monitoring", "../../secrets", "web", 9090))
		}}
		assert.Equal(t, MetricsResult{Reason: MetricsNoPrometheus}, read(evil))
	})
}
