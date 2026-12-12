package actionplan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/durokukie/kukie-api/internal/jsontime"
	"github.com/durokukie/kukie-api/internal/store"
)

// 화면이 쓰는 /action-plans 목록·상세 (Kotlin GetActionPlansService·GetActionPlanService).

// SessionReader 는 사용자가 그 대화를 볼 수 있는지 본다 (chat.CanReadSession).
type SessionReader func(ctx context.Context, q *store.Queries, sessionID, userID uuid.UUID) (bool, error)

// SummaryResponse 는 Kotlin ActionPlanSummaryResponse 다 (대시보드 목록 한 줄).
type SummaryResponse struct {
	ID              uuid.UUID         `json:"id"`
	Code            string            `json:"code"`
	ClusterID       uuid.UUID         `json:"clusterId"`
	Title           string            `json:"title" doc:"intent, 없으면 도구 이름"`
	Status          string            `json:"status"`
	Running         bool              `json:"running" doc:"EXECUTING 인지"`
	Risk            string            `json:"risk" enum:"caution,destructive"`
	RequestedBy     uuid.UUID         `json:"requestedBy" doc:"대화를 만든 사람"`
	RequestedByName string            `json:"requestedByName"`
	UpdatedAt       jsontime.DateTime `json:"updatedAt"`
	Approvals       int64             `json:"approvals" doc:"같은 run 의 계획 수 (status 필터와 상관없이)"`
}

// title 은 intent(앞뒤 공백 지움), 비었으면 도구 이름이다 (Kotlin ActionPlan.title).
func title(payload map[string]any, tool string) string {
	if s, ok := payload["intent"].(string); ok {
		if t := strings.TrimSpace(s); t != "" {
			return t
		}
	}
	return tool
}

// List 는 내가 볼 수 있는 대화의 계획이다. 최근에 바뀐 것부터.
func (s *Service) List(ctx context.Context, userID uuid.UUID, clusterID *uuid.UUID, status *string) ([]SummaryResponse, error) {
	q := store.New(s.db)
	rows, err := q.ListActionPlansVisibleTo(ctx, store.ListActionPlansVisibleToParams{UserID: userID, ClusterID: clusterID, Status: status})
	if err != nil {
		return nil, err
	}
	out := make([]SummaryResponse, 0, len(rows))
	if len(rows) == 0 {
		return out, nil
	}
	runIDs := make([]uuid.UUID, 0, len(rows))
	seen := map[uuid.UUID]bool{}
	for _, r := range rows {
		if !seen[r.TblActionPlan.RunID] {
			seen[r.TblActionPlan.RunID] = true
			runIDs = append(runIDs, r.TblActionPlan.RunID)
		}
	}
	counts, err := q.CountActionPlansByRuns(ctx, runIDs)
	if err != nil {
		return nil, err
	}
	approvals := make(map[uuid.UUID]int64, len(counts))
	for _, c := range counts {
		approvals[c.RunID] = c.Plans
	}
	for _, r := range rows {
		p := r.TblActionPlan
		payload, _ := decodeObject(p.Payload)
		out = append(out, SummaryResponse{
			ID: p.ID, Code: p.Code, ClusterID: r.ClusterID, Title: title(payload, p.ToolName), Status: p.Status,
			Running: p.Status == StatusExecuting, Risk: p.Risk, RequestedBy: r.OwnerID, RequestedByName: r.OwnerName,
			UpdatedAt: jsontime.At(p.UpdatedAt), Approvals: approvals[p.RunID],
		})
	}
	return out, nil
}

// DetailResponse 는 Kotlin ActionPlanDetailResponse 다. payload 를 항목별로 꺼내 준다 (화면이 markdown 원문 대신 나눠 그린다).
type DetailResponse struct {
	ID               uuid.UUID          `json:"id"`
	Code             string             `json:"code"`
	RunID            uuid.UUID          `json:"runId"`
	Status           string             `json:"status"`
	Risk             string             `json:"risk" enum:"caution,destructive"`
	FailureReason    *string            `json:"failureReason"`
	Decision         json.RawMessage    `json:"decision"`
	ExecutionResult  json.RawMessage    `json:"executionResult"`
	AppliedAt        *jsontime.DateTime `json:"appliedAt"`
	CreatedAt        jsontime.DateTime  `json:"createdAt"`
	UpdatedAt        jsontime.DateTime  `json:"updatedAt"`
	Markdown         string             `json:"markdown" doc:"계획서 (YAML 머리 + Intent·효과)"`
	Title            string             `json:"title"`
	ToolName         string             `json:"toolName"`
	Command          []any              `json:"command"`
	Args             map[string]any     `json:"args"`
	Target           map[string]any     `json:"target"`
	Skill            *string            `json:"skill"`
	ExpectedEffects  []string           `json:"expectedEffects"`
	SideEffects      []string           `json:"sideEffects"`
	DryRunResult     map[string]any     `json:"dryRunResult"`
	DecisionGuidance *string            `json:"decisionGuidance"`
	Argocd           map[string]any     `json:"argocd" doc:"ArgoCD 가 관리하는 리소스면 에이전트가 붙인 경고. 아니면 null"`
	PullRequestNum   *int64             `json:"pullRequestNumber" doc:"GitOps 길일 때만"`
	PullRequestURL   *string            `json:"pullRequestUrl"`
	MergeCommit      *string            `json:"mergeCommit"`
	SyncResult       map[string]any     `json:"syncResult"`
	Gitops           map[string]any     `json:"gitops,omitempty" doc:"새 리소스 PR 계획일 때만 (new_resources·risk_warnings). diff 같은 다른 칸은 내주지 않는다"`
}

