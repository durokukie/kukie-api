package cluster

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/durokukie/kukie-api/internal/auth"
	"github.com/durokukie/kukie-api/internal/httpapi"
)

// GPUHandler 는 /clusters/{clusterId}/gpu 의 노드 그룹·사전 검사 경로다 (Kotlin GpuClusterController). 모두 로그인해야 한다.
type GPUHandler struct {
	svc   *GPUService
	authn *auth.Authenticator
}

// NewGPUHandler 를 만든다.
func NewGPUHandler(svc *GPUService, authn *auth.Authenticator) *GPUHandler {
	return &GPUHandler{svc: svc, authn: authn}
}

type nodeGroupInput struct {
	ClusterPath
	Name string `path:"name"`
	Body struct {
		_ struct{} `json:"-" additionalProperties:"true"`
		// Kotlin 은 Int (null 불가) 라 없거나 null 이면 본문을 읽지 못한다(400 BAD_REQUEST)
		Desired int32 `json:"desired"`
	}
}

type precheckInput struct {
	ClusterPath
	Name string `path:"name"`
}

type nodeGroupsOutput struct{ Body NodeGroupsResponse }
type nodeGroupOutput struct{ Body NodeGroupResponse }
type precheckStartOutput struct{ Body PrecheckStartResponse }
type precheckOutput struct{ Body PrecheckResponse }

// Register 는 작업 네 개를 올린다.
func (h *GPUHandler) Register(api huma.API) {
	mw := huma.Middlewares{h.authn.Required(api)}
	op := func(id, method, path, summary string, status int) huma.Operation {
		return huma.Operation{OperationID: id, Method: method, Path: path, Summary: summary, Tags: []string{"gpu"},
			Security: httpapi.Authenticated, Middlewares: mw, DefaultStatus: status}
	}
	huma.Register(api, op("get-gpu-node-groups", http.MethodGet, "/clusters/{clusterId}/gpu/node-groups",
		"EKS 의 GPU 노드 그룹과 노드 수를 바꿀 수 있는지 (EKS 가 아니면 supported=false)", 0), h.nodeGroups)
	huma.Register(api, op("update-gpu-node-group", http.MethodPut, "/clusters/{clusterId}/gpu/node-groups/{name}",
		"GPU 노드 그룹의 desired 바꾸기 (팀 관리자, 스택의 GpuNodeControl·GpuClusterPattern 필요)", 0), h.updateNodeGroup)
	huma.Register(api, op("start-gpu-precheck", http.MethodPost, "/clusters/{clusterId}/gpu/precheck",
		"애드온을 깔기 전 고객 클러스터에서 바깥으로 나갈 수 있는지 보는 Job 띄우기 (팀 관리자, AccessLevel full)", http.StatusAccepted), h.startPrecheck)
	huma.Register(api, op("get-gpu-precheck", http.MethodGet, "/clusters/{clusterId}/gpu/precheck/{name}",
		"사전 검사 결과 (RUNNING·DONE·FAILED·EXPIRED·IMAGE_PULL_FAILED·UNSCHEDULABLE)", 0), h.precheck)
}

func (h *GPUHandler) nodeGroups(ctx context.Context, in *ClusterPath) (*nodeGroupsOutput, error) {
	userID, clusterID, err := userAndCluster(ctx, in.ClusterID)
	if err != nil {
		return nil, err
	}
	res, err := h.svc.NodeGroups(ctx, clusterID, userID)
	return &nodeGroupsOutput{Body: res}, err
}

func (h *GPUHandler) updateNodeGroup(ctx context.Context, in *nodeGroupInput) (*nodeGroupOutput, error) {
	userID, clusterID, err := userAndCluster(ctx, in.ClusterID)
	if err != nil {
		return nil, err
	}
	res, err := h.svc.UpdateNodeGroup(ctx, clusterID, userID, in.Name, in.Body.Desired)
	return &nodeGroupOutput{Body: res}, err
}

func (h *GPUHandler) startPrecheck(ctx context.Context, in *ClusterPath) (*precheckStartOutput, error) {
	userID, clusterID, err := userAndCluster(ctx, in.ClusterID)
	if err != nil {
		return nil, err
	}
	res, err := h.svc.StartPrecheck(ctx, clusterID, userID)
	return &precheckStartOutput{Body: res}, err
}

func (h *GPUHandler) precheck(ctx context.Context, in *precheckInput) (*precheckOutput, error) {
	userID, clusterID, err := userAndCluster(ctx, in.ClusterID)
	if err != nil {
		return nil, err
	}
	res, err := h.svc.Precheck(ctx, clusterID, userID, in.Name)
	return &precheckOutput{Body: res}, err
}

func userAndCluster(ctx context.Context, clusterID string) (userID, id uuid.UUID, err error) {
	if userID, err = me(ctx); err != nil {
		return
	}
	id, err = parse(clusterID)
	return
}
