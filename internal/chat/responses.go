package chat

import (
	"encoding/json"

	"github.com/google/uuid"

	"github.com/durokukie/kukie-api/internal/jsontime"
	"github.com/durokukie/kukie-api/internal/store"
)

// 대화 공개 범위 (tbl_chat_session.visibility, Kotlin ChatVisibility 이름 그대로)
const (
	visibilityPrivate = "PRIVATE"
	visibilityShared  = "SHARED"
)

// run 상태 (tbl_chat_run.status, Kotlin RunStatus.value)
const (
	statusRunning          = "running"
	statusAwaitingApproval = "awaiting_approval"
	statusRecoveryRequired = "recovery_required"
)

// activeStatuses 는 끝나지 않은 run 상태다. 대화 하나에 이 상태 run 은 하나뿐이다 (uk_chat_run_active).
var activeStatuses = []string{statusRunning, statusAwaitingApproval, statusRecoveryRequired}

// DefaultTitle 은 제목 없이 만든 대화의 제목이다.
const DefaultTitle = "새 대화"

// ConversationResponse 는 Kotlin ChatResponse 다.
type ConversationResponse struct {
	ID        uuid.UUID         `json:"id"`
	ClusterID uuid.UUID         `json:"clusterId"`
	Namespace string            `json:"namespace" doc:"대화가 쓰는 namespace. 만들 때 고른 값이고 바뀌지 않는다"`
	TeamID    uuid.UUID         `json:"teamId"`
	UserID    uuid.UUID         `json:"userId"`
	Title     string            `json:"title"`
	Shared    bool              `json:"shared"`
	Version   int32             `json:"version"`
	CreatedAt jsontime.DateTime `json:"createdAt"`
	UpdatedAt jsontime.DateTime `json:"updatedAt"`
	Running   bool              `json:"running" doc:"지금 에이전트가 답을 만들고 있는지 (status running 인 run 이 있다)"`
}

func conversation(s store.TblChatSession, teamID uuid.UUID, running bool) ConversationResponse {
	return ConversationResponse{
		ID: s.ID, ClusterID: s.ClusterID, Namespace: s.Namespace, TeamID: teamID, UserID: s.UserID, Title: s.Title,
		Shared: s.Visibility == visibilityShared, Version: s.Version,
		CreatedAt: jsontime.At(s.CreatedAt), UpdatedAt: jsontime.At(s.UpdatedAt), Running: running,
	}
}

// SessionResponse 는 에이전트 세션 정보다 (Kotlin SessionResponse).
type SessionResponse struct {
	Context   string   `json:"context" doc:"kubeconfig context 이름"`
	Namespace string   `json:"namespace"`
	Pending   []string `json:"pending" doc:"승인·재개를 기다리는 tool call id"`
}

func session(s store.TblChatSession, pending []string) SessionResponse {
	if pending == nil {
		pending = []string{}
	}
	return SessionResponse{Context: s.ContextName, Namespace: s.Namespace, Pending: pending}
}

// CreateConversationResponse 는 Kotlin CreateChatResponse 다.
type CreateConversationResponse struct {
	Conversation ConversationResponse `json:"conversation"`
	Session      SessionResponse      `json:"session"`
}

// ConversationDetailResponse 는 Kotlin ChatDetailResponse 다.
type ConversationDetailResponse struct {
	Conversation ConversationResponse `json:"conversation"`
	Session      SessionResponse      `json:"session"`
	Turns        []TurnResponse       `json:"turns"`
}

// TurnResponse 는 요청 기록(run) 하나다 (Kotlin TurnResponse).
// 응답이 오류(kind=error)면 payload 대신 error 에 담는다. error 에서는 kind 를 뺀다.
type TurnResponse struct {
	ID          uuid.UUID          `json:"id"`
	Seq         int32              `json:"seq"`
	Kind        string             `json:"kind" enum:"chat,mode_change"`
	Mode        string             `json:"mode"`
	Status      string             `json:"status" enum:"running,awaiting_approval,recovery_required,completed,failed,interrupted"`
	InputText   *string            `json:"inputText"`
	RequestedBy *uuid.UUID         `json:"requestedBy" doc:"요청한 사람. 이 기록을 남기기 전에 만든 run 은 null"`
	Payload     json.RawMessage    `json:"payload" doc:"에이전트 응답 (오류면 null)"`
	Error       json.RawMessage    `json:"error" doc:"오류 응답에서 kind 를 뺀 것 (오류가 아니면 null)"`
	StartedAt   jsontime.DateTime  `json:"startedAt"`
	FinishedAt  *jsontime.DateTime `json:"finishedAt"`
}

func turn(r store.ListTurnsRow) TurnResponse {
	t := TurnResponse{
		ID: r.ID, Seq: r.TurnNo, Kind: r.Kind, Mode: r.Mode, Status: r.Status, InputText: r.InputText,
		RequestedBy: r.RequestedBy, StartedAt: jsontime.At(r.StartedAt), FinishedAt: jsontime.Ptr(r.FinishedAt),
	}
	if r.ResponsePayload == nil {
		return t
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(r.ResponsePayload, &fields) == nil && string(fields["kind"]) == `"error"` {
		delete(fields, "kind")
		if b, err := json.Marshal(fields); err == nil {
			t.Error = b
			return t
		}
	}
	t.Payload = json.RawMessage(r.ResponsePayload)
	return t
}
