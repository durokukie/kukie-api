package chat

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/durokukie/kukie-api/internal/actionplan"
	"github.com/durokukie/kukie-api/internal/apperr"
	"github.com/durokukie/kukie-api/internal/jsonnul"
	"github.com/durokukie/kukie-api/internal/jsontime"
	"github.com/durokukie/kukie-api/internal/store"
	"github.com/durokukie/kukie-api/internal/team"
)

// 에이전트가 쓰는 내부 API 의 업무 규칙 (Kotlin StartRunService·UpdateRunService·InterruptChatService 등).

var (
	// ErrRunNotFound 는 Kotlin ChatErrorCode.RUN_NOT_FOUND 다. 코드는 NOT_FOUND 로 나간다.
	ErrRunNotFound      = apperr.New(http.StatusNotFound, "NOT_FOUND", "존재하지 않는 요청 기록입니다.")
	ErrRequestMismatch  = apperr.New(http.StatusConflict, "REQUEST_MISMATCH", "같은 requestId 로 다른 요청을 보냈습니다.")
	ErrPrivateSession   = apperr.New(http.StatusForbidden, "PRIVATE_SESSION", "Private 대화에서는 클러스터를 변경할 수 없습니다. 변경은 Shared 대화에서 해 주세요.")
	errApproverRequired = notTeamAdmin("승인·재개는 팀 관리자나 대화를 만든 사람만 할 수 있습니다.")
)

// activeRunIndex 는 대화 하나에 끝나지 않은 run 을 하나만 두는 유니크 인덱스다 (Flyway V8).
const activeRunIndex = "uk_chat_run_active"

// activeRunConflict 는 그 인덱스 위반을 409 ACTIVE_RUN_EXISTS 로 바꾼다. 다른 오류는 그대로.
func activeRunConflict(err error) error {
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "23505" && pg.ConstraintName == activeRunIndex {
		return ErrActiveRunExists
	}
	return err
}

// RunResponse 는 Kotlin RunResponse 다. 에이전트가 읽는 모양이라 JSON 칸을 그대로 내보낸다.
type RunResponse struct {
	ID              uuid.UUID          `json:"id"`
	ConversationID  uuid.UUID          `json:"conversationId"`
	RequestID       string             `json:"requestId"`
	Seq             int32              `json:"seq"`
	Kind            string             `json:"kind" enum:"chat,mode_change"`
	Mode            string             `json:"mode"`
	Status          string             `json:"status" enum:"running,awaiting_approval,recovery_required,completed,failed,interrupted"`
	InputText       *string            `json:"inputText"`
	ResponsePayload json.RawMessage    `json:"responsePayload"`
	AgentMessages   json.RawMessage    `json:"agentMessages"`
	UsageSummary    json.RawMessage    `json:"usageSummary"`
	StartedAt       jsontime.DateTime  `json:"startedAt"`
	FinishedAt      *jsontime.DateTime `json:"finishedAt"`
}

func runResponse(r store.TblChatRun) RunResponse {
	return RunResponse{
		ID: r.ID, ConversationID: r.SessionID, RequestID: r.RequestID, Seq: r.TurnNo, Kind: r.Kind, Mode: r.Mode,
		Status: r.Status, InputText: r.InputText, ResponsePayload: rawOrNil(r.ResponsePayload),
		AgentMessages: rawOrNil(r.AgentMessages), UsageSummary: rawOrNil(r.UsageSummary),
		StartedAt: jsontime.At(r.StartedAt), FinishedAt: jsontime.Ptr(r.FinishedAt),
	}
}

func runResponses(rs []store.TblChatRun) []RunResponse {
	out := make([]RunResponse, len(rs))
	for i, r := range rs {
		out[i] = runResponse(r)
	}
	return out
}

func rawOrNil(b []byte) json.RawMessage {
	if b == nil {
		return nil
	}
	return b
}

