package actionplan

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/durokukie/kukie-api/internal/auth"
	"github.com/durokukie/kukie-api/internal/httpapi"
)

// Handler 는 화면이 쓰는 /action-plans 목록·상세다 (Kotlin ActionPlanController).
type Handler struct {
	svc     *Service
	authn   *auth.Authenticator
	canRead SessionReader
}

// NewHandler 를 만든다. canRead 는 chat.CanReadSession 이다 (대화의 읽기 규칙을 그대로 쓴다).
func NewHandler(svc *Service, authn *auth.Authenticator, canRead SessionReader) *Handler {
	return &Handler{svc: svc, authn: authn, canRead: canRead}
}

type listInput struct {
	ClusterID string `query:"clusterId" format:"uuid" doc:"주면 그 클러스터의 대화만"`
	Status    string `query:"status" enum:"DRAFT,WAITING_APPROVAL,APPROVED,EXECUTING,APPLIED,EFFECT_VERIFIED,REJECTED,EXPIRED,STALE,FAILED,UNKNOWN" doc:"주면 그 상태만"`
}

type (
	summariesOutput struct{ Body []SummaryResponse }
	detailOutput    struct{ Body DetailResponse }
)

// Register 는 경로를 올린다.
func (h *Handler) Register(api huma.API) {
	mw := huma.Middlewares{h.authn.Required(api)}
	op := func(id, path, summary string) huma.Operation {
		return huma.Operation{OperationID: id, Method: http.MethodGet, Path: path, Summary: summary, Tags: []string{"action-plan"},
			Security: httpapi.Authenticated, Middlewares: mw}
	}
	huma.Register(api, op("get-action-plans", "/action-plans", "볼 수 있는 대화의 계획 (최근에 바뀐 것부터)"), h.list)
	huma.Register(api, op("get-action-plan", "/action-plans/{planId}", "계획 상세 (계획서 markdown 과 항목별 칸)"), h.detail)
}

func me(ctx context.Context) (uuid.UUID, error) {
	sub, ok := auth.UserFrom(ctx)
	if !ok {
		return uuid.Nil, auth.ErrUnauthorized
	}
	return sub.UserID, nil
}

func (h *Handler) list(ctx context.Context, in *listInput) (*summariesOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	var clusterID *uuid.UUID
	if in.ClusterID != "" {
		id, err := parse(in.ClusterID)
		if err != nil {
			return nil, err
		}
		clusterID = &id
	}
	var status *string
	if in.Status != "" {
		status = &in.Status
	}
	out, err := h.svc.List(ctx, userID, clusterID, status)
	return &summariesOutput{Body: out}, err
}

func (h *Handler) detail(ctx context.Context, in *PlanPath) (*detailOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	id, err := parse(in.PlanID)
	if err != nil {
		return nil, err
	}
	out, err := h.svc.Detail(ctx, id, userID, h.canRead)
	return &detailOutput{Body: out}, err
}
