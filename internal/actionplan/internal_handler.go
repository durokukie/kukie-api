package actionplan

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/durokukie/kukie-api/internal/apperr"
	"github.com/durokukie/kukie-api/internal/auth"
	"github.com/durokukie/kukie-api/internal/httpapi"
	"github.com/durokukie/kukie-api/internal/validate"
)

// InternalHandler 는 에이전트가 쓰는 계획 API 다 (Kotlin InternalActionPlanController). 모두 내부 토큰이 필요하다.
type InternalHandler struct {
	svc      *Service
	internal *auth.InternalGuard
}

// NewInternalHandler 를 만든다.
func NewInternalHandler(svc *Service, internal *auth.InternalGuard) *InternalHandler {
	return &InternalHandler{svc: svc, internal: internal}
}

// RunPath 는 {runId} 경로다.
type RunPath struct {
	RunID string `path:"runId" format:"uuid"`
}

// PlanPath 는 {planId} 경로다.
type PlanPath struct {
	PlanID string `path:"planId" format:"uuid"`
}

type createInput struct {
	RunPath
	Body struct {
		_           struct{}        `json:"-" additionalProperties:"true"`
		ToolCallID  string          `json:"toolCallId" doc:"64자 이하"`
		ToolName    string          `json:"toolName" doc:"50자 이하"`
		Risk        string          `json:"risk" enum:"caution,destructive"`
		RequestHash string          `json:"requestHash" doc:"64자 이하"`
		Payload     json.RawMessage `json:"payload" doc:"JSON 객체. intent·args·command·target·expected_effects … (모양은 에이전트가 정한다)"`
	}
}

type runPlansInput struct {
	RunPath
	ToolCallID string `query:"toolCallId" doc:"주면 그 호출의 계획만 (0~1개)"`
}

type unsettledInput struct {
	ToolName string `query:"toolName" required:"true"`
}

type dryRunInput struct {
	PlanPath
	Body struct {
		_      struct{} `json:"-" additionalProperties:"true"`
		Status string   `json:"status" enum:"succeeded,failed,unsupported"`
		Stdout string   `json:"stdout"`
		Stderr string   `json:"stderr"`
	}
}

type offerInput struct {
	PlanPath
	Body struct {
		_                struct{}        `json:"-" additionalProperties:"true"`
		DecisionGuidance string          `json:"decisionGuidance"`
		PullRequest      json.RawMessage `json:"pullRequest,omitempty" doc:"GitOps 길에서 승인 전에 연 PR {number, url}. kubectl 길이면 없거나 null"`
	}
}

type decisionInput struct {
	PlanPath
	Body struct {
		_        struct{}        `json:"-" additionalProperties:"true"`
		Approved bool            `json:"approved"`
		UserID   string          `json:"userId" format:"uuid" doc:"결정한 사람"`
		Call     json.RawMessage `json:"call,omitempty" doc:"승인하려는 호출 {tool, args, command, risk, target}. 승인이면 꼭 있어야 하고 계획과 같아야 한다. 거절이면 없거나 null"`
	}
}

type resultInput struct {
	PlanPath
	Body struct {
		_           struct{}        `json:"-" additionalProperties:"true"`
		Success     bool            `json:"success"`
		Stdout      string          `json:"stdout"`
		Stderr      string          `json:"stderr"`
		ExitCode    *int64          `json:"exitCode,omitempty" nullable:"true" minimum:"-2147483648" maximum:"2147483647"`
		MergeCommit *string         `json:"mergeCommit,omitempty" nullable:"true" doc:"GitOps 길에서 PR 을 머지한 커밋"`
		SyncResult  json.RawMessage `json:"syncResult,omitempty" doc:"GitOps 길에서 머지 뒤 지켜본 ArgoCD sync 결과 (JSON 객체)"`
	}
}

type syncInput struct {
	PlanPath
	Body struct {
		_          struct{}        `json:"-" additionalProperties:"true"`
		SyncResult json.RawMessage `json:"syncResult" doc:"JSON 객체"`
	}
}

