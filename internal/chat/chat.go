// Package chat 은 대화(채팅 방)와 그 요청 기록(run)이다.
//
// 옮긴 것: 화면이 쓰는 /conversations 만들기·목록·상세·이름 바꾸기·삭제 (Kotlin ChatController),
// 에이전트가 쓰는 /internal/conversations·/internal/runs (Kotlin InternalChatController·InternalRunController).
// 작업 기록 /conversations/{id}/worklog(JSON·Markdown)도 옮겼다.
package chat

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/durokukie/kukie-api/internal/cluster"
	"github.com/durokukie/kukie-api/internal/store"
	"github.com/durokukie/kukie-api/internal/team"
)

// Service 는 대화 업무 규칙이다. 바꾸는 일은 트랜잭션 하나 안에서 한다.
type Service struct {
	db  *pgxpool.Pool
	now func() time.Time
}

// NewService 를 만든다.
func NewService(db *pgxpool.Pool) *Service {
	return &Service{db: db, now: func() time.Time { return time.Now().UTC() }}
}

// access 는 볼 수 있다고 확인한 대화와 그 팀이다 (Kotlin ChatAccess).
type access struct {
	session store.TblChatSession
	teamID  uuid.UUID
}

// canRead 는 Kotlin ChatPermission.canRead 다. private 은 만든 사람만, shared 는 그 팀 멤버만 본다.
// ListChatSessionsVisibleTo 쿼리의 조건과 같아야 한다.
func canRead(ctx context.Context, q *store.Queries, s store.TblChatSession, teamID, userID uuid.UUID) (bool, error) {
	if s.Visibility == visibilityPrivate {
		return s.UserID == userID, nil
	}
	return q.ExistsMembership(ctx, store.ExistsMembershipParams{TeamID: teamID, UserID: userID})
}

// readable 은 대화를 읽고 볼 수 있는지 본다. 못 보는 대화는 없는 것과 같게 404 다.
// lock 이면 행을 잠근다 (트랜잭션 안에서만).
func readable(ctx context.Context, q *store.Queries, id, userID uuid.UUID, lock bool) (access, error) {
	var (
		s      store.TblChatSession
		teamID uuid.UUID
		err    error
	)
	if lock {
		var row store.LockChatSessionWithTeamRow
		row, err = q.LockChatSessionWithTeam(ctx, id)
		s, teamID = row.TblChatSession, row.TeamID
	} else {
		var row store.GetChatSessionWithTeamRow
		row, err = q.GetChatSessionWithTeam(ctx, id)
		s, teamID = row.TblChatSession, row.TeamID
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return access{}, ErrNotFound
	}
	if err != nil {
		return access{}, err
	}
	ok, err := canRead(ctx, q, s, teamID, userID)
	if err != nil {
		return access{}, err
	}
	if !ok {
		return access{}, ErrNotFound
	}
	return access{session: s, teamID: teamID}, nil
}

// role 은 그 팀에서의 역할이다. 멤버가 아니면 "".
func role(ctx context.Context, q *store.Queries, teamID, userID uuid.UUID) (team.Role, error) {
	r, err := team.RequireMember(ctx, q, teamID, userID)
	if errors.Is(err, team.ErrNotTeamMember) {
		return "", nil
	}
	return r, err
}

// requireRenamable: private 은 볼 수 있으면(= 만든 사람) 바꾼다. shared 는 팀 관리자나 만든 사람만.
// 팀에서 나간 방 주인을 막으려고 주인인지보다 멤버인지를 먼저 본다.
func requireRenamable(ctx context.Context, q *store.Queries, a access, userID uuid.UUID) error {
	if a.session.Visibility == visibilityPrivate {
		return nil
	}
	r, err := role(ctx, q, a.teamID, userID)
	if err != nil {
		return err
	}
	if r == "" || (r != team.RoleAdmin && a.session.UserID != userID) {
		return errRenamerRequired
	}
	return nil
}

// requireDeletable: private 대화는 만든 사람이, shared 대화는 팀 관리자가 지운다.
func requireDeletable(ctx context.Context, q *store.Queries, a access, userID uuid.UUID) error {
	if a.session.Visibility == visibilityPrivate {
		return nil
	}
	r, err := role(ctx, q, a.teamID, userID)
	if err != nil {
		return err
	}
	if r != team.RoleAdmin {
		return errDeleterRequired
	}
	return nil
}

