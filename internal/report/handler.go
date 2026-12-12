package report

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/durokukie/kukie-api/internal/apperr"
	"github.com/durokukie/kukie-api/internal/auth"
	"github.com/durokukie/kukie-api/internal/chat"
	"github.com/durokukie/kukie-api/internal/httpapi"
	"github.com/durokukie/kukie-api/internal/validate"
)

// Handler 는 보고서 경로 묶음이다 (Kotlin ReportController).
type Handler struct {
	svc   *Service
	authn *auth.Authenticator
}

// NewHandler 를 만든다.
func NewHandler(svc *Service, authn *auth.Authenticator) *Handler {
	return &Handler{svc: svc, authn: authn}
}

// contentLimit 는 본문 길이 한도다 (Kotlin UpdateReportRequest.CONTENT_LIMIT).
const contentLimit = 500_000

type conversationInput struct {
	ConversationID string `path:"conversationId" format:"uuid"`
	TZ             string `query:"tz" doc:"보고서 시각을 그릴 시간대(IANA). 없거나 모르면 팀의 보고서 시간대"`
}

type weeklyInput struct {
	ClusterID string `path:"clusterId" format:"uuid"`
	TZ        string `query:"tz" doc:"없거나 모르면 팀의 보고서 시간대"`
}

type listInput struct {
	ClusterID string `query:"clusterId" format:"uuid"`
}

// ReportPath 는 {reportId} 경로다.
type ReportPath struct {
	ReportID string `path:"reportId" format:"uuid"`
}

type updateInput struct {
	ReportPath
	Body struct {
		_       struct{} `json:"-" additionalProperties:"true"`
		Title   string   `json:"title" doc:"200자 이하"`
		Content string   `json:"content" doc:"Markdown, 50만 자 이하"`
		Version int32    `json:"version" doc:"읽어 온 보고서의 version. 그 사이 다른 저장이 있었으면 409"`
	}
}

type (
	reportOutput  struct{ Body Response }
	createdOutput struct {
		Status int
		Body   Response
	}
	summariesOutput struct{ Body []Summary }
)

// Register 는 경로를 올린다.
func (h *Handler) Register(api huma.API) {
	mw := huma.Middlewares{h.authn.Required(api)}
	op := func(id, method, path, summary string, status int) huma.Operation {
		return huma.Operation{OperationID: id, Method: method, Path: path, Summary: summary, Tags: []string{"report"},
			Security: httpapi.Authenticated, Middlewares: mw, DefaultStatus: status}
	}
	huma.Register(api, op("create-conversation-report", http.MethodPost, "/conversations/{conversationId}/reports",
		"대화 보고서 만들기 (새로 만들면 201 GENERATING, 끝난 턴이 그대로면 200 으로 앞의 것)", 0), h.conversation)
	huma.Register(api, op("create-weekly-report", http.MethodPost, "/clusters/{clusterId}/weekly-reports",
		"클러스터 주간 보고서 직접 만들기 (201 GENERATING)", 0), h.weekly)
	huma.Register(api, op("get-reports", http.MethodGet, "/reports", "볼 수 있는 보고서 (본문 없이)", 0), h.list)
	huma.Register(api, op("get-report", http.MethodGet, "/reports/{reportId}", "보고서 하나", 0), h.get)
	huma.Register(api, op("update-report", http.MethodPut, "/reports/{reportId}", "보고서 고치기 (읽을 수 있으면)", 0), h.update)
	huma.Register(api, op("delete-report", http.MethodDelete, "/reports/{reportId}", "보고서 지우기 (만든 사람이나 팀 관리자)", http.StatusNoContent), h.delete)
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

func (h *Handler) conversation(ctx context.Context, in *conversationInput) (*createdOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	id, err := parse(in.ConversationID)
	if err != nil {
		return nil, err
	}
	out, created, err := h.svc.CreateConversation(ctx, id, userID, chat.ZoneOf(in.TZ))
	if err != nil {
		return nil, err
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	return &createdOutput{Status: status, Body: out}, nil
}

func (h *Handler) weekly(ctx context.Context, in *weeklyInput) (*createdOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	id, err := parse(in.ClusterID)
	if err != nil {
		return nil, err
	}
	out, err := h.svc.CreateWeekly(ctx, id, userID, chat.ZoneOf(in.TZ))
	if err != nil {
		return nil, err
	}
	return &createdOutput{Status: http.StatusCreated, Body: out}, nil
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
	out, err := h.svc.List(ctx, userID, clusterID)
	return &summariesOutput{Body: out}, err
}

func (h *Handler) get(ctx context.Context, in *ReportPath) (*reportOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	id, err := parse(in.ReportID)
	if err != nil {
		return nil, err
	}
	out, err := h.svc.Get(ctx, id, userID)
	return &reportOutput{Body: out}, err
}

func (h *Handler) update(ctx context.Context, in *updateInput) (*reportOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	id, err := parse(in.ReportID)
	if err != nil {
		return nil, err
	}
	b := in.Body
	// Kotlin UpdateReportRequest: title @NotBlank @Size(max = 200), content @Size(max = 500000)
	if err := validate.First(validate.NotBlank(b.Title), validate.Size(b.Title, 0, titleLimit), validate.Size(b.Content, 0, contentLimit)); err != nil {
		return nil, err
	}
	out, err := h.svc.Update(ctx, id, userID, b.Title, b.Content, b.Version)
	return &reportOutput{Body: out}, err
}

func (h *Handler) delete(ctx context.Context, in *ReportPath) (*struct{}, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	id, err := parse(in.ReportID)
	if err != nil {
		return nil, err
	}
	return nil, h.svc.Delete(ctx, id, userID)
}
