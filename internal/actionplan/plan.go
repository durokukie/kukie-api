// Package actionplan 은 에이전트가 클러스터를 바꾸기 전에 세우는 실행 계획이다 (Kotlin actionplan).
//
// 옮긴 것: 응답 모양(PlanResponse), run 이 끝날 때 열린 계획을 닫는 규칙,
// 에이전트의 /internal/runs/{runId}/plans·/internal/plans/* (만들기·예행·제안·승인·실행·결과·sync·닫기).
// 아직: 화면의 /action-plans 목록·상세.
package actionplan

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"

	"github.com/durokukie/kukie-api/internal/jsontime"
	"github.com/durokukie/kukie-api/internal/store"
)

// PlanResponse 는 Kotlin PlanResponse 다. 에이전트가 읽는 모양이라 payload 등 JSON 칸을 그대로 내보낸다.
type PlanResponse struct {
	ID              uuid.UUID          `json:"id"`
	Code            string             `json:"code"`
	RunID           uuid.UUID          `json:"runId"`
	ToolCallID      string             `json:"toolCallId"`
	ToolName        string             `json:"toolName"`
	Status          string             `json:"status" enum:"DRAFT,WAITING_APPROVAL,APPROVED,EXECUTING,APPLIED,EFFECT_VERIFIED,REJECTED,EXPIRED,STALE,FAILED,UNKNOWN"`
	Risk            string             `json:"risk" enum:"caution,destructive"`
	Payload         json.RawMessage    `json:"payload"`
	RequestHash     string             `json:"requestHash"`
	Decision        json.RawMessage    `json:"decision"`
	ExecutionResult json.RawMessage    `json:"executionResult"`
	FailureReason   *string            `json:"failureReason"`
	AppliedAt       *jsontime.DateTime `json:"appliedAt"`
	CreatedAt       jsontime.DateTime  `json:"createdAt"`
	UpdatedAt       jsontime.DateTime  `json:"updatedAt"`
}

// Response 는 DB 행을 응답으로 바꾼다.
func Response(p store.TblActionPlan) PlanResponse {
	return PlanResponse{
		ID: p.ID, Code: p.Code, RunID: p.RunID, ToolCallID: p.ToolCallID, ToolName: p.ToolName, Status: p.Status,
		Risk: p.Risk, Payload: p.Payload, RequestHash: p.RequestHash, Decision: nullable(p.Decision),
		ExecutionResult: nullable(p.ExecutionResult), FailureReason: p.FailureReason, AppliedAt: jsontime.Ptr(p.AppliedAt),
		CreatedAt: jsontime.At(p.CreatedAt), UpdatedAt: jsontime.At(p.UpdatedAt),
	}
}

// Responses 는 여러 행을 바꾼다. 없으면 빈 배열이다 (null 아님).
func Responses(ps []store.TblActionPlan) []PlanResponse {
	out := make([]PlanResponse, len(ps))
	for i, p := range ps {
		out[i] = Response(p)
	}
	return out
}

// nullable: 빈 바이트(DB null)는 JSON null 로 내보낸다.
func nullable(b []byte) json.RawMessage {
	if b == nil {
		return nil
	}
	return b
}

// CloseOpen 은 run 이 끝날 때 그 run 의 열린 계획(DRAFT·WAITING_APPROVAL·APPROVED·EXECUTING)을 닫는다
// (Kotlin closeOpenPlans). 승인했는데 결과가 없으면 UNKNOWN, 아니면 EXPIRED. id 순서로 잠그고 닫은 것을 준다.
// 호출하는 쪽의 트랜잭션 안에서 쓴다.
func CloseOpen(ctx context.Context, q *store.Queries, runID uuid.UUID, now time.Time) ([]store.TblActionPlan, error) {
	ids, err := q.LockOpenActionPlanIDsByRun(ctx, runID)
	if err != nil {
		return nil, err
	}
	closed := make([]store.TblActionPlan, 0, len(ids))
	for _, id := range ids {
		p, err := q.CloseActionPlan(ctx, store.CloseActionPlanParams{ID: id, UpdatedAt: now})
		if err != nil {
			return nil, err
		}
		closed = append(closed, p)
	}
	return closed, nil
}
