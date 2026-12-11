package cluster

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/durokukie/kukie-api/internal/apperr"
	"github.com/durokukie/kukie-api/internal/auth"
	"github.com/durokukie/kukie-api/internal/httpapi"
)

// Handler 는 /clusters 경로 묶음이다.
type Handler struct {
	svc   *Service
	authn *auth.Authenticator
}

// NewHandler 를 만든다.
func NewHandler(svc *Service, authn *auth.Authenticator) *Handler {
	return &Handler{svc: svc, authn: authn}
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
		Name       *string  `json:"name,omitempty" maxLength:"100" pattern:"(?s).*\\S.*"`
		Namespace  *string  `json:"namespace,omitempty" maxLength:"63"`
		Kubeconfig *string  `json:"kubeconfig,omitempty" doc:"아직 옮기지 않았다 (501)"`
		Context    *string  `json:"context,omitempty"`
	}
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

// Register 는 작업 다섯 개를 올린다.
func (h *Handler) Register(api huma.API) {
	mw := huma.Middlewares{h.authn.Required(api)}
	op := func(id, method, path, summary string, status int) huma.Operation {
		return huma.Operation{OperationID: id, Method: method, Path: path, Summary: summary, Tags: []string{"cluster"},
			Security: httpapi.Authenticated, Middlewares: mw, DefaultStatus: status}
	}
	huma.Register(api, op("get-clusters", http.MethodGet, "/clusters", "클러스터 목록", 0), h.list)
	huma.Register(api, op("get-cluster", http.MethodGet, "/clusters/{clusterId}", "클러스터 하나. 남의 팀 것은 404", 0), h.get)
	huma.Register(api, op("get-cluster-conversation-count", http.MethodGet, "/clusters/{clusterId}/conversations/count", "이 클러스터를 쓰는 대화 수 (관리자)", 0), h.count)
	huma.Register(api, op("update-cluster", http.MethodPatch, "/clusters/{clusterId}", "이름·namespace 바꾸기 (관리자)", 0), h.update)
	huma.Register(api, op("delete-cluster", http.MethodDelete, "/clusters/{clusterId}", "클러스터 삭제 (관리자)", http.StatusNoContent), h.delete)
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
	// Kotlin: name 은 trim, namespace 는 trim 뒤 비면 null
	name := in.Body.Name
	if name != nil {
		t := trim(*name)
		name = &t
	}
	c, err := h.svc.Update(ctx, id, userID, name, trimToNil(in.Body.Namespace), in.Body.Kubeconfig != nil)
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
