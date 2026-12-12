package actionplan

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/durokukie/kukie-api/internal/apperr"
	"github.com/durokukie/kukie-api/internal/store"
)

// errRunNotFound 는 chat.ErrRunNotFound 와 같은 오류다 (순환 import 를 피하려고 여기에도 둔다).
var errRunNotFound = apperr.New(http.StatusNotFound, "NOT_FOUND", "존재하지 않는 요청 기록입니다.")

// Service 는 에이전트가 계획을 만들고 상태를 바꾸는 일이다 (Kotlin actionplan/application).
type Service struct {
	db  *pgxpool.Pool
	now func() time.Time
}

// NewService 를 만든다.
func NewService(db *pgxpool.Pool) *Service {
	return &Service{db: db, now: func() time.Time { return time.Now().UTC() }}
}

// CreateInput 은 계획 만들기다 (Kotlin CreatePlanCommand).
type CreateInput struct {
	RunID                uuid.UUID
	ToolCallID, ToolName string
	Risk, RequestHash    string
	Payload              json.RawMessage // JSON 객체
}

// Create 는 DRAFT 계획을 만들고 표시용 code 를 붙인다. 같은 run 에 같은 toolCallId 가 있으면 그 계획을 준다(created=false).
func (s *Service) Create(ctx context.Context, in CreateInput) (PlanResponse, bool, error) {
	var (
		out     PlanResponse
		created bool
	)
	err := pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{}, func(tx pgx.Tx) error {
		q := store.New(tx)
		if _, err := q.LockChatRun(ctx, in.RunID); errors.Is(err, pgx.ErrNoRows) {
			return errRunNotFound
		} else if err != nil {
			return err
		}
		existing, err := q.GetActionPlanByToolCall(ctx, store.GetActionPlanByToolCallParams{RunID: in.RunID, ToolCallID: in.ToolCallID})
		if err == nil {
			out = Response(existing)
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		payload, err := decodeObject(in.Payload)
		if err != nil {
			return apperr.BadRequest
		}
		// 예행 결과·판단 가이드를 건너뛰지 못하게, 만들 때 함께 온 값은 비운다 (Kotlin 생성자).
		payload = cleanNul(payload)
		payload[keyDryRun] = nil
		payload[keyGuidance] = nil
		raw, err := encode(payload)
		if err != nil {
			return err
		}
		now := s.now()
		code, err := nextCode(ctx, q, now, in.ToolName)
		if err != nil {
			return err
		}
		row, err := q.CreateActionPlan(ctx, store.CreateActionPlanParams{
			ID: uuid.Must(uuid.NewV7()), Code: code, RunID: in.RunID, ToolCallID: in.ToolCallID, ToolName: in.ToolName,
			Risk: in.Risk, Payload: raw, RequestHash: in.RequestHash, CreatedAt: now,
		})
		if err != nil {
			return err
		}
		out, created = Response(row), true
		return nil
	})
	return out, created, err
}

// 표시용 code: ap-YYMMDD-HHMM-<tool>[-N] (UTC). 같은 분·같은 도구면 -2, -3 … 을 붙인다 (Kotlin ActionPlanCode).
var unsafeCodeChars = regexp.MustCompile(`[^\p{L}\p{Nl}\p{Mn}\p{Mc}\p{Me}\p{Nd}\p{Pc}\x{200C}\x{200D}-]+`)

func minutePrefix(at time.Time) string { return "ap-" + at.UTC().Format("060102-1504") }

func codeBase(at time.Time, tool string) string {
	part := strings.Trim(unsafeCodeChars.ReplaceAllString(tool, "-"), "-")
	if part == "" {
		part = "tool"
	}
	return minutePrefix(at) + "-" + part
}

func nextCode(ctx context.Context, q *store.Queries, now time.Time, tool string) (string, error) {
	if err := q.LockActionPlanCodes(ctx, minutePrefix(now)); err != nil {
		return "", err
	}
	base := codeBase(now, tool)
	taken, err := q.ListActionPlanCodesLike(ctx, base+"%")
	if err != nil {
		return "", err
	}
	if !slices.Contains(taken, base) {
		return base, nil
	}
	for n := 2; ; n++ {
		if c := base + "-" + strconv.Itoa(n); !slices.Contains(taken, c) {
			return c, nil
		}
	}
}

// RunPlans 는 run 의 계획 목록이다 (만든 순). toolCallID 를 주면 0~1개.
func (s *Service) RunPlans(ctx context.Context, runID uuid.UUID, toolCallID *string) ([]PlanResponse, error) {
	q := store.New(s.db)
	ok, err := q.ExistsChatRun(ctx, runID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errRunNotFound
	}
	if toolCallID != nil {
		p, err := q.GetActionPlanByToolCall(ctx, store.GetActionPlanByToolCallParams{RunID: runID, ToolCallID: *toolCallID})
		if errors.Is(err, pgx.ErrNoRows) {
			return []PlanResponse{}, nil
		}
		if err != nil {
			return nil, err
		}
		return []PlanResponse{Response(p)}, nil
	}
	plans, err := q.ListActionPlansByRun(ctx, runID)
	return Responses(plans), err
}