type failInput struct {
	PlanPath
	Body struct {
		_      struct{} `json:"-" additionalProperties:"true"`
		Reason string   `json:"reason" enum:"PERMISSION_DENIED,CONCURRENT_MODIFICATION,DRY_RUN_FAILED,EXECUTION_FAILED,VERIFICATION_FAILED,VERIFICATION_TIMEOUT"`
	}
}

type (
	planOutput    struct{ Body PlanResponse }
	createdOutput struct {
		Status int
		Body   PlanResponse
	}
	plansOutput     struct{ Body []PlanResponse }
	unsettledOutput struct{ Body []UnsettledResponse }
)

// Register 는 경로를 올린다.
func (h *InternalHandler) Register(api huma.API) {
	mw := huma.Middlewares{h.internal.Required(api)}
	op := func(id, method, path, summary string) huma.Operation {
		return huma.Operation{OperationID: id, Method: method, Path: path, Summary: summary, Tags: []string{"internal"},
			Security: httpapi.Internal, Middlewares: mw}
	}
	const plan = "/internal/plans/{planId}"
	huma.Register(api, op("create-plan", http.MethodPost, "/internal/runs/{runId}/plans", "계획 만들기 (새로 만들면 201, 같은 toolCallId 면 200)"), h.create)
	huma.Register(api, op("get-run-plans", http.MethodGet, "/internal/runs/{runId}/plans", "run 의 계획 목록 (만든 순)"), h.runPlans)
	huma.Register(api, op("get-unsettled-plans", http.MethodGet, "/internal/plans/unsettled", "그 도구의 끝나지 않은 계획"), h.unsettled)
	huma.Register(api, op("get-plan", http.MethodGet, plan, "계획 하나"), h.get)
	huma.Register(api, op("record-dry-run", http.MethodPost, plan+"/dry-run", "예행 결과 (DRAFT 만. failed 면 FAILED)"), h.dryRun)
	huma.Register(api, op("offer-plan", http.MethodPost, plan+"/offer", "승인 요청 (예행 통과한 DRAFT → WAITING_APPROVAL)"), h.offer)
	huma.Register(api, op("decide-plan", http.MethodPost, plan+"/decision", "승인·거절"), h.decide)
	huma.Register(api, op("start-plan", http.MethodPost, plan+"/start", "실행 시작 (APPROVED → EXECUTING)"), h.start)
	huma.Register(api, op("record-plan-result", http.MethodPost, plan+"/result", "실행 결과 (성공·exit 0 이면 APPLIED, 아니면 FAILED)"), h.result)
	huma.Register(api, op("record-sync-result", http.MethodPost, plan+"/sync-result", "머지 뒤 sync 결과"), h.syncResult)
	huma.Register(api, op("fail-plan", http.MethodPost, plan+"/fail", "열린 계획을 사유와 함께 FAILED 로"), h.fail)
	huma.Register(api, op("mark-plan-stale", http.MethodPost, plan+"/stale", "결정 전 계획을 STALE 로 (이미 STALE 이면 그대로)"), h.stale)
	huma.Register(api, op("mark-plan-unknown", http.MethodPost, plan+"/unknown", "결과 없는 승인·실행 계획을 UNKNOWN 으로"), h.unknown)
}

func parse(s string) (uuid.UUID, error) {
	id, err := uuid.Parse(s)
	if err != nil {
		return uuid.Nil, apperr.BadRequest
	}
	return id, nil
}

func notBlank(s string) error { return validate.First(validate.NotBlank(s)) }

// object 는 꼭 있어야 하는 JSON 객체 칸을 읽는다 (Kotlin Map 타입: 없거나 null 이거나 다른 모양이면 400).
func object(raw json.RawMessage) (map[string]any, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' {
		return nil, apperr.BadRequest
	}
	m, err := decodeObject(raw)
	if err != nil {
		return nil, apperr.BadRequest
	}
	return m, nil
}

