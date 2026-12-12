package chat

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/durokukie/kukie-api/internal/apperr"
	"github.com/durokukie/kukie-api/internal/auth"
	"github.com/durokukie/kukie-api/internal/httpapi"
	"github.com/durokukie/kukie-api/internal/jsonnul"
	"github.com/durokukie/kukie-api/internal/validate"
)

// InternalHandler 는 에이전트가 쓰는 /internal/conversations·/internal/runs 경로 묶음이다
// (Kotlin InternalChatController·InternalRunController). 모두 X-Kukie-Internal-Token 이 필요하고,
// 사용자 대신 부르는 경로(맥락·요청 시작·요청 찾기)는 그 사용자의 Bearer 토큰도 함께 받는다.
type InternalHandler struct {
	svc      *Service
	authn    *auth.Authenticator
	internal *auth.InternalGuard
}

// NewInternalHandler 를 만든다.
func NewInternalHandler(svc *Service, authn *auth.Authenticator, internal *auth.InternalGuard) *InternalHandler {
	return &InternalHandler{svc: svc, authn: authn, internal: internal}
}

type contextInput struct {
	ConversationPath
	Purpose string `query:"purpose" required:"true" doc:"chat 이면 읽기, approve 면 승인·재개할 수 있는 사람인지도 본다"`
}

type byRequestInput struct {
	ConversationPath
	RequestID string `path:"requestId"`
}

type startRunInput struct {
	ConversationPath
	Body struct {
		_         struct{} `json:"-" additionalProperties:"true"`
		RequestID string   `json:"requestId" doc:"64자 이하. 에이전트가 정한 요청 id. 같은 id 로 다시 오면 이전 run 을 준다"`
		Kind      string   `json:"kind" enum:"chat,mode_change"`
		Mode      string   `json:"mode" doc:"20자 이하"`
		InputText *string  `json:"inputText,omitempty" nullable:"true"`
	}
}

type interruptInput struct {
	ConversationPath
	Body messageBody
}

type messageBody struct {
	_       struct{} `json:"-" additionalProperties:"true"`
	Message string   `json:"message" doc:"끊긴 run 의 오류 메시지"`
}

type repoLinkStateInput struct {
	ConversationPath
	Body struct {
		_     struct{}        `json:"-" additionalProperties:"true"`
		State json.RawMessage `json:"state" doc:"JSON 객체. 통째로 덮어쓴다"`
	}
}

// RunPath 는 {runId} 경로다.
type RunPath struct {
	RunID string `path:"runId" format:"uuid"`
}

type updateRunInput struct {
	RunPath
	Body struct {
		_                   struct{}        `json:"-" additionalProperties:"true"`
		Status              *string         `json:"status,omitempty" nullable:"true" enum:"running,awaiting_approval,recovery_required,completed,failed,interrupted"`
		ResponsePayload     json.RawMessage `json:"responsePayload,omitempty" doc:"JSON 객체. 통째로 바꾼다"`
		AppendAgentMessages json.RawMessage `json:"appendAgentMessages,omitempty" doc:"JSON 배열. 지금까지의 메시지 뒤에 덧붙인다"`
		UsageSummary        json.RawMessage `json:"usageSummary,omitempty" doc:"JSON 객체. 통째로 바꾼다"`
		TitleFrom           *string         `json:"titleFrom,omitempty" nullable:"true" doc:"대화가 기본 제목이면 이 첫 메시지로 제목을 짓는다"`
		Title               *string         `json:"title,omitempty" nullable:"true" doc:"모델이 지은 제목. titleFrom 과 함께 올 때만 쓰고, 못 쓰면 titleFrom 으로 짓는다"`
	}
}

type interruptOrphanedInput struct {
	Body messageBody
}

type (
	contextOutput  struct{ Body ContextResponse }
	runOutput      struct{ Body RunResponse }
	startRunOutput struct {
		Status int
		Body   StartRunResponse
	}
	interruptOutput     struct{ Body InterruptRunsResponse }
	repoLinkStateOutput struct{ Body RepoLinkStateResponse }
	updateRunOutput     struct{ Body UpdateRunResponse }
	orphanedOutput      struct {
		Body struct {
			Interrupted int `json:"interrupted"`
		}
	}
)

// Register 는 경로를 올린다.
func (h *InternalHandler) Register(api huma.API) {
	agent := huma.Middlewares{h.internal.Required(api)}
	asUser := huma.Middlewares{h.internal.Required(api), h.authn.Required(api)}
	op := func(id, method, path, summary string, mw huma.Middlewares, security []map[string][]string) huma.Operation {
		return huma.Operation{OperationID: id, Method: method, Path: path, Summary: summary, Tags: []string{"internal"},
			Security: security, Middlewares: mw}
	}
	const conv = "/internal/conversations/{conversationId}"
	huma.Register(api, op("get-conversation-context", http.MethodGet, conv+"/context", "에이전트가 읽는 대화 맥락", asUser, httpapi.InternalAsUser), h.context)
	huma.Register(api, op("find-run-by-request", http.MethodGet, conv+"/runs/by-request/{requestId}", "requestId 로 run 찾기", asUser, httpapi.InternalAsUser), h.findByRequest)
	huma.Register(api, op("start-run", http.MethodPost, conv+"/runs", "요청 시작 (새로 만들면 201, 같은 requestId 재시도면 200)", asUser, httpapi.InternalAsUser), h.startRun)
	huma.Register(api, op("interrupt-conversation", http.MethodPost, conv+"/interrupt", "대화의 끝나지 않은 run 모두 끊기", agent, httpapi.Internal), h.interrupt)
	huma.Register(api, op("get-repo-link-state", http.MethodGet, conv+"/repo-link-state", "마지막으로 본 레포 연결 상태", agent, httpapi.Internal), h.repoLinkState)
	huma.Register(api, op("update-repo-link-state", http.MethodPut, conv+"/repo-link-state", "레포 연결 상태 덮어쓰기", agent, httpapi.Internal), h.updateRepoLinkState)
	huma.Register(api, op("update-run", http.MethodPatch, "/internal/runs/{runId}", "run 진행 상황 적기", agent, httpapi.Internal), h.updateRun)
	huma.Register(api, op("interrupt-orphaned-runs", http.MethodPost, "/internal/runs/interrupt-orphaned", "모든 running run 끊기 (에이전트 재시작 때)", agent, httpapi.Internal), h.interruptOrphaned)
}