// StartRunInput 은 요청 시작이다 (Kotlin StartRunCommand).
type StartRunInput struct {
	ConversationID, UserID uuid.UUID
	RequestID, Kind, Mode  string
	InputText              *string
}

// StartRunResponse 는 Kotlin StartRunResponse 다. created 가 false 면 같은 requestId 의 이전 run 이다.
type StartRunResponse struct {
	Run     RunResponse `json:"run"`
	Created bool        `json:"created"`
}

// StartRun 은 사용자 요청 하나를 run 으로 남긴다. 같은 requestId 로 다시 오면(재시도) 이전 run 을 그대로 준다.
// 대화에 끝나지 않은 run 이 있으면 409 ACTIVE_RUN_EXISTS.
func (s *Service) StartRun(ctx context.Context, in StartRunInput) (StartRunResponse, error) {
	var out StartRunResponse
	err := pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{}, func(tx pgx.Tx) error {
		q := store.New(tx)
		a, err := readable(ctx, q, in.ConversationID, in.UserID, true)
		if err != nil {
			return err
		}
		existing, err := q.GetChatRunByRequest(ctx, store.GetChatRunByRequestParams{SessionID: a.session.ID, RequestID: in.RequestID})
		if err == nil {
			if existing.Kind != in.Kind || !sameText(existing.InputText, in.InputText) {
				return ErrRequestMismatch
			}
			out = StartRunResponse{Run: runResponse(existing), Created: false}
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		active, err := q.ExistsRunWithStatus(ctx, store.ExistsRunWithStatusParams{SessionID: a.session.ID, Statuses: activeStatuses})
		if err != nil {
			return err
		}
		if active {
			return ErrActiveRunExists
		}
		last, err := q.MaxTurnNo(ctx, a.session.ID)
		if err != nil {
			return err
		}
		now := s.now()
		userID := in.UserID
		run, err := q.CreateChatRun(ctx, store.CreateChatRunParams{
			ID: uuid.Must(uuid.NewV7()), SessionID: a.session.ID, RequestID: in.RequestID, TurnNo: last + 1,
			Kind: in.Kind, Mode: in.Mode, InputText: in.InputText, RequestedBy: &userID, StartedAt: now,
		})
		if err != nil {
			return activeRunConflict(err)
		}
		if err := q.TouchChatSession(ctx, store.TouchChatSessionParams{ID: a.session.ID, UpdatedAt: now}); err != nil {
			return err
		}
		out = StartRunResponse{Run: runResponse(run), Created: true}
		return nil
	})
	return out, err
}

