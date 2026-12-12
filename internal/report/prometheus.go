package report

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"time"

	"github.com/durokukie/kukie-api/internal/cluster"
	"github.com/durokukie/kukie-api/internal/store"
)

// PrometheusReader 는 클러스터 안의 Prometheus 를 API 서버의 서비스 프록시로 읽는다 (Kotlin PrometheusClusterMetricsReader).
// 지표 이름은 kube-state-metrics 와 node-exporter 의 것이다 (kube-prometheus-stack 이 기본으로 깐다).
// 그 둘이 없는 Prometheus 면 해당 항목만 비운다.
type PrometheusReader struct {
	api    cluster.API
	logger *slog.Logger
	// budget 은 쿼리가 느린 Prometheus 때문에 보고서가 멈춘 것으로 보이지 않게 하는 전체 시간이다.
	budget time.Duration
}

// NewPrometheusReader 를 만든다.
func NewPrometheusReader(api cluster.API, logger *slog.Logger) *PrometheusReader {
	return &PrometheusReader{api: api, logger: logger, budget: 60 * time.Second}
}

// Prometheus 를 찾는 규칙과 쿼리 값
var (
	// Prometheus Operator 가 만드는 서비스, 커뮤니티 차트의 서버, kube-prometheus 의 순서로 찾는다
	prometheusSelectors = []string{
		"operated-prometheus=true",
		"app.kubernetes.io/name=prometheus,app.kubernetes.io/component=server",
		"app.kubernetes.io/name=prometheus",
	}
	prometheusPortNames = []string{"http-web", "web", "http"}
	kubernetesName      = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]{0,251}[a-z0-9])?$`)
)

const (
	prometheusPort      = 9090
	monitoringNamespace = "monitoring"
	serviceLimit        = 20
	queryStep           = "5m"
	topRestarts         = 3
	minRangeSeconds     = 300
	queryTimeoutSeconds = 15
)

type promTarget struct{ namespace, service, port string }

type sample struct {
	labels map[string]any
	value  float64
}

var errForbidden = errors.New("forbidden")

// Read 는 MetricsReader 다. 못 읽어도 오류 대신 까닭을 준다.
func (p *PrometheusReader) Read(ctx context.Context, c store.TblCluster, from, to time.Time) MetricsResult {
	var result MetricsResult
	err := p.api.Read(ctx, c, func(s cluster.Session) error {
		target, err := find(ctx, s, c)
		if err != nil {
			return err
		}
		if target == nil {
			result = MetricsResult{Reason: MetricsNoPrometheus}
			return nil
		}
		rangeSeconds := max(int64(to.Sub(from)/time.Second), minRangeSeconds)
		m, err := p.metrics(ctx, s, *target, rangeSeconds, to)
		if err != nil {
			return err
		}
		result = MetricsResult{Available: &m}
		return nil
	})
	if err != nil {
		p.logger.Warn("클러스터 운영 지표를 읽지 못했습니다", "cluster", c.ID, "reason", err)
		return MetricsResult{Reason: MetricsUnreadable}
	}
	return result
}

// find 는 Prometheus 서비스를 찾는다. 모든 namespace 를 볼 권한이 없으면 흔히 쓰는 namespace 와 등록한 namespace 만 본다.
func find(ctx context.Context, s cluster.Session, c store.TblCluster) (*promTarget, error) {
	forbidden := false
	for _, selector := range prometheusSelectors {
		t, err := services(ctx, s, "/api/v1/services", selector)
		if errors.Is(err, errForbidden) {
			forbidden = true
			break
		}
		if err != nil || t != nil {
			return t, err
		}
	}
	if !forbidden {
		return nil, nil
	}
	scopes := []string{monitoringNamespace}
	if c.DefaultNamespace != monitoringNamespace {
		scopes = append(scopes, c.DefaultNamespace)
	}
	for _, namespace := range scopes {
		for _, selector := range prometheusSelectors {
			t, err := services(ctx, s, "/api/v1/namespaces/"+namespace+"/services", selector)
			if errors.Is(err, errForbidden) {
				continue
			}
			if err != nil || t != nil {
				return t, err
			}
		}
	}
	return nil, nil
}

func services(ctx context.Context, s cluster.Session, path, selector string) (*promTarget, error) {
	res, err := s.Get(ctx, path+"?labelSelector="+url.QueryEscape(selector)+"&limit="+strconv.Itoa(serviceLimit))
	if err != nil {
		return nil, err
	}
	if res.Status == 403 {
		return nil, errForbidden
	}
	if res.Status != 200 {
		return nil, fmt.Errorf("서비스 목록을 읽지 못했습니다: %d", res.Status)
	}
	var list map[string]any
	if err := json.Unmarshal([]byte(res.Body), &list); err != nil {
		return nil, err
	}
	items, _ := list["items"].([]any)
	for _, item := range items {
		if svc, ok := item.(map[string]any); ok {
			if t := targetOf(svc); t != nil {
				return t, nil
			}
		}
	}
	return nil, nil
}

func targetOf(svc map[string]any) *promTarget {
	metadata, _ := svc["metadata"].(map[string]any)
	namespace, ok1 := metadata["namespace"].(string)
	name, ok2 := metadata["name"].(string)
	if !ok1 || !ok2 {
		return nil
	}
	spec, _ := svc["spec"].(map[string]any)
	rawPorts, _ := spec["ports"].([]any)
	var ports []map[string]any
	for _, p := range rawPorts {
		if m, ok := p.(map[string]any); ok {
			ports = append(ports, m)
		}
	}
	var port map[string]any
	for _, wanted := range prometheusPortNames {
		for _, p := range ports {
			if p["name"] == wanted {
				port = p
				break
			}
		}
		if port != nil {
			break
		}
	}
	if port == nil {
		for _, p := range ports {
			if n, ok := p["port"].(float64); ok && int(n) == prometheusPort {
				port = p
				break
			}
		}
	}
	if port == nil && len(ports) > 0 {
		port = ports[0]
	}
	if port == nil {
		return nil
	}
	portName, _ := port["name"].(string)
	if portName == "" {
		n, ok := port["port"].(float64)
		if !ok {
			return nil
		}
		portName = strconv.Itoa(int(n))
	}
	// 클러스터가 준 이름을 요청 경로에 넣는다 — 이름 모양이 아니면 쓰지 않는다
	for _, part := range []string{namespace, name, portName} {
		if !kubernetesName.MatchString(part) {
			return nil
		}
	}
	return &promTarget{namespace, name, portName}
}

func (p *PrometheusReader) metrics(ctx context.Context, s cluster.Session, t promTarget, rangeSeconds int64, at time.Time) (Metrics, error) {
	deadline := time.Now().Add(p.budget)
	window := strconv.FormatInt(rangeSeconds, 10) + "s"
	var failure error

	query := func(promql string) []sample {
		if failure != nil || time.Now().After(deadline) {
			return nil
		}
		path := "/api/v1/namespaces/" + t.namespace + "/services/" + t.service + ":" + t.port + "/proxy/api/v1/query"
		res, err := s.Get(ctx, path+"?query="+url.QueryEscape(promql)+"&time="+strconv.FormatInt(at.Unix(), 10)+"&timeout="+strconv.Itoa(queryTimeoutSeconds)+"s")
		if err != nil {
			// Kotlin 은 닿지 못하면 예외로 전체를 "읽지 못함"으로 만든다
			failure = err
			return nil
		}
		if res.Status != 200 {
			p.logger.Warn("Prometheus 쿼리가 실패했습니다", "status", res.Status, "query", promql)
			return nil
		}
		var answer map[string]any
		if err := json.Unmarshal([]byte(res.Body), &answer); err != nil {
			failure = err
			return nil
		}
		return samples(answer)
	}
	value := func(promql string) *float64 {
		if got := query(promql); len(got) > 0 {
			return &got[0].value
		}
		return nil
	}
	ratio := func(promql string) *float64 {
		v := value(promql)
		if v != nil {
			c := math.Min(math.Max(*v, 0), 1)
			v = &c
		}
		return v
	}

	cpu := `(1 - avg(rate(node_cpu_seconds_total{mode="idle"}[` + queryStep + `])))[` + window + ":" + queryStep + "]"
	memory := "(1 - sum(node_memory_MemAvailable_bytes) / sum(node_memory_MemTotal_bytes))[" + window + ":" + queryStep + "]"
	restarts := "increase(kube_pod_container_status_restarts_total[" + window + "])"

	var m Metrics
	if v := value("count(kube_node_info)"); v != nil {
		n := int(*v) // Kotlin Double.toInt(): 0 쪽으로 버림
		m.Nodes = &n
	}
	m.NodeReady = ratio(`avg(avg_over_time(kube_node_status_condition{condition="Ready",status="true"}[` + window + "]))")
	m.APIServerUp = ratio(`avg(avg_over_time(up{job="apiserver"}[` + window + "]))")
	m.WorkloadsAvailable = ratio("avg_over_time((sum(kube_deployment_status_replicas_available) / sum(kube_deployment_spec_replicas))[" + window + ":" + queryStep + "])")
	m.CPUAverage = ratio("avg_over_time(" + cpu + ")")
	m.CPUPeak = ratio("max_over_time(" + cpu + ")")
	m.MemoryAverage = ratio("avg_over_time(" + memory + ")")
	m.MemoryPeak = ratio("max_over_time(" + memory + ")")
	if v := value("sum(" + restarts + ")"); v != nil {
		r := roundToLong(*v)
		m.Restarts = &r
	}
	top := query("topk(" + strconv.Itoa(topRestarts) + ", sum by (namespace, pod) (" + restarts + ") >= 1)")
	sort.SliceStable(top, func(i, j int) bool { return top[i].value > top[j].value })
	m.TopRestarts = []PodRestarts{}
	for _, s := range top {
		namespace, ok1 := s.labels["namespace"].(string)
		pod, ok2 := s.labels["pod"].(string)
		if ok1 && ok2 {
			m.TopRestarts = append(m.TopRestarts, PodRestarts{Namespace: namespace, Pod: pod, Count: roundToLong(s.value)})
		}
	}
	if failure != nil {
		return Metrics{}, failure
	}
	return m, nil
}

// samples 는 vector 답의 표본이다. 값이 없는 구간(NaN)은 뺀다.
func samples(answer map[string]any) []sample {
	if answer["status"] != "success" {
		return nil
	}
	data, _ := answer["data"].(map[string]any)
	result, _ := data["result"].([]any)
	var out []sample
	for _, r := range result {
		series, ok := r.(map[string]any)
		if !ok {
			continue
		}
		pair, _ := series["value"].([]any)
		if len(pair) < 2 {
			continue
		}
		text, ok := pair[1].(string)
		if !ok {
			continue
		}
		v, err := strconv.ParseFloat(text, 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			continue
		}
		labels, _ := series["metric"].(map[string]any)
		out = append(out, sample{labels: labels, value: v})
	}
	return out
}

// roundToLong 은 Kotlin Double.roundToLong() (Math.round: 반올림, .5 는 위로) 이다.
func roundToLong(x float64) int64 { return int64(math.Floor(x + 0.5)) }