// optionalObject 는 없거나 null 이면 nil 이다.
func optionalObject(raw json.RawMessage) (map[string]any, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	return object(raw)
}

func (h *InternalHandler) create(ctx context.Context, in *createInput) (*createdOutput, error) {
	runID, err := parse(in.RunID)
	if err != nil {
		return nil, err
	}
	b := in.Body
	// Kotlin CreatePlanRequest: 세 칸 모두 @NotBlank @Size
	if err := validate.First(
		validate.NotBlank(b.ToolCallID), validate.Size(b.ToolCallID, 0, 64),
		validate.NotBlank(b.ToolName), validate.Size(b.ToolName, 0, 50),
		validate.NotBlank(b.RequestHash), validate.Size(b.RequestHash, 0, 64),
	); err != nil {
		return nil, err
	}
	if _, err := object(b.Payload); err != nil {
		return nil, err
	}
	out, created, err := h.svc.Create(ctx, CreateInput{
		RunID: runID, ToolCallID: b.ToolCallID, ToolName: b.ToolName, Risk: b.Risk, RequestHash: b.RequestHash, Payload: b.Payload,
	})
	if err != nil {
		return nil, err
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	return &createdOutput{Status: status, Body: out}, nil
}

func (h *InternalHandler) runPlans(ctx context.Context, in *runPlansInput) (*plansOutput, error) {
	runID, err := parse(in.RunID)
	if err != nil {
		return nil, err
	}
	var toolCallID *string
	if in.ToolCallID != "" {
		toolCallID = &in.ToolCallID
	}
	out, err := h.svc.RunPlans(ctx, runID, toolCallID)
	return &plansOutput{Body: out}, err
}

func (h *InternalHandler) unsettled(ctx context.Context, in *unsettledInput) (*unsettledOutput, error) {
	out, err := h.svc.Unsettled(ctx, in.ToolName)
	return &unsettledOutput{Body: out}, err
}

func (h *InternalHandler) get(ctx context.Context, in *PlanPath) (*planOutput, error) {
	id, err := parse(in.PlanID)
	if err != nil {
		return nil, err
	}
	out, err := h.svc.Get(ctx, id)
	return &planOutput{Body: out}, err
}

// run 은 경로의 planId 를 읽고 바꾸는 일을 부른다.
func run(planID string, f func(uuid.UUID) (PlanResponse, error)) (*planOutput, error) {
	id, err := parse(planID)
	if err != nil {
		return nil, err
	}
	out, err := f(id)
	return &planOutput{Body: out}, err
}

func (h *InternalHandler) dryRun(ctx context.Context, in *dryRunInput) (*planOutput, error) {
	return run(in.PlanID, func(id uuid.UUID) (PlanResponse, error) {
		return h.svc.RecordDryRun(ctx, id, in.Body.Status, in.Body.Stdout, in.Body.Stderr)
	})
}

func (h *InternalHandler) offer(ctx context.Context, in *offerInput) (*planOutput, error) {
	b := in.Body
	if err := notBlank(b.DecisionGuidance); err != nil {
		return nil, err
	}
	pr, err := pullRequest(b.PullRequest)
	if err != nil {
		return nil, err
	}
	return run(in.PlanID, func(id uuid.UUID) (PlanResponse, error) {
		return h.svc.Offer(ctx, id, strings.TrimSpace(b.DecisionGuidance), pr)
	})
}

func (h *InternalHandler) decide(ctx context.Context, in *decisionInput) (*planOutput, error) {
	b := in.Body
	userID, err := parse(b.UserID)
	if err != nil {
		return nil, err
	}
	call, err := planCall(b.Call)
	if err != nil {
		return nil, err
	}
	if b.Approved && call == nil {
		return nil, validate.Fail(string(validate.AssertTrue(false))) // Kotlin @AssertTrue callPresentWhenApproved
	}
	return run(in.PlanID, func(id uuid.UUID) (PlanResponse, error) {
		return h.svc.Decide(ctx, id, b.Approved, userID, call)
	})
}

func (h *InternalHandler) start(ctx context.Context, in *PlanPath) (*planOutput, error) {
	return run(in.PlanID, func(id uuid.UUID) (PlanResponse, error) { return h.svc.Start(ctx, id) })
}

func (h *InternalHandler) result(ctx context.Context, in *resultInput) (*planOutput, error) {
	b := in.Body
	sync, err := optionalObject(b.SyncResult)
	if err != nil {
		return nil, err
	}
	r := Result{Success: b.Success, Stdout: b.Stdout, Stderr: b.Stderr, ExitCode: b.ExitCode, SyncResult: sync}
	if b.MergeCommit != nil {
		if m := strings.TrimSpace(*b.MergeCommit); m != "" {
			r.MergeCommit = &m
		}
	}
	return run(in.PlanID, func(id uuid.UUID) (PlanResponse, error) { return h.svc.RecordResult(ctx, id, r) })
}

func (h *InternalHandler) syncResult(ctx context.Context, in *syncInput) (*planOutput, error) {
	sync, err := object(in.Body.SyncResult)
	if err != nil {
		return nil, err
	}
	return run(in.PlanID, func(id uuid.UUID) (PlanResponse, error) { return h.svc.RecordSyncResult(ctx, id, sync) })
}

func (h *InternalHandler) fail(ctx context.Context, in *failInput) (*planOutput, error) {
	return run(in.PlanID, func(id uuid.UUID) (PlanResponse, error) { return h.svc.Fail(ctx, id, in.Body.Reason) })
}

func (h *InternalHandler) stale(ctx context.Context, in *PlanPath) (*planOutput, error) {
	return run(in.PlanID, func(id uuid.UUID) (PlanResponse, error) { return h.svc.MarkStale(ctx, id) })
}

func (h *InternalHandler) unknown(ctx context.Context, in *PlanPath) (*planOutput, error) {
	return run(in.PlanID, func(id uuid.UUID) (PlanResponse, error) { return h.svc.MarkUnknown(ctx, id) })
}

// Struct 칸에 null 을 받으려고(Huma 는 struct 칸에 nullable 을 못 붙인다) 두 칸은 바이트로 받아 여기서 읽는다.

// pullRequest 는 {number(1 이상), url(공백 아님)} 이다. 없거나 null 이면 nil.
func pullRequest(raw json.RawMessage) (*PullRequest, error) {
	m, err := optionalObject(raw)
	if err != nil || m == nil {
		return nil, err
	}
	n, ok := m["number"].(json.Number)
	url, _ := m["url"].(string)
	num, err := n.Int64()
	_, isString := m["url"].(string)
	if !ok || err != nil || !isString {
		return nil, apperr.BadRequest // 빠졌거나 모양이 틀린 칸은 본문을 읽지 못한 것
	}
	// Kotlin PullRequestRequest: number @Positive, url @NotBlank
	if err := validate.First(validate.Positive(num), validate.NotBlank(url)); err != nil {
		return nil, err
	}
	return &PullRequest{Number: num, URL: strings.TrimSpace(url)}, nil
}

// planCall 은 승인하려는 호출이다 (Kotlin PlanCallRequest). 칸이 모두 있어야 한다. 없거나 null 이면 nil.
func planCall(raw json.RawMessage) (*Call, error) {
	m, err := optionalObject(raw)
	if err != nil || m == nil {
		return nil, err
	}
	tool, ok1 := m["tool"].(string)
	risk, ok2 := m["risk"].(string)
	args, ok3 := m["args"].(map[string]any)
	command, ok4 := m["command"].([]any)
	target, ok5 := m["target"].(map[string]any)
	if !ok1 || !ok2 || !ok3 || !ok4 || !ok5 || (risk != "caution" && risk != "destructive") {
		return nil, apperr.BadRequest
	}
	return &Call{Tool: tool, Risk: risk, Args: args, Command: command, Target: target}, nil
}