func sameText(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// FindRunByRequest 는 대화 안에서 requestId 로 run 을 찾는다. 에이전트가 재시도 전에 이미 받은 요청인지 본다.
func (s *Service) FindRunByRequest(ctx context.Context, conversationID, userID uuid.UUID, requestID string) (RunResponse, error) {
	q := store.New(s.db)
	a, err := readable(ctx, q, conversationID, userID, false)
	if err != nil {
		return RunResponse{}, err
	}
	r, err := q.GetChatRunByRequest(ctx, store.GetChatRunByRequestParams{SessionID: a.session.ID, RequestID: requestID})
	if errors.Is(err, pgx.ErrNoRows) {
		return RunResponse{}, ErrRunNotFound
	}
	return runResponse(r), err
}

// UpdateRunInput 은 run 갱신이다 (Kotlin UpdateRunCommand). nil 인 칸은 바꾸지 않는다.
type UpdateRunInput struct {
	RunID               uuid.UUID
	Status              *string
	ResponsePayload     json.RawMessage
	AppendAgentMessages json.RawMessage
	UsageSummary        json.RawMessage
	// TitleFrom 이 있으면 대화가 아직 기본 제목일 때 첫 메시지로 제목을 짓는다. Title 은 모델이 지은 제목이다.
	TitleFrom, Title *string
}

// UpdateRunResponse 는 Kotlin UpdateRunResponse 다. run 이 끝나면 그때 닫은 계획을 함께 준다.
type UpdateRunResponse struct {
	Run         RunResponse               `json:"run"`
	ClosedPlans []actionplan.PlanResponse `json:"closedPlans"`
}

// UpdateRun 은 에이전트가 run 진행 상황(응답, 대화 메시지, 사용량, 상태)을 적는다.
// 끝난 상태로 바꾸면 열린 실행 계획을 닫는다. 교착을 막으려고 run 시작과 같은 방 → run 순서로 잠근다.
func (s *Service) UpdateRun(ctx context.Context, in UpdateRunInput) (UpdateRunResponse, error) {
	var out UpdateRunResponse
	err := pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{}, func(tx pgx.Tx) error {
		q := store.New(tx)
		var sess *store.TblChatSession
		if in.TitleFrom != nil {
			sessionID, err := q.GetChatRunSessionID(ctx, in.RunID)
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrRunNotFound
			}
			if err != nil {
				return err
			}
			row, err := q.LockChatSessionWithTeam(ctx, sessionID)
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			if err != nil {
				return err
			}
			sess = &row.TblChatSession
		}
		run, err := q.LockChatRun(ctx, in.RunID)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrRunNotFound
		}
		if err != nil {
			return err
		}
		now := s.now()
		if in.Status != nil || in.ResponsePayload != nil || in.AppendAgentMessages != nil || in.UsageSummary != nil {
			run, err = q.UpdateChatRun(ctx, store.UpdateChatRunParams{
				ID: run.ID, Status: in.Status, ResponsePayload: in.ResponsePayload,
				AppendAgentMessages: in.AppendAgentMessages, UsageSummary: in.UsageSummary, Now: now,
			})
			if err != nil {
				return activeRunConflict(err)
			}
		}
		closed := []store.TblActionPlan{}
		if in.Status != nil && !slices.Contains(activeStatuses, *in.Status) {
			if closed, err = actionplan.CloseOpen(ctx, q, run.ID, now); err != nil {
				return err
			}
		}
		if sess != nil {
			if err := s.nameFromFirstMessage(ctx, q, *sess, run, *in.TitleFrom, in.Title, now); err != nil {
				return err
			}
		}
		out = UpdateRunResponse{Run: runResponse(run), ClosedPlans: actionplan.Responses(closed)}
		return nil
	})
	return out, err
}

// nameFromFirstMessage 는 기본 제목인 대화에 첫 마디로 제목을 붙인다 (Kotlin UpdateRunService.nameFromFirstMessage).
// 이 run 이 첫 "제목이 될 만한" chat 메시지일 때만 짓는다.
func (s *Service) nameFromFirstMessage(ctx context.Context, q *store.Queries, sess store.TblChatSession,
	run store.TblChatRun, text string, suggested *string, now time.Time) error {
	if sess.Title != DefaultTitle || run.Kind != "chat" || !titleable(text) {
		return nil
	}
	others, err := q.ListOtherChatInputTexts(ctx, store.ListOtherChatInputTextsParams{SessionID: sess.ID, ID: run.ID})
	if err != nil {
		return err
	}
	for _, o := range others {
		if o != nil && titleable(*o) {
			return nil
		}
	}
	title := suggestedTitle(suggested)
	if title == "" {
		title = firstMessageTitle(text)
	}
	return q.RenameChatSessionFromFirstMessage(ctx, store.RenameChatSessionFromFirstMessageParams{
		ID: sess.ID, Title: title, UpdatedAt: now,
	})
}

// InterruptRunsResponse 는 Kotlin InterruptRunsResponse 다.
type InterruptRunsResponse struct {
	Runs        []RunResponse             `json:"runs"`
	ClosedPlans []actionplan.PlanResponse `json:"closedPlans"`
}