// CreateInput 은 대화 만들기 요청이다 (Kotlin CreateChatCommand). handler 가 문자열을 이미 다듬었다.
type CreateInput struct {
	UserID    uuid.UUID
	ClusterID *uuid.UUID
	TeamID    *uuid.UUID
	Title     string  // 비었으면 DefaultTitle
	Shared    bool    // 기본은 private
	Namespace *string // 없으면 클러스터에 등록한 namespace
}

// Create 는 대화를 만든다. 클러스터를 볼 수 있는 사람(그 팀 멤버)이면 누구나 만든다.
// 대화의 팀은 클러스터가 정한다. teamId 를 함께 보내면 클러스터의 팀과 같아야 한다.
func (s *Service) Create(ctx context.Context, in CreateInput) (CreateConversationResponse, error) {
	if in.ClusterID == nil {
		return CreateConversationResponse{}, ErrClusterRequired
	}
	q := store.New(s.db)
	c, err := cluster.Readable(ctx, q, *in.ClusterID, in.UserID)
	if err != nil {
		return CreateConversationResponse{}, err
	}
	if in.TeamID != nil && *in.TeamID != c.TeamID {
		return CreateConversationResponse{}, ErrClusterTeamMismatch
	}
	namespace, err := namespaceOf(c, in.Namespace)
	if err != nil {
		return CreateConversationResponse{}, err
	}
	title := in.Title
	if title == "" {
		title = DefaultTitle
	}
	visibility := visibilityPrivate
	if in.Shared {
		visibility = visibilityShared
	}
	row, err := q.CreateChatSession(ctx, store.CreateChatSessionParams{
		ID: uuid.Must(uuid.NewV7()), UserID: in.UserID, ClusterID: c.ID, Title: title, ContextName: c.ContextName,
		Namespace: namespace, ClusterFingerprint: c.Fingerprint, Visibility: visibility, CreatedAt: s.now(),
	})
	if err != nil {
		return CreateConversationResponse{}, err
	}
	return CreateConversationResponse{Conversation: conversation(row, c.TeamID, false), Session: session(row, nil)}, nil
}

// namespaceOf 는 대화가 쓸 namespace 다 (Kotlin CreateChatService.namespaceOf, DURO-228).
// 비우면 등록한 namespace 다. limited 로 연결한 EKS 는 Kukie 권한이 등록한 namespace 에만 있어 그 하나만 받는다.
// full·kubeconfig 클러스터는 이름 꼴만 본다. 있는지는 화면이 목록으로 고르게 하고, 없으면 kubectl 이 알린다.
func namespaceOf(c store.TblCluster, requested *string) (string, error) {
	if requested == nil || *requested == c.DefaultNamespace {
		return c.DefaultNamespace, nil
	}
	if !cluster.NamespaceAllowed(*requested) {
		return "", cluster.ErrInvalidNamespace
	}
	if c.Provider == "EKS" && c.AccessLevel != nil && *c.AccessLevel == "limited" {
		return "", ErrNamespaceNotAllowed
	}
	return *requested, nil
}

// List 는 내가 볼 수 있는 대화 목록이다. 최근에 바뀐 것부터. clusterID 를 주면 그 클러스터 것만.
func (s *Service) List(ctx context.Context, userID uuid.UUID, clusterID *uuid.UUID) ([]ConversationResponse, error) {
	q := store.New(s.db)
	rows, err := q.ListChatSessionsVisibleTo(ctx, store.ListChatSessionsVisibleToParams{UserID: userID, ClusterID: clusterID})
	if err != nil {
		return nil, err
	}
	out := make([]ConversationResponse, 0, len(rows))
	if len(rows) == 0 {
		return out, nil
	}
	ids := make([]uuid.UUID, len(rows))
	for i, r := range rows {
		ids[i] = r.TblChatSession.ID
	}
	running, err := q.ListSessionIDsWithRunStatus(ctx, store.ListSessionIDsWithRunStatusParams{SessionIds: ids, Status: statusRunning})
	if err != nil {
		return nil, err
	}
	isRunning := make(map[uuid.UUID]bool, len(running))
	for _, id := range running {
		isRunning[id] = true
	}
	for _, r := range rows {
		out = append(out, conversation(r.TblChatSession, r.TeamID, isRunning[r.TblChatSession.ID]))
	}
	return out, nil
}

// pendingPlanStatuses 는 화면이 승인·재개를 기다린다고 보여 줄 실행 계획 상태다 (Kotlin GetChatService.PENDING_PLAN).
var pendingPlanStatuses = []string{"WAITING_APPROVAL", "APPROVED", "REJECTED", "EXECUTING"}

