package cluster

import (
	"context"
	"net/http"
	"regexp"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/durokukie/kukie-api/internal/apperr"
	"github.com/durokukie/kukie-api/internal/auth"
	"github.com/durokukie/kukie-api/internal/httpapi"
	"github.com/durokukie/kukie-api/internal/validate"
)

// Handler 는 /clusters 경로 묶음이다.
type Handler struct {
	egressCIDRs []string
	setup       SetupReader
	svc         *Service
	authn       *auth.Authenticator
}

// NewHandler 를 만든다.
func NewHandler(svc *Service, authn *auth.Authenticator, egressCIDRs []string, setup SetupReader) *Handler {
	return &Handler{svc: svc, authn: authn, egressCIDRs: egressCIDRs, setup: setup}
}

// ClusterPath 는 {clusterId} 경로다. 다른 입력에 끼워 넣으므로 공개 타입이다.
type ClusterPath struct {
	ClusterID string `path:"clusterId" format:"uuid"`
}

type listInput struct {
	TeamID string `query:"teamId" format:"uuid" doc:"주면 그 팀 것만. 없으면 내가 멤버인 모든 팀의 클러스터"`
}

type updateInput struct {
	ClusterPath
	Body struct {
		_          struct{} `json:"-" additionalProperties:"true"`
		Name       *string  `json:"name,omitempty" doc:"100자 이하, 비울 수 없다"`
		Namespace  *string  `json:"namespace,omitempty" doc:"63자 이하"`
		Kubeconfig *string  `json:"kubeconfig,omitempty" doc:"접속 대상·자격 정보를 바꾼다. EKS·OKE 는 안 된다"`
		Context    *string  `json:"context,omitempty" doc:"kubeconfig 에서 고를 context. 없으면 current-context"`
	}
}

type registerInput struct {
	Body struct {
		_          struct{} `json:"-" additionalProperties:"true"`
		Kubeconfig string   `json:"kubeconfig" doc:"토큰 또는 client certificate 가 안에 적힌 kubeconfig (exec·파일 경로는 안 됨)"`
		Name       string   `json:"name" doc:"100자 이하"`
		Context    *string  `json:"context,omitempty"`
		Namespace  *string  `json:"namespace,omitempty" doc:"63자 이하"`
		TeamID     string   `json:"teamId" format:"uuid"`
	}
}

type clusterCreatedOutput struct {
	Status int
	Body   ClusterResponse
}

type deleteInput struct {
	ClusterPath
	DeleteConversations bool `query:"deleteConversations" default:"false" doc:"이 클러스터를 쓰는 대화도 함께 지운다"`
}

type clusterOutput struct{ Body ClusterResponse }
type clustersOutput struct{ Body []ClusterResponse }

// ConversationCountBody 는 Kotlin ClusterConversationCountResponse 다.
type ConversationCountBody struct {
	Count int64 `json:"count"`
}
type countOutput struct{ Body ConversationCountBody }

// Register 는 작업 여섯 개를 올린다.
func (h *Handler) Register(api huma.API) {
	mw := huma.Middlewares{h.authn.Required(api)}
	op := func(id, method, path, summary string, status int) huma.Operation {
		return huma.Operation{OperationID: id, Method: method, Path: path, Summary: summary, Tags: []string{"cluster"},
			Security: httpapi.Authenticated, Middlewares: mw, DefaultStatus: status}
	}
	huma.Register(api, op("register-cluster", http.MethodPost, "/clusters", "kubeconfig 로 클러스터 등록 (팀 관리자)", 0), h.register)
	huma.Register(api, op("get-clusters", http.MethodGet, "/clusters", "클러스터 목록", 0), h.list)
	huma.Register(api, op("get-cluster-egress", http.MethodGet, "/clusters/egress", "고객이 클러스터 API 허용 목록에 넣을 Kukie 나가는 주소", 0), h.egress)
	huma.Register(api, op("get-cluster", http.MethodGet, "/clusters/{clusterId}", "클러스터 하나. 남의 팀 것은 404", 0), h.get)
	huma.Register(api, op("get-cluster-setup", http.MethodGet, "/clusters/{clusterId}/setup", "EKS 클러스터 구성 (버전·엔드포인트·애드온·노드 그룹·서브넷). EKS 가 아니면 unsupported", 0), h.setupInfo)
	huma.Register(api, op("get-cluster-conversation-count", http.MethodGet, "/clusters/{clusterId}/conversations/count", "이 클러스터를 쓰는 대화 수 (관리자)", 0), h.count)
	huma.Register(api, op("update-cluster", http.MethodPatch, "/clusters/{clusterId}", "이름·namespace 바꾸기 (관리자)", 0), h.update)
	huma.Register(api, op("delete-cluster", http.MethodDelete, "/clusters/{clusterId}", "클러스터 삭제 (관리자)", http.StatusNoContent), h.delete)
}

type egressOutput struct{ Body EgressResponse }