// Interrupt 는 대화의 끝나지 않은 run 을 모두 끊는다 (사용자가 멈춤을 눌렀을 때 에이전트가 부른다).
// 이미 오류 응답이 있는 run 은 그 오류를 남기고, 아니면 INTERRUPTED 오류를 적는다.
func (s *Service) Interrupt(ctx context.Context, conversationID uuid.UUID, message string) (InterruptRunsResponse, error) {
	var out InterruptRunsResponse
	err := pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{}, func(tx pgx.Tx) error {
		q := store.New(tx)
		exists, err := q.ExistsChatSession(ctx, conversationID)
		if err != nil {
			return err
		}
		if !exists {
			return ErrNotFound
		}
		locked, err := q.LockRunsBySessionAndStatus(ctx, store.LockRunsBySessionAndStatusParams{SessionID: conversationID, Statuses: activeStatuses})
		if err != nil {
			return err
		}
		runs, closed, err := s.interrupt(ctx, q, locked, message)
		if err != nil {
			return err
		}
		out = InterruptRunsResponse{Runs: runResponses(runs), ClosedPlans: actionplan.Responses(closed)}
		return nil
	})
	return out, err
}

// InterruptOrphaned 는 모든 대화의 running run 을 끊는다. 에이전트가 다시 뜰 때, 죽기 전에 돌던 요청을 정리하려고 부른다.
func (s *Service) InterruptOrphaned(ctx context.Context, message string) (int, error) {
	var n int
	err := pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{}, func(tx pgx.Tx) error {
		q := store.New(tx)
		locked, err := q.LockRunsByStatus(ctx, statusRunning)
		if err != nil {
			return err
		}
		runs, _, err := s.interrupt(ctx, q, locked, message)
		n = len(runs)
		return err
	})
	return n, err
}

func (s *Service) interrupt(ctx context.Context, q *store.Queries, locked []store.TblChatRun, message string) ([]store.TblChatRun, []store.TblActionPlan, error) {
	now := s.now()
	message = jsonnul.String(message)
	runs := make([]store.TblChatRun, 0, len(locked))
	closed := []store.TblActionPlan{}
	for _, r := range locked {
		updated, err := q.InterruptChatRun(ctx, store.InterruptChatRunParams{ID: r.ID, Message: message, Now: now})
		if err != nil {
			return nil, nil, err
		}
		plans, err := actionplan.CloseOpen(ctx, q, r.ID, now)
		if err != nil {
			return nil, nil, err
		}
		runs = append(runs, updated)
		closed = append(closed, plans...)
	}
	return runs, closed, nil
}

// 대화 맥락 (에이전트가 요청을 처리하기 전에 읽는다)

// ContextConversation 은 Kotlin ChatContextResponse.Chat 이다.
type ContextConversation struct {
	ID                 uuid.UUID       `json:"id"`
	ClusterID          uuid.UUID       `json:"clusterId"`
	TeamID             uuid.UUID       `json:"teamId"`
	UserID             uuid.UUID       `json:"userId"`
	Title              string          `json:"title"`
	Shared             bool            `json:"shared"`
	Context            string          `json:"context"`
	Namespace          string          `json:"namespace"`
	ClusterFingerprint string          `json:"clusterFingerprint"`
	RepoLinkState      json.RawMessage `json:"repoLinkState"`
}

// HistoryEntry 는 지난 run 하나의 에이전트 메시지다.
type HistoryEntry struct {
	RunID         uuid.UUID       `json:"runId"`
	AgentMessages json.RawMessage `json:"agentMessages"`
}

// ContextResponse 는 Kotlin ChatContextResponse 다.
type ContextResponse struct {
	UserID         uuid.UUID                 `json:"userId"`
	Conversation   ContextConversation       `json:"conversation"`
	ActiveRun      *RunResponse              `json:"activeRun"`
	ActiveRunPlans []actionplan.PlanResponse `json:"activeRunPlans"`
	History        []HistoryEntry            `json:"history"`
}