// Detail 은 계획 하나다. 그 계획의 대화를 볼 수 없으면 없는 것과 같게 404.
func (s *Service) Detail(ctx context.Context, id, userID uuid.UUID, canRead SessionReader) (DetailResponse, error) {
	q := store.New(s.db)
	p, err := q.GetActionPlan(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return DetailResponse{}, ErrNotFound
	}
	if err != nil {
		return DetailResponse{}, err
	}
	sessionID, err := q.GetChatSessionIDByRun(ctx, p.RunID)
	if errors.Is(err, pgx.ErrNoRows) {
		return DetailResponse{}, ErrNotFound
	}
	if err != nil {
		return DetailResponse{}, err
	}
	ok, err := canRead(ctx, q, sessionID, userID)
	if err != nil {
		return DetailResponse{}, err
	}
	if !ok {
		return DetailResponse{}, ErrNotFound
	}
	return detail(p)
}

func detail(p store.TblActionPlan) (DetailResponse, error) {
	payload, err := decodeObject(p.Payload)
	if err != nil {
		return DetailResponse{}, err
	}
	result, err := decodeObject(p.ExecutionResult)
	if err != nil {
		return DetailResponse{}, err
	}
	decision, err := decodeObject(p.Decision)
	if err != nil {
		return DetailResponse{}, err
	}
	md, err := markdown(p, payload, decision, result)
	if err != nil {
		return DetailResponse{}, err
	}
	command, _ := payload["command"].([]any)
	if command == nil {
		command = []any{}
	}
	d := DetailResponse{
		ID: p.ID, Code: p.Code, RunID: p.RunID, Status: p.Status, Risk: p.Risk, FailureReason: p.FailureReason,
		Decision: nullable(p.Decision), ExecutionResult: nullable(p.ExecutionResult), AppliedAt: jsontime.Ptr(p.AppliedAt),
		CreatedAt: jsontime.At(p.CreatedAt), UpdatedAt: jsontime.At(p.UpdatedAt), Markdown: md,
		Title: title(payload, p.ToolName), ToolName: p.ToolName, Command: command,
		Args: orEmpty(asMap(payload["args"])), Target: orEmpty(asMap(payload["target"])),
		Skill: nonBlank(payload["skill"]), ExpectedEffects: strs(payload["expected_effects"]), SideEffects: strs(payload["side_effects"]),
		DryRunResult: asMap(payload[keyDryRun]), DecisionGuidance: nonBlank(payload[keyGuidance]), Argocd: asMap(payload["argocd"]),
		Gitops: gitops(payload["gitops"]),
	}
	if pr := asMap(payload[keyPullRequest]); pr != nil {
		if n, ok := pr["number"].(json.Number); ok {
			if v, err := n.Int64(); err == nil {
				d.PullRequestNum = &v
			} else if f, err := n.Float64(); err == nil {
				v := int64(f)
				d.PullRequestNum = &v
			}
		}
		d.PullRequestURL = nonBlank(pr["url"])
	}
	if result != nil {
		d.MergeCommit = nonBlank(result[keyMergeCommit])
		d.SyncResult = asMap(result[keySyncResult])
	}
	return d, nil
}

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func orEmpty(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}

// nonBlank 는 비지 않은 문자열이다 (Kotlin `as? String` + ifBlank { null }).
func nonBlank(v any) *string {
	if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
		return &s
	}
	return nil
}

// strs 는 목록의 null 아닌 값을 글자로 바꾼다 (Kotlin mapNotNull { it?.toString() }).
func strs(v any) []string {
	list, _ := v.([]any)
	out := make([]string, 0, len(list))
	for _, item := range list {
		switch t := item.(type) {
		case nil:
		case string:
			out = append(out, t)
		default:
			out = append(out, fmt.Sprint(t))
		}
	}
	return out
}

var (
	newResourceKeys = []string{"api_version", "kind", "name", "namespace", "file"}
	riskWarningKeys = []string{"code", "risk", "suggestion", "text"}
	locationKeys    = []string{"file", "resource", "field", "value"}
)

// gitops 는 payload.gitops 중 화면에 보일 칸(new_resources·risk_warnings)만 고른다. diff·원문 YAML 같은 다른 칸은
// 비밀 값이 섞일 수 있어 내주지 않는다. 고를 것이 없으면 nil (JSON 에서 칸이 빠진다).
func gitops(v any) map[string]any {
	g := asMap(v)
	if g == nil {
		return nil
	}
	shown := map[string]any{}
	if list, ok := g["new_resources"].([]any); ok {
		out := []any{}
		for _, item := range list {
			if m := picked(item, newResourceKeys); m != nil {
				out = append(out, m)
			}
		}
		shown["new_resources"] = out
	}
	if list, ok := g["risk_warnings"].([]any); ok {
		out := []any{}
		for _, item := range list {
			if m := picked(item, riskWarningKeys); m != nil {
				var loc any
				if l := picked(item.(map[string]any)["location"], locationKeys); l != nil {
					loc = l
				}
				m["location"] = loc
				out = append(out, m)
			}
		}
		shown["risk_warnings"] = out
	}
	if len(shown) == 0 {
		return nil
	}
	return shown
}

// picked 는 객체에서 keys 중 있는 칸만 고른다 (값이 null 이어도 칸이 있으면 넣는다). 객체가 아니면 nil.
func picked(v any, keys []string) map[string]any {
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	out := map[string]any{}
	for _, k := range keys {
		if item, ok := m[k]; ok {
			out[k] = item
		}
	}
	return out
}
