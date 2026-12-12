package actionplan

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/durokukie/kukie-api/internal/apperr"
	"github.com/durokukie/kukie-api/internal/jsonnul"
	"github.com/durokukie/kukie-api/internal/store"
)

// 계획의 상태 전이 규칙 (Kotlin ActionPlan 엔티티). DB 행을 plan 으로 읽고, 메서드로 바꾼 뒤 save 로 쓴다.
//
//	DRAFT ─dry-run 통과─▶ DRAFT(예행 있음) ─offer─▶ WAITING_APPROVAL ─approve─▶ APPROVED ─start─▶ EXECUTING ─result─▶ APPLIED
//	  │                                                         │reject                                          └▶ FAILED
//	  └ dry-run 실패 ▶ FAILED                                    └▶ REJECTED        (stale·unknown·fail·close 는 곁가지)

// 상태 (DB 에는 이름 그대로)
const (
	StatusDraft           = "DRAFT"
	StatusWaitingApproval = "WAITING_APPROVAL"
	StatusApproved        = "APPROVED"
	StatusExecuting       = "EXECUTING"
	StatusApplied         = "APPLIED"
	StatusRejected        = "REJECTED"
	StatusStale           = "STALE"
	StatusFailed          = "FAILED"
	StatusUnknown         = "UNKNOWN"
)

// payload·executionResult 안의 키
const (
	keyDryRun      = "dry_run_result"
	keyGuidance    = "decision_guidance"
	keyPullRequest = "pull_request"
	keyMergeCommit = "merge_commit"
	keySyncResult  = "sync_result"
	// SyncWatching 은 sync_result.status 중 서버가 아는 값 하나다 (아직 지켜보는 중). 나머지 모양은 에이전트가 정한다.
	SyncWatching = "syncing"
)

var (
	openStatuses   = []string{StatusDraft, StatusWaitingApproval, StatusApproved, StatusExecuting}
	decidable      = []string{StatusDraft, StatusWaitingApproval}
	runnable       = []string{StatusApproved, StatusExecuting}
	passingDryRuns = []string{"succeeded", "unsupported"}
)

// Kotlin ActionPlanErrorCode
var (
	ErrNotFound = apperr.New(http.StatusNotFound, "NOT_FOUND", "존재하지 않는 Action Plan 입니다.")
)

// stateConflict 는 PLAN_STATE_CONFLICT 다. 메시지에 지금 상태를 넣는다.
func stateConflict(status string) *apperr.Error {
	return apperr.New(http.StatusConflict, "PLAN_STATE_CONFLICT", "지금 상태("+status+")에서는 할 수 없는 동작입니다.")
}

// callMismatch 는 PLAN_CALL_MISMATCH 다. 다른 칸 이름을 메시지에 넣는다.
func callMismatch(fields []string) *apperr.Error {
	return apperr.New(http.StatusConflict, "PLAN_CALL_MISMATCH", "승인하려는 호출이 계획과 다릅니다: "+strings.Join(fields, ", "))
}

// plan 은 바꾸는 중인 계획 하나다. JSON 칸은 숫자를 글자 그대로(json.Number) 들고 있다.
type plan struct {
	row             store.TblActionPlan
	status          string
	payload         map[string]any
	decision        map[string]any
	executionResult map[string]any
	failureReason   *string
	appliedAt       *time.Time
	changed         bool
	now             time.Time
}

func load(row store.TblActionPlan, now time.Time) (*plan, error) {
	p := &plan{row: row, status: row.Status, failureReason: row.FailureReason, appliedAt: row.AppliedAt, now: now}
	var err error
	if p.payload, err = decodeObject(row.Payload); err != nil {
		return nil, err
	}
	if p.decision, err = decodeObject(row.Decision); err != nil {
		return nil, err
	}
	if p.executionResult, err = decodeObject(row.ExecutionResult); err != nil {
		return nil, err
	}
	if p.payload == nil {
		p.payload = map[string]any{}
	}
	return p, nil
}

// decodeObject 는 jsonb 객체를 읽는다. 빈 값(DB null)이면 nil.
func decodeObject(raw []byte) (map[string]any, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		return nil, err
	}
	return m, nil
}