func (h *InternalHandler) context(ctx context.Context, in *contextInput) (*contextOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	id, err := parse(in.ConversationID)
	if err != nil {
		return nil, err
	}
	var approve bool
	switch in.Purpose {
	case "chat":
	case "approve":
		approve = true
	default:
		return nil, apperr.BadRequest
	}
	out, err := h.svc.Context(ctx, id, userID, approve)
	return &contextOutput{Body: out}, err
}

func (h *InternalHandler) findByRequest(ctx context.Context, in *byRequestInput) (*runOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	id, err := parse(in.ConversationID)
	if err != nil {
		return nil, err
	}
	out, err := h.svc.FindRunByRequest(ctx, id, userID, in.RequestID)
	return &runOutput{Body: out}, err
}

func (h *InternalHandler) startRun(ctx context.Context, in *startRunInput) (*startRunOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	id, err := parse(in.ConversationID)
	if err != nil {
		return nil, err
	}
	b := in.Body
	// Kotlin StartRunRequest: requestId @NotBlank @Size(max = 64), mode @NotBlank @Size(max = 20)
	if err := validate.First(validate.NotBlank(b.RequestID), validate.Size(b.RequestID, 0, 64),
		validate.NotBlank(b.Mode), validate.Size(b.Mode, 0, 20)); err != nil {
		return nil, err
	}
	out, err := h.svc.StartRun(ctx, StartRunInput{
		ConversationID: id, UserID: userID, RequestID: b.RequestID, Kind: b.Kind, Mode: b.Mode, InputText: b.InputText,
	})
	if err != nil {
		return nil, err
	}
	status := http.StatusOK
	if out.Created {
		status = http.StatusCreated
	}
	return &startRunOutput{Status: status, Body: out}, nil
}

func (h *InternalHandler) interrupt(ctx context.Context, in *interruptInput) (*interruptOutput, error) {
	id, err := parse(in.ConversationID)
	if err != nil {
		return nil, err
	}
	if err := validate.First(validate.NotBlank(in.Body.Message)); err != nil {
		return nil, err
	}
	out, err := h.svc.Interrupt(ctx, id, in.Body.Message)
	return &interruptOutput{Body: out}, err
}

func (h *InternalHandler) repoLinkState(ctx context.Context, in *ConversationPath) (*repoLinkStateOutput, error) {
	id, err := parse(in.ConversationID)
	if err != nil {
		return nil, err
	}
	out, err := h.svc.RepoLinkState(ctx, id)
	return &repoLinkStateOutput{Body: out}, err
}

func (h *InternalHandler) updateRepoLinkState(ctx context.Context, in *repoLinkStateInput) (*repoLinkStateOutput, error) {
	id, err := parse(in.ConversationID)
	if err != nil {
		return nil, err
	}
	state, err := jsonOf(in.Body.State, '{')
	if err != nil {
		return nil, err
	}
	if state == nil {
		return nil, apperr.BadRequest
	}
	out, err := h.svc.UpdateRepoLinkState(ctx, id, state)
	return &repoLinkStateOutput{Body: out}, err
}

func (h *InternalHandler) updateRun(ctx context.Context, in *updateRunInput) (*updateRunOutput, error) {
	id, err := parse(in.RunID)
	if err != nil {
		return nil, err
	}
	b := in.Body
	input := UpdateRunInput{RunID: id, Status: b.Status, TitleFrom: b.TitleFrom, Title: b.Title}
	if input.ResponsePayload, err = jsonOf(b.ResponsePayload, '{'); err != nil {
		return nil, err
	}
	if input.AppendAgentMessages, err = jsonOf(b.AppendAgentMessages, '['); err != nil {
		return nil, err
	}
	if input.UsageSummary, err = jsonOf(b.UsageSummary, '{'); err != nil {
		return nil, err
	}
	out, err := h.svc.UpdateRun(ctx, input)
	return &updateRunOutput{Body: out}, err
}

func (h *InternalHandler) interruptOrphaned(ctx context.Context, in *interruptOrphanedInput) (*orphanedOutput, error) {
	if err := validate.First(validate.NotBlank(in.Body.Message)); err != nil {
		return nil, err
	}
	n, err := h.svc.InterruptOrphaned(ctx, in.Body.Message)
	out := &orphanedOutput{}
	out.Body.Interrupted = n
	return out, err
}

// jsonOf 는 받은 JSON 칸을 저장할 모양으로 다듬는다. 없거나 null 이면 nil, kind 가 '{' 면 객체, '[' 면 배열만 받는다
// (Kotlin 은 Map·List 타입이라 다른 모양이면 400). Postgres 가 못 받는 NUL 은 바꾼다.
func jsonOf(raw json.RawMessage, kind byte) (json.RawMessage, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	if raw[0] != kind {
		return nil, apperr.BadRequest
	}
	cleaned, err := jsonnul.Clean(raw)
	if err != nil {
		return nil, apperr.BadRequest
	}
	return cleaned, nil
}