// Get 은 계획 하나다.
func (s *Service) Get(ctx context.Context, id uuid.UUID) (PlanResponse, error) {
	p, err := store.New(s.db).GetActionPlan(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return PlanResponse{}, ErrNotFound
	}
	return Response(p), err
}

// Transition 은 계획 하나를 잠그고 바꾼다. 바뀐 것이 있을 때만 쓴다 (Kotlin 처럼 같은 값이면 updated_at 도 그대로).
func (s *Service) transition(ctx context.Context, id uuid.UUID, change func(*plan) error) (PlanResponse, error) {
	var out PlanResponse
	err := pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{}, func(tx pgx.Tx) error {
		q := store.New(tx)
		row, err := q.LockActionPlan(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		p, err := load(row, s.now())
		if err != nil {
			return err
		}
		if err := change(p); err != nil {
			return err
		}
		if !p.changed {
			out = Response(row)
			return nil
		}
		params, err := p.params()
		if err != nil {
			return err
		}
		saved, err := q.SaveActionPlan(ctx, params)
		if err != nil {
			return err
		}
		out = Response(saved)
		return nil
	})
	return out, err
}

// RecordDryRun 은 예행 결과를 남긴다.
func (s *Service) RecordDryRun(ctx context.Context, id uuid.UUID, status, stdout, stderr string) (PlanResponse, error) {
	return s.transition(ctx, id, func(p *plan) error { return p.recordDryRun(status, stdout, stderr) })
}

// Offer 는 판단 가이드를 붙여 승인을 요청한다.
func (s *Service) Offer(ctx context.Context, id uuid.UUID, guidance string, pr *PullRequest) (PlanResponse, error) {
	return s.transition(ctx, id, func(p *plan) error { return p.offer(guidance, pr) })
}

// Decide 는 승인·거절이다. 승인에는 실행하려는 호출이 있어야 한다.
func (s *Service) Decide(ctx context.Context, id uuid.UUID, approved bool, userID uuid.UUID, call *Call) (PlanResponse, error) {
	return s.transition(ctx, id, func(p *plan) error {
		if approved {
			return p.approve(*call, userID)
		}
		return p.reject(userID)
	})
}

// Start 는 실행 시작이다.
func (s *Service) Start(ctx context.Context, id uuid.UUID) (PlanResponse, error) {
	return s.transition(ctx, id, (*plan).start)
}

// RecordResult 는 실행 결과다.
func (s *Service) RecordResult(ctx context.Context, id uuid.UUID, r Result) (PlanResponse, error) {
	return s.transition(ctx, id, func(p *plan) error { return p.recordResult(r) })
}

// RecordSyncResult 는 머지 뒤 지켜본 sync 결과다.
func (s *Service) RecordSyncResult(ctx context.Context, id uuid.UUID, sync map[string]any) (PlanResponse, error) {
	return s.transition(ctx, id, func(p *plan) error { return p.recordSyncResult(sync) })
}

// Fail 은 열린 계획을 사유와 함께 닫는다.
func (s *Service) Fail(ctx context.Context, id uuid.UUID, reason string) (PlanResponse, error) {
	return s.transition(ctx, id, func(p *plan) error { return p.fail(reason) })
}

// MarkStale 은 전제가 깨진 결정 전 계획을 닫는다.
func (s *Service) MarkStale(ctx context.Context, id uuid.UUID) (PlanResponse, error) {
	return s.transition(ctx, id, (*plan).markStale)
}

// MarkUnknown 은 결과를 모르는 채 끝난 실행을 닫는다.
func (s *Service) MarkUnknown(ctx context.Context, id uuid.UUID) (PlanResponse, error) {
	return s.transition(ctx, id, (*plan).markUnknown)
}

// UnsettledResponse 는 Kotlin UnsettledPlanResponse 다.
type UnsettledResponse struct {
	Plan      PlanResponse `json:"plan"`
	ClusterID uuid.UUID    `json:"clusterId"`
	RunActive bool         `json:"runActive" doc:"계획의 run 이 아직 진행 중인지"`
}

// Unsettled 는 그 도구의 끝나지 않은 계획이다. 에이전트가 다시 뜰 때 이어서 지켜볼 PR 길 계획을 찾는다.
func (s *Service) Unsettled(ctx context.Context, toolName string) ([]UnsettledResponse, error) {
	rows, err := store.New(s.db).ListUnsettledActionPlans(ctx, store.ListUnsettledActionPlansParams{ToolName: toolName, Watching: SyncWatching})
	if err != nil {
		return nil, err
	}
	out := make([]UnsettledResponse, len(rows))
	for i, r := range rows {
		out[i] = UnsettledResponse{Plan: Response(r.TblActionPlan), ClusterID: r.ClusterID, RunActive: r.RunActive}
	}
	return out, nil
}
