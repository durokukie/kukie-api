package cluster

import (
	"context"
	"net/http"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/durokukie/kukie-api/internal/auth"
	"github.com/durokukie/kukie-api/internal/httpapi"
	"github.com/durokukie/kukie-api/internal/jsontime"
	"github.com/durokukie/kukie-api/internal/validate"
)

// InternalHandler 는 에이전트가 쓰는 클러스터 API 다 (Kotlin InternalClusterController). 모두 내부 토큰이 필요하고,
// 연결 정보는 그 대화의 회원 토큰도 필요하다.
type InternalHandler struct {
	svc      *Service
	internal *auth.InternalGuard
	authn    *auth.Authenticator
	tokens   map[string]TokenSource
}

// NewInternalHandler 를 만든다. tokens 는 EKS·OKE 토큰을 만든다 (HTTPAPI 와 같은 것).
func NewInternalHandler(svc *Service, internal *auth.InternalGuard, authn *auth.Authenticator, tokens map[string]TokenSource) *InternalHandler {
	return &InternalHandler{svc: svc, internal: internal, authn: authn, tokens: tokens}
}

type connectionInput struct {
	ClusterPath
	ExpectedFingerprint string `query:"expectedFingerprint" doc:"주면 그 사이 접속 대상이 바뀌었는지 본다 (바뀌었으면 409 CLUSTER_CHANGED)"`
}

type statusInput struct {
	ClusterPath
	Body struct {
		_           struct{}          `json:"-" additionalProperties:"true"`
		Status      string            `json:"status" enum:"connected,disconnected,auth_expired"`
		CheckedAt   jsontime.DateTime `json:"checkedAt"`
		Fingerprint string            `json:"fingerprint"`
	}
}

type gpuInput struct {
	ClusterPath
	Body struct {
		_           struct{} `json:"-" additionalProperties:"true"`
		HasGpu      bool     `json:"hasGpu"`
		Fingerprint string   `json:"fingerprint"`
	}
}

type connectionOutput struct{ Body ConnectionResponse }

// Register 는 경로 셋을 올린다.
func (h *InternalHandler) Register(api huma.API) {
	agent := huma.Middlewares{h.internal.Required(api)}
	asUser := huma.Middlewares{h.internal.Required(api), h.authn.Required(api)}
	op := func(id, method, path, summary string, mw huma.Middlewares, security []map[string][]string) huma.Operation {
		return huma.Operation{OperationID: id, Method: method, Path: path, Summary: summary, Tags: []string{"internal"},
			Security: security, Middlewares: mw}
	}
	const cluster = "/internal/clusters/{clusterId}"
	huma.Register(api, op("get-cluster-connection", http.MethodGet, cluster+"/connection",
		"에이전트가 클러스터에 붙을 정보 (EKS·OKE 는 그때 만든 토큰)", asUser, httpapi.InternalAsUser), h.connection)
	huma.Register(api, op("update-cluster-status", http.MethodPatch, cluster+"/status", "에이전트가 확인한 연결 상태 적기", agent, httpapi.Internal), h.status)
	huma.Register(api, op("update-cluster-gpu", http.MethodPatch, cluster+"/gpu", "에이전트가 읽은 GPU 여부 적기", agent, httpapi.Internal), h.gpu)
}

func (h *InternalHandler) connection(ctx context.Context, in *connectionInput) (*connectionOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	id, err := parse(in.ClusterID)
	if err != nil {
		return nil, err
	}
	res, err := h.svc.Connection(ctx, id, userID, in.ExpectedFingerprint, h.tokens)
	if err != nil {
		return nil, err
	}
	return &connectionOutput{Body: res}, nil
}

func (h *InternalHandler) status(ctx context.Context, in *statusInput) (*clusterOutput, error) {
	id, err := parse(in.ClusterID)
	if err != nil {
		return nil, err
	}
	if err := validate.First(validate.NotBlank(in.Body.Fingerprint)); err != nil {
		return nil, err
	}
	res, err := h.svc.RecordCheck(ctx, id, in.Body.Status, in.Body.CheckedAt.Time, in.Body.Fingerprint)
	if err != nil {
		return nil, err
	}
	return &clusterOutput{Body: res}, nil
}

func (h *InternalHandler) gpu(ctx context.Context, in *gpuInput) (*clusterOutput, error) {
	id, err := parse(in.ClusterID)
	if err != nil {
		return nil, err
	}
	if err := validate.First(validate.NotBlank(in.Body.Fingerprint)); err != nil {
		return nil, err
	}
	res, err := h.svc.RecordGpu(ctx, id, in.Body.HasGpu, in.Body.Fingerprint)
	if err != nil {
		return nil, err
	}
	return &clusterOutput{Body: res}, nil
}

// EgressResponse 는 Kotlin ClusterEgressResponse 다. Kukie 가 고객 클러스터 API 로 나가는 주소(CIDR)이고, 설정하지 않았으면 비어 있다.
type EgressResponse struct {
	EgressCidrs []string `json:"egressCidrs"`
}

// ParseEgress 는 KUKIE_EGRESS_CIDRS(쉼표로 나눈 CIDR)를 목록으로 만든다. Spring 처럼 앞뒤 공백을 지우고 빈 칸은 뺀다.
func ParseEgress(raw string) []string {
	out := []string{}
	for _, part := range strings.Split(raw, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}