func encode(m map[string]any) ([]byte, error) {
	if m == nil {
		return nil, nil
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(m); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// save 의 인자를 만든다.
func (p *plan) params() (store.SaveActionPlanParams, error) {
	payload, err := encode(p.payload)
	if err != nil {
		return store.SaveActionPlanParams{}, err
	}
	decision, err := encode(p.decision)
	if err != nil {
		return store.SaveActionPlanParams{}, err
	}
	result, err := encode(p.executionResult)
	if err != nil {
		return store.SaveActionPlanParams{}, err
	}
	return store.SaveActionPlanParams{
		ID: p.row.ID, Status: p.status, Payload: payload, Decision: decision, ExecutionResult: result,
		FailureReason: p.failureReason, AppliedAt: p.appliedAt, UpdatedAt: p.now,
	}, nil
}

func (p *plan) require(allowed bool) error {
	if !allowed {
		return stateConflict(p.status)
	}
	return nil
}

func (p *plan) set(status string) { p.status, p.changed = status, true }

// wire 는 결정·결과에 적는 시각이다: 초까지, UTC, ISO_INSTANT ("2026-12-12T01:02:03Z").
func (p *plan) wire() string { return p.now.Truncate(time.Second).Format("2006-01-02T15:04:05Z") }

func (p *plan) dryRunResult() map[string]any {
	m, _ := p.payload[keyDryRun].(map[string]any)
	return m
}

func (p *plan) dryRunPassed() bool {
	s, _ := p.dryRunResult()["status"].(string)
	return slices.Contains(passingDryRuns, s)
}

func (p *plan) guidance() *string {
	if s, ok := p.payload[keyGuidance].(string); ok {
		return &s
	}
	return nil
}

func (p *plan) markFailed(reason string) {
	p.set(StatusFailed)
	p.failureReason = &reason
}

// recordDryRun: DRAFT 이고 예행 결과가 없을 때만. failed 면 FAILED(DRY_RUN_FAILED).
func (p *plan) recordDryRun(status, stdout, stderr string) error {
	if err := p.require(p.status == StatusDraft && p.dryRunResult() == nil); err != nil {
		return err
	}
	p.payload[keyDryRun] = map[string]any{
		"status": status, "stdout": jsonnul.String(stdout), "stderr": jsonnul.String(stderr), "at": p.wire(),
	}
	p.changed = true
	if status == "failed" {
		p.markFailed("DRY_RUN_FAILED")
	}
	return nil
}

// PullRequest 는 GitOps 길에서 승인 전에 연 매니페스트 레포 PR 이다.
type PullRequest struct {
	Number int64
	URL    string
}

// offer: 예행을 통과한 DRAFT 에 판단 가이드를 붙여 WAITING_APPROVAL 로.
func (p *plan) offer(guidance string, pr *PullRequest) error {
	if err := p.require(p.status == StatusDraft && p.dryRunPassed() && p.guidance() == nil); err != nil {
		return err
	}
	p.payload[keyGuidance] = jsonnul.String(guidance)
	if pr != nil {
		p.payload[keyPullRequest] = map[string]any{"number": pr.Number, "url": jsonnul.String(pr.URL)}
	}
	p.set(StatusWaitingApproval)
	return nil
}

// Call 은 에이전트가 실제로 실행하려는 호출이다. 승인하려면 계획과 같아야 한다.
type Call struct {
	Tool    string
	Args    map[string]any
	Command []any
	Risk    string
	Target  map[string]any
}

// approve: 결정 전이고 예행을 통과했고 판단 가이드가 있을 때만. 호출이 계획과 다르면 PLAN_CALL_MISMATCH.
func (p *plan) approve(call Call, userID uuid.UUID) error {
	g := p.guidance()
	if err := p.require(slices.Contains(decidable, p.status) && p.dryRunPassed() && g != nil && *g != "" &&
		p.decision == nil && p.executionResult == nil); err != nil {
		return err
	}
	var mismatched []string
	if call.Tool != p.row.ToolName {
		mismatched = append(mismatched, "tool")
	}
	if !same(cleanNul(call.Args), p.payload["args"]) {
		mismatched = append(mismatched, "args")
	}
	if !same(cleanNul(call.Command), p.payload["command"]) {
		mismatched = append(mismatched, "command")
	}
	if call.Risk != p.row.Risk {
		mismatched = append(mismatched, "risk")
	}
	if !same(cleanNul(call.Target), p.payload["target"]) {
		mismatched = append(mismatched, "target")
	}
	if len(mismatched) > 0 {
		return callMismatch(mismatched)
	}
	p.decide(true, userID)
	return nil
}

// reject: 이미 거절했으면 그대로 둔다 (다시 불러도 성공).
func (p *plan) reject(userID uuid.UUID) error {
	if p.status == StatusRejected && p.decision != nil && p.decision["approved"] == false {
		return nil
	}
	if err := p.require(slices.Contains(decidable, p.status) && p.decision == nil && p.executionResult == nil); err != nil {
		return err
	}
	p.decide(false, userID)
	return nil
}

func (p *plan) decide(approved bool, userID uuid.UUID) {
	p.decision = map[string]any{"approved": approved, "user_id": userID.String(), "at": p.wire()}
	if approved {
		p.set(StatusApproved)
	} else {
		p.set(StatusRejected)
	}
}

// start: APPROVED → EXECUTING (kubectl 을 부르기 직전).
func (p *plan) start() error {
	if err := p.require(p.status == StatusApproved); err != nil {
		return err
	}
	p.set(StatusExecuting)
	return nil
}

// Result 는 실행 결과다.
type Result struct {
	Success     bool
	Stdout      string
	Stderr      string
	ExitCode    *int64
	MergeCommit *string        // GitOps 길에서 PR 을 머지한 커밋
	SyncResult  map[string]any // GitOps 길에서 머지 뒤 지켜본 sync 결과
}

// recordResult: 승인·실행 중이고 결과가 없을 때만. 성공이고 exitCode 가 0 이면 APPLIED, 아니면 FAILED(EXECUTION_FAILED).
func (p *plan) recordResult(r Result) error {
	if err := p.require(slices.Contains(runnable, p.status) && p.decision != nil && p.executionResult == nil); err != nil {
		return err
	}
	var exit any
	if r.ExitCode != nil {
		exit = *r.ExitCode
	}
	p.executionResult = map[string]any{
		"success": r.Success, "stdout": jsonnul.String(r.Stdout), "stderr": jsonnul.String(r.Stderr),
		"exit_code": exit, "at": p.wire(),
	}
	if r.MergeCommit != nil {
		p.executionResult[keyMergeCommit] = jsonnul.String(*r.MergeCommit)
	}
	if r.SyncResult != nil {
		p.executionResult[keySyncResult] = cleanNul(r.SyncResult)
	}
	p.changed = true
	if r.Success && r.ExitCode != nil && *r.ExitCode == 0 {
		at := p.now.Truncate(time.Second)
		p.appliedAt = &at
		p.set(StatusApplied)
	} else {
		p.markFailed("EXECUTION_FAILED")
	}
	return nil
}

// recordSyncResult: 머지를 먼저 기록한 PR 길 계획에 지켜본 sync 결과를 나중에 얹는다.
// 지켜보는 중(syncing)인 계획만 바꾼다. 같은 값이 다시 오면 그대로 성공한다 (응답을 잃은 재시도).
func (p *plan) recordSyncResult(sync map[string]any) error {
	current, _ := p.executionResult[keySyncResult].(map[string]any)
	next := cleanNul(sync)
	if p.status == StatusApplied && current != nil && same(current, next) {
		return nil
	}
	if err := p.require(p.status == StatusApplied && p.executionResult != nil && p.executionResult[keyMergeCommit] != nil &&
		current != nil && current["status"] == SyncWatching); err != nil {
		return err
	}
	p.executionResult[keySyncResult] = next
	p.changed = true
	return nil
}

// fail: 열린 계획을 사유와 함께 FAILED 로.
func (p *plan) fail(reason string) error {
	if err := p.require(slices.Contains(openStatuses, p.status)); err != nil {
		return err
	}
	p.markFailed(reason)
	return nil
}

// markStale: 승인 순간 전제가 깨진, 결정 전 계획을 STALE 로. 이미 STALE 이면 그대로.
func (p *plan) markStale() error {
	if p.status == StatusStale {
		return nil
	}
	if err := p.require(slices.Contains(decidable, p.status) && p.decision == nil && p.executionResult == nil); err != nil {
		return err
	}
	p.set(StatusStale)
	return nil
}

// markUnknown: 결과 없이 승인·실행 중인 계획을 UNKNOWN 으로.
func (p *plan) markUnknown() error {
	if err := p.require(slices.Contains(runnable, p.status) && p.executionResult == nil); err != nil {
		return err
	}
	p.set(StatusUnknown)
	return nil
}

// cleanNul 은 Go 값 안의 문자열·키에서 NUL 을 바꾼다 (Kotlin withoutNul).
func cleanNul[T any](v T) T {
	return walkNul(v).(T)
}

func walkNul(v any) any {
	switch t := v.(type) {
	case string:
		return jsonnul.String(t)
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, item := range t {
			out[jsonnul.String(k)] = walkNul(item)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i := range t {
			out[i] = walkNul(t[i])
		}
		return out
	default:
		return v
	}
}

// same 은 두 JSON 값이 뜻이 같은지 본다 (Kotlin JsonValues.same).
// 숫자는 표기가 달라도 값이 같으면 같다 (3 과 3.0). 객체는 키 순서를 보지 않는다.
func same(left, right any) bool {
	ln, lok := number(left)
	rn, rok := number(right)
	if lok && rok {
		return ln.Cmp(rn) == 0
	}
	switch l := left.(type) {
	case map[string]any:
		r, ok := right.(map[string]any)
		if !ok || len(l) != len(r) {
			return false
		}
		for k, v := range l {
			rv, ok := r[k]
			if !ok || !same(v, rv) {
				return false
			}
		}
		return true
	case []any:
		r, ok := right.([]any)
		if !ok || len(l) != len(r) {
			return false
		}
		for i := range l {
			if !same(l[i], r[i]) {
				return false
			}
		}
		return true
	default:
		return left == right
	}
}

func number(v any) (*big.Rat, bool) {
	var s string
	switch t := v.(type) {
	case json.Number:
		s = string(t)
	case int64:
		s = fmt.Sprint(t)
	case float64:
		s = fmt.Sprint(t)
	default:
		return nil, false
	}
	r, ok := new(big.Rat).SetString(s)
	return r, ok
}