// Context 는 에이전트가 요청을 처리하기 전에 읽는 대화 맥락이다.
// purpose 가 approve 면 승인·재개할 수 있는 사람인지도 본다: private 대화는 안 되고, 팀 관리자나 만든 사람만.
func (s *Service) Context(ctx context.Context, conversationID, userID uuid.UUID, approve bool) (ContextResponse, error) {
	q := store.New(s.db)
	a, err := readable(ctx, q, conversationID, userID, false)
	if err != nil {
		return ContextResponse{}, err
	}
	if approve {
		if a.session.Visibility == visibilityPrivate {
			return ContextResponse{}, ErrPrivateSession
		}
		r, err := role(ctx, q, a.teamID, userID)
		if err != nil {
			return ContextResponse{}, err
		}
		if r == "" || (r != team.RoleAdmin && a.session.UserID != userID) {
			return ContextResponse{}, errApproverRequired
		}
	}
	out := ContextResponse{
		UserID: userID,
		Conversation: ContextConversation{
			ID: a.session.ID, ClusterID: a.session.ClusterID, TeamID: a.teamID, UserID: a.session.UserID,
			Title: a.session.Title, Shared: a.session.Visibility == visibilityShared, Context: a.session.ContextName,
			Namespace: a.session.Namespace, ClusterFingerprint: a.session.ClusterFingerprint,
			RepoLinkState: rawOrNil(a.session.RepoLinkState),
		},
		ActiveRunPlans: []actionplan.PlanResponse{},
	}
	active, err := q.GetFirstRunWithStatus(ctx, store.GetFirstRunWithStatusParams{SessionID: a.session.ID, Statuses: activeStatuses})
	switch {
	case err == nil:
		r := runResponse(active)
		out.ActiveRun = &r
		plans, err := q.ListActionPlansByRun(ctx, active.ID)
		if err != nil {
			return ContextResponse{}, err
		}
		out.ActiveRunPlans = actionplan.Responses(plans)
	case !errors.Is(err, pgx.ErrNoRows):
		return ContextResponse{}, err
	}
	history, err := q.ListHistory(ctx, a.session.ID)
	if err != nil {
		return ContextResponse{}, err
	}
	out.History = make([]HistoryEntry, len(history))
	for i, h := range history {
		out.History[i] = HistoryEntry{RunID: h.ID, AgentMessages: h.AgentMessages}
	}
	return out, nil
}

// 레포 연결 상태: 에이전트만 읽는 "마지막으로 본 GitOps 레포 연결 상태". 바뀐 때만 대화 기록에 메모를 넣으려고 비교한다.

// RepoLinkStateResponse 는 Kotlin RepoLinkStateResponse 다. 한 번도 저장하지 않았으면 state 가 null.
type RepoLinkStateResponse struct {
	State json.RawMessage `json:"state"`
}

// RepoLinkState 는 저장된 상태를 읽는다.
func (s *Service) RepoLinkState(ctx context.Context, conversationID uuid.UUID) (RepoLinkStateResponse, error) {
	state, err := store.New(s.db).GetRepoLinkState(ctx, conversationID)
	if errors.Is(err, pgx.ErrNoRows) {
		return RepoLinkStateResponse{}, ErrNotFound
	}
	return RepoLinkStateResponse{State: rawOrNil(state)}, err
}

// UpdateRepoLinkState 는 상태를 통째로 덮어쓴다.
func (s *Service) UpdateRepoLinkState(ctx context.Context, conversationID uuid.UUID, state json.RawMessage) (RepoLinkStateResponse, error) {
	n, err := store.New(s.db).UpdateRepoLinkState(ctx, store.UpdateRepoLinkStateParams{ID: conversationID, RepoLinkState: state})
	if err != nil {
		return RepoLinkStateResponse{}, err
	}
	if n == 0 {
		return RepoLinkStateResponse{}, ErrNotFound
	}
	return RepoLinkStateResponse{State: state}, nil
}