type setupOutput struct{ Body SetupResponse }

func (h *Handler) setupInfo(ctx context.Context, in *ClusterPath) (*setupOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	id, err := parse(in.ClusterID)
	if err != nil {
		return nil, err
	}
	res, err := h.svc.Setup(ctx, id, userID, h.setup)
	if err != nil {
		return nil, err
	}
	return &setupOutput{Body: res}, nil
}

func (h *Handler) egress(context.Context, *struct{}) (*egressOutput, error) {
	return &egressOutput{Body: EgressResponse{EgressCidrs: h.egressCIDRs}}, nil
}

func me(ctx context.Context) (uuid.UUID, error) {
	sub, ok := auth.UserFrom(ctx)
	if !ok {
		return uuid.Nil, auth.ErrUnauthorized
	}
	return sub.UserID, nil
}

func parse(s string) (uuid.UUID, error) {
	id, err := uuid.Parse(s)
	if err != nil {
		return uuid.Nil, apperr.BadRequest
	}
	return id, nil
}

func (h *Handler) list(ctx context.Context, in *listInput) (*clustersOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	var teamID *uuid.UUID
	if in.TeamID != "" {
		id, err := parse(in.TeamID)
		if err != nil {
			return nil, err
		}
		teamID = &id
	}
	cs, err := h.svc.List(ctx, userID, teamID)
	return &clustersOutput{Body: cs}, err
}

func (h *Handler) get(ctx context.Context, in *ClusterPath) (*clusterOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	id, err := parse(in.ClusterID)
	if err != nil {
		return nil, err
	}
	c, err := h.svc.Get(ctx, id, userID)
	return &clusterOutput{Body: c}, err
}

func (h *Handler) count(ctx context.Context, in *ClusterPath) (*countOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	id, err := parse(in.ClusterID)
	if err != nil {
		return nil, err
	}
	n, err := h.svc.ConversationCount(ctx, id, userID)
	return &countOutput{Body: ConversationCountBody{Count: n}}, err
}

func (h *Handler) update(ctx context.Context, in *updateInput) (*clusterOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	id, err := parse(in.ClusterID)
	if err != nil {
		return nil, err
	}
	// Kotlin UpdateClusterRequest: name @Size(max = 100) @Pattern, namespace @Size(max = 63)
	if err := validate.First(
		validate.SizePtr(in.Body.Name, 0, 100), nameNotEmpty(in.Body.Name), validate.SizePtr(in.Body.Namespace, 0, 63),
	); err != nil {
		return nil, err
	}
	// Kotlin: name 은 trim, namespace 는 trim 뒤 비면 null
	name := in.Body.Name
	if name != nil {
		t := trim(*name)
		name = &t
	}
	kubeContext := ""
	if c := trimToNil(in.Body.Context); c != nil {
		kubeContext = *c
	}
	c, err := h.svc.Update(ctx, id, userID, name, trimToNil(in.Body.Namespace), in.Body.Kubeconfig, kubeContext)
	return &clusterOutput{Body: c}, err
}

func (h *Handler) delete(ctx context.Context, in *deleteInput) (*struct{}, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	id, err := parse(in.ClusterID)
	if err != nil {
		return nil, err
	}
	return nil, h.svc.Delete(ctx, id, userID, in.DeleteConversations)
}

func (h *Handler) register(ctx context.Context, in *registerInput) (*clusterCreatedOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	teamID, err := parse(in.Body.TeamID)
	if err != nil {
		return nil, err
	}
	// Kotlin @NotBlank: 공백만 있는 값은 거절. 이름은 trim, context·namespace 는 trim 뒤 비면 없음
	if err := validate.First(validate.NotBlank(in.Body.Kubeconfig), validate.NotBlank(in.Body.Name),
		validate.Size(in.Body.Name, 0, 100), validate.SizePtr(in.Body.Namespace, 0, 63)); err != nil {
		return nil, err
	}
	reg := RegisterInput{UserID: userID, TeamID: teamID, Name: trim(in.Body.Name), Kubeconfig: in.Body.Kubeconfig}
	if c := trimToNil(in.Body.Context); c != nil {
		reg.Context = *c
	}
	if n := trimToNil(in.Body.Namespace); n != nil {
		reg.Namespace = *n
	}
	c, err := h.svc.Register(ctx, reg)
	if err != nil {
		return nil, err
	}
	return &clusterCreatedOutput{Status: http.StatusCreated, Body: c}, nil
}

// Kotlin @Pattern(regexp = "(?s).*\\S.*") 은 공백 아닌 글자가 하나는 있어야 한다는 뜻이다. null 은 보지 않는다.
var hasNonSpace = regexp.MustCompile(`(?s)^.*\S.*$`)

func nameNotEmpty(name *string) validate.Check {
	if name == nil {
		return ""
	}
	return validate.Matches(*name, hasNonSpace, "클러스터 이름을 비울 수 없습니다.")
}