// Get 은 대화 하나와 그 요청 기록 전부다.
// 끝나지 않은 run 이 승인·복구를 기다리면 그 run 의 대기 중 실행 계획(tool call id)을 session.pending 에 담는다.
func (s *Service) Get(ctx context.Context, id, userID uuid.UUID) (ConversationDetailResponse, error) {
	q := store.New(s.db)
	a, err := readable(ctx, q, id, userID, false)
	if err != nil {
		return ConversationDetailResponse{}, err
	}
	rows, err := q.ListTurns(ctx, a.session.ID)
	if err != nil {
		return ConversationDetailResponse{}, err
	}
	turns := make([]TurnResponse, len(rows))
	var active *store.ListTurnsRow
	for i := range rows {
		turns[i] = turn(rows[i])
		if active == nil && slices.Contains(activeStatuses, rows[i].Status) {
			active = &rows[i]
		}
	}
	var pending []string
	if active != nil && (active.Status == statusAwaitingApproval || active.Status == statusRecoveryRequired) {
		pending, err = q.ListToolCallIDsByRunAndStatus(ctx, store.ListToolCallIDsByRunAndStatusParams{
			RunID: active.ID, Statuses: pendingPlanStatuses,
		})
		if err != nil {
			return ConversationDetailResponse{}, err
		}
	}
	running := active != nil && active.Status == statusRunning
	return ConversationDetailResponse{
		Conversation: conversation(a.session, a.teamID, running),
		Session:      session(a.session, pending),
		Turns:        turns,
	}, nil
}

// Rename 은 제목을 바꾼다. 목록 순서가 바뀌지 않게 updated_at 은 그대로 둔다.
func (s *Service) Rename(ctx context.Context, id, userID uuid.UUID, title string) (ConversationResponse, error) {
	var out ConversationResponse
	err := pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{}, func(tx pgx.Tx) error {
		q := store.New(tx)
		a, err := readable(ctx, q, id, userID, true)
		if err != nil {
			return err
		}
		if err := requireRenamable(ctx, q, a, userID); err != nil {
			return err
		}
		renamed, err := q.RenameChatSession(ctx, store.RenameChatSessionParams{ID: a.session.ID, Title: title})
		if err != nil {
			return err
		}
		running, err := q.ExistsRunWithStatus(ctx, store.ExistsRunWithStatusParams{SessionID: a.session.ID, Statuses: []string{statusRunning}})
		if err != nil {
			return err
		}
		out = conversation(renamed, a.teamID, running)
		return nil
	})
	return out, err
}

// Delete 는 대화와 그 요청 기록·실행 계획을 지운다. 끝나지 않은 요청이 있으면 409 ACTIVE_RUN_EXISTS.
// 요청 시작·갱신과 같은 순서(방 → run → 계획)로 방부터 잠가 그 사이 새 요청이 끼지 못하게 한다.
func (s *Service) Delete(ctx context.Context, id, userID uuid.UUID) error {
	return pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{}, func(tx pgx.Tx) error {
		q := store.New(tx)
		a, err := readable(ctx, q, id, userID, true)
		if err != nil {
			return err
		}
		if err := requireDeletable(ctx, q, a, userID); err != nil {
			return err
		}
		active, err := q.ExistsRunWithStatus(ctx, store.ExistsRunWithStatusParams{SessionID: a.session.ID, Statuses: activeStatuses})
		if err != nil {
			return err
		}
		if active {
			return ErrActiveRunExists
		}
		if err := q.DeleteActionPlansBySession(ctx, a.session.ID); err != nil {
			return err
		}
		if err := q.DeleteChatRunsBySession(ctx, a.session.ID); err != nil {
			return err
		}
		return q.DeleteChatSession(ctx, a.session.ID)
	})
}

// CanReadSession 은 그 대화를 볼 수 있는지 본다. 없는 대화면 false.
// 다른 도메인(실행 계획 상세)이 같은 읽기 규칙을 쓰게 내보낸다. actionplan 이 chat 을 import 하면 순환이라 app 이 넘겨준다.
func CanReadSession(ctx context.Context, q *store.Queries, sessionID, userID uuid.UUID) (bool, error) {
	row, err := q.GetChatSessionWithTeam(ctx, sessionID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return canRead(ctx, q, row.TblChatSession, row.TeamID, userID)
}
