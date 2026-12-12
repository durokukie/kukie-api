package chat

import (
	"context"
	"net/http"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/durokukie/kukie-api/internal/apperr"
	"github.com/durokukie/kukie-api/internal/auth"
	"github.com/durokukie/kukie-api/internal/httpapi"
)

// Handler 는 화면이 쓰는 /conversations 경로 묶음이다.
type Handler struct {
	svc   *Service
	authn *auth.Authenticator
}

// NewHandler 를 만든다.
func NewHandler(svc *Service, authn *auth.Authenticator) *Handler {
	return &Handler{svc: svc, authn: authn}
}

// ConversationPath 는 {conversationId} 경로다. 다른 입력에 끼워 넣으므로 공개 타입이다.
type ConversationPath struct {
	ConversationID string `path:"conversationId" format:"uuid"`
}

type createConversationInput struct {
	Body struct {
		_         struct{} `json:"-" additionalProperties:"true"`
		ClusterID *string  `json:"clusterId,omitempty" nullable:"true" format:"uuid" doc:"대화가 쓸 클러스터. 없으면 400 CLUSTER_REQUIRED"`
		TeamID    *string  `json:"teamId,omitempty" nullable:"true" format:"uuid" doc:"보내면 클러스터의 팀과 같아야 한다"`
		Title     *string  `json:"title,omitempty" nullable:"true" maxLength:"200" doc:"비우면 「새 대화」"`
		Shared    *bool    `json:"shared,omitempty" nullable:"true" doc:"true 면 팀이 함께 보는 대화. 기본은 나만 보는 대화"`
		Namespace *string  `json:"namespace,omitempty" nullable:"true" doc:"비우면 클러스터에 등록한 namespace"`
	}
}

type listConversationsInput struct {
	ClusterID string `query:"clusterId" format:"uuid" doc:"주면 그 클러스터의 대화만"`
}

type renameConversationInput struct {
	ConversationPath
	Body struct {
		_     struct{} `json:"-" additionalProperties:"true"`
		Title string   `json:"title" doc:"앞뒤 공백을 지운 뒤 1~200자"`
	}
}

type createdOutput struct {
	Status int
	Body   CreateConversationResponse
}

type listOutput struct{ Body []ConversationResponse }
type detailOutput struct{ Body ConversationDetailResponse }
type conversationOutput struct{ Body ConversationResponse }

// Register 는 경로를 올린다.
func (h *Handler) Register(api huma.API) {
	mw := huma.Middlewares{h.authn.Required(api)}
	op := func(id, method, path, summary string, status int) huma.Operation {
		return huma.Operation{OperationID: id, Method: method, Path: path, Summary: summary, Tags: []string{"conversation"},
			Security: httpapi.Authenticated, Middlewares: mw, DefaultStatus: status}
	}
	huma.Register(api, op("create-conversation", http.MethodPost, "/conversations", "대화 만들기", 0), h.create)
	huma.Register(api, op("get-conversations", http.MethodGet, "/conversations", "내가 볼 수 있는 대화 목록 (최근에 바뀐 것부터)", 0), h.list)
	huma.Register(api, op("get-conversation", http.MethodGet, "/conversations/{conversationId}", "대화 하나와 요청 기록", 0), h.get)
	huma.Register(api, op("rename-conversation", http.MethodPatch, "/conversations/{conversationId}", "대화 이름 바꾸기", 0), h.rename)
	huma.Register(api, op("delete-conversation", http.MethodDelete, "/conversations/{conversationId}", "대화 삭제", http.StatusNoContent), h.delete)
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

func parseOptional(s *string) (*uuid.UUID, error) {
	if s == nil {
		return nil, nil
	}
	id, err := parse(*s)
	return &id, err
}

// trimmedOrNil 은 앞뒤 공백을 지우고, 비면 nil 이다 (Kotlin trim()?.ifEmpty { null }).
func trimmedOrNil(s *string) *string {
	if s == nil {
		return nil
	}
	t := strings.TrimSpace(*s)
	if t == "" {
		return nil
	}
	return &t
}

func (h *Handler) create(ctx context.Context, in *createConversationInput) (*createdOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	clusterID, err := parseOptional(in.Body.ClusterID)
	if err != nil {
		return nil, err
	}
	teamID, err := parseOptional(in.Body.TeamID)
	if err != nil {
		return nil, err
	}
	input := CreateInput{UserID: userID, ClusterID: clusterID, TeamID: teamID, Namespace: trimmedOrNil(in.Body.Namespace)}
	if t := trimmedOrNil(in.Body.Title); t != nil {
		input.Title = *t
	}
	input.Shared = in.Body.Shared != nil && *in.Body.Shared
	out, err := h.svc.Create(ctx, input)
	if err != nil {
		return nil, err
	}
	return &createdOutput{Status: http.StatusCreated, Body: out}, nil
}

func (h *Handler) list(ctx context.Context, in *listConversationsInput) (*listOutput, error) {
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
	return &listOutput{Body: out}, err
}

func (h *Handler) get(ctx context.Context, in *ConversationPath) (*detailOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	id, err := parse(in.ConversationID)
	if err != nil {
		return nil, err
	}
	out, err := h.svc.Get(ctx, id, userID)
	return &detailOutput{Body: out}, err
}

func (h *Handler) rename(ctx context.Context, in *renameConversationInput) (*conversationOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	id, err := parse(in.ConversationID)
	if err != nil {
		return nil, err
	}
	// Kotlin 은 앞뒤 공백을 지운 값을 @NotBlank·@Size(max = 200) 로 본다.
	title := strings.TrimSpace(in.Body.Title)
	if title == "" || len([]rune(title)) > 200 {
		return nil, apperr.BadRequest
	}
	out, err := h.svc.Rename(ctx, id, userID, title)
	return &conversationOutput{Body: out}, err
}

func (h *Handler) delete(ctx context.Context, in *ConversationPath) (*struct{}, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	id, err := parse(in.ConversationID)
	if err != nil {
		return nil, err
	}
	return nil, h.svc.Delete(ctx, id, userID)
}
