// Package report 는 대화 보고서와 클러스터 주간 보고서다 (Kotlin report).
//
// 보고서는 만들자마자 GENERATING 으로 저장하고 응답한다. 본문(Markdown)은 뒤에서 만든다(Generator): 작업 기록을 모으고,
// AI 로 정리하고(설정했으면), 주간 보고서는 클러스터 운영 지표를 붙인 뒤 READY 로 바꾼다.
// 스케줄러는 매분 회차가 된 팀의 주간 보고서를 만들고, 멈춘 보고서를 다시 만든다.
//
// 옮긴 것: /conversations/{id}/reports, /clusters/{id}/weekly-reports, /reports/**, 생성·Markdown·스케줄러·알림.
// AI 정리는 outline 패키지(오픈소스 모델 → Claude 또는 OpenAI)가 한다. 키가 다 없으면 기본형이다.
// 주간 보고서의 운영 지표는 PrometheusReader 가 고객 클러스터의 Prometheus 를 API 서버 프록시로 읽는다 (EKS·OKE 는 그때 만든 토큰으로).
package report

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	goredis "github.com/redis/go-redis/v9"

	"github.com/durokukie/kukie-api/internal/apperr"
	"github.com/durokukie/kukie-api/internal/chat"
	"github.com/durokukie/kukie-api/internal/cluster"
	"github.com/durokukie/kukie-api/internal/jsonnul"
	"github.com/durokukie/kukie-api/internal/jsontime"
	"github.com/durokukie/kukie-api/internal/store"
	"github.com/durokukie/kukie-api/internal/team"
)

// Kotlin ReportErrorCode
var (
	ErrNotFound = apperr.New(http.StatusNotFound, "REPORT_NOT_FOUND", "존재하지 않는 보고서입니다.")
	ErrNotReady = apperr.New(http.StatusConflict, "REPORT_NOT_READY", "아직 만들고 있는 보고서입니다.")
	ErrChanged  = apperr.New(http.StatusConflict, "REPORT_CHANGED", "다른 사람이 먼저 고친 보고서입니다. 새로 불러온 뒤 다시 고쳐 주세요.")
	ErrTooMany  = apperr.New(http.StatusTooManyRequests, "REPORT_TOO_MANY", "보고서는 한 시간에 30개까지 만들 수 있습니다. 잠시 뒤 다시 시도해 주세요.")

	errDeleterRequired = apperr.New(team.ErrNotTeamAdmin.Status, team.ErrNotTeamAdmin.Code, "보고서는 만든 사람이나 팀 관리자만 지울 수 있습니다.")
)

// 종류·상태 (DB 에는 이름 그대로)
const (
	KindConversation = "CONVERSATION"
	KindWeekly       = "WEEKLY"
	statusGenerating = "GENERATING"
	statusReady      = "READY"
)

const (
	hourlyLimit = 30
	// stalledAfter 는 GENERATING 이 이만큼 바뀌지 않으면 멈춘 것으로 보고 다시 만든다.
	stalledAfter = 10 * time.Minute
	// giveUpAfter 는 만든 지 이만큼 지난 것은 다시 해도 같은 이유로 실패한다고 보고 넘기지 않는다.
	giveUpAfter = 24 * time.Hour
	titleLimit  = 200
)

// Response 는 Kotlin ReportResponse 다.
type Response struct {
	ID             uuid.UUID          `json:"id"`
	Kind           string             `json:"kind" enum:"CONVERSATION,WEEKLY"`
	ClusterID      uuid.UUID          `json:"clusterId"`
	ConversationID *uuid.UUID         `json:"conversationId"`
	OwnerID        *uuid.UUID         `json:"ownerId" doc:"자동으로 만든 주간 보고서는 null"`
	Shared         bool               `json:"shared"`
	Title          string             `json:"title"`
	Status         string             `json:"status" enum:"GENERATING,READY"`
	Content        *string            `json:"content" doc:"Markdown. 만드는 중(GENERATING)이면 null"`
	PeriodStart    *jsontime.DateTime `json:"periodStart"`
	PeriodEnd      *jsontime.DateTime `json:"periodEnd"`
	ThroughTurn    *int32             `json:"throughTurn" doc:"대화 보고서를 만들 때 끝나 있던 마지막 턴 번호. 진행 중이던 턴은 세지 않는다"`
	AIRefined      bool               `json:"aiRefined" doc:"false 면 AI 정리 없이 변경만 담은 기본형이다"`
	TimeZone       string             `json:"timeZone"`
	Version        int32              `json:"version"`
	EditedBy       *uuid.UUID         `json:"editedBy"`
	EditedAt       *jsontime.DateTime `json:"editedAt"`
	CreatedAt      jsontime.DateTime  `json:"createdAt"`
	UpdatedAt      jsontime.DateTime  `json:"updatedAt"`
}

func response(r store.TblReport) Response {
	return Response{
		ID: r.ID, Kind: r.Kind, ClusterID: r.ClusterID, ConversationID: r.ConversationID, OwnerID: r.OwnerID, Shared: r.Shared,
		Title: r.Title, Status: r.Status, Content: r.Content, PeriodStart: jsontime.Ptr(r.PeriodStart), PeriodEnd: jsontime.Ptr(r.PeriodEnd),
		ThroughTurn: r.ThroughTurn, AIRefined: r.AiRefined, TimeZone: r.TimeZone, Version: r.Version, EditedBy: r.EditedBy,
		EditedAt: jsontime.Ptr(r.EditedAt), CreatedAt: jsontime.At(r.CreatedAt), UpdatedAt: jsontime.At(r.UpdatedAt),
	}
}

// Summary 는 Kotlin ReportSummaryResponse 다 (목록용, 본문 없음).
type Summary struct {
	ID             uuid.UUID          `json:"id"`
	Kind           string             `json:"kind" enum:"CONVERSATION,WEEKLY"`
	ClusterID      uuid.UUID          `json:"clusterId"`
	ConversationID *uuid.UUID         `json:"conversationId"`
	OwnerID        *uuid.UUID         `json:"ownerId"`
	Shared         bool               `json:"shared"`
	Title          string             `json:"title"`
	Status         string             `json:"status" enum:"GENERATING,READY"`
	PeriodStart    *jsontime.DateTime `json:"periodStart"`
	PeriodEnd      *jsontime.DateTime `json:"periodEnd"`
	AIRefined      bool               `json:"aiRefined"`
	Version        int32              `json:"version"`
	CreatedAt      jsontime.DateTime  `json:"createdAt"`
	UpdatedAt      jsontime.DateTime  `json:"updatedAt"`
}

// Service 는 보고서 API 의 업무 규칙이다.
type Service struct {
	db        *pgxpool.Pool
	rdb       goredis.Cmdable
	generator *Generator
	now       func() time.Time
}

// NewService 를 만든다.
func NewService(db *pgxpool.Pool, rdb goredis.Cmdable, generator *Generator) *Service {
	return &Service{db: db, rdb: rdb, generator: generator, now: func() time.Time { return time.Now().UTC() }}
}

// rateScript 는 Kotlin RedisHostingAgentRateLimit 과 같은 고정 창 세기다. 첫 요청이 창을 열고, 셈과 만료를 한 번에 한다.
var rateScript = goredis.NewScript(`local count = redis.call('INCR', KEYS[1])
if count == 1 or redis.call('TTL', KEYS[1]) < 0 then redis.call('EXPIRE', KEYS[1], tonumber(ARGV[1])) end
return count`)

// consumeQuota 는 한 사람이 한 시간에 직접 만드는 보고서 수를 막는다 (보고서마다 AI 를 부르므로). 자동 주간 보고서는 세지 않는다.
func (s *Service) consumeQuota(ctx context.Context, userID uuid.UUID) error {
	n, err := rateScript.Run(ctx, s.rdb, []string{"hosting:agent:rate:report:" + userID.String()}, 3600).Int64()
	if err != nil {
		return err
	}
	if n > hourlyLimit {
		return ErrTooMany
	}
	return nil
}

// teamOf 는 보고서 클러스터의 팀이다.
func teamOf(ctx context.Context, q *store.Queries, r store.TblReport) (uuid.UUID, error) {
	c, err := q.GetCluster(ctx, r.ClusterID)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, cluster.ErrNotFound
	}
	return c.TeamID, err
}

// readable 은 Kotlin ReportPermission.requireReadable 이다 (ListReportsVisibleTo 와 같은 규칙).
// 공유 보고서는 그 팀 멤버가, 개인 보고서는 만든 사람이 본다. 못 보면 404.
func readable(ctx context.Context, q *store.Queries, r store.TblReport, userID uuid.UUID) error {
	if !r.Shared {
		if r.OwnerID == nil || *r.OwnerID != userID {
			return ErrNotFound
		}
		return nil
	}
	teamID, err := teamOf(ctx, q, r)
	if err != nil {
		return err
	}
	ok, err := q.ExistsMembership(ctx, store.ExistsMembershipParams{TeamID: teamID, UserID: userID})
	if err != nil {
		return err
	}
	if !ok {
		return ErrNotFound
	}
	return nil
}

func get(ctx context.Context, q *store.Queries, id uuid.UUID, lock bool) (store.TblReport, error) {
	var (
		r   store.TblReport
		err error
	)
	if lock {
		r, err = q.LockReport(ctx, id)
	} else {
		r, err = q.GetReport(ctx, id)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return r, ErrNotFound
	}
	return r, err
}

// teamZone 은 tz 가 없을 때 쓰는 팀의 보고서 시간대다.
func teamZone(ctx context.Context, q *store.Queries, teamID uuid.UUID, tz *time.Location) (*time.Location, error) {
	if tz != nil {
		return tz, nil
	}
	t, err := q.GetTeam(ctx, teamID)
	if err != nil {
		return nil, err
	}
	return team.ReportZone(t), nil
}

// CreateConversation 은 대화 보고서를 만든다. 다시 만들어도 같은 내용일 보고서(끝난 턴이 그대로)가 있으면 그것을 준다(created=false).
func (s *Service) CreateConversation(ctx context.Context, conversationID, userID uuid.UUID, tz *time.Location) (Response, bool, error) {
	q := store.New(s.db)
	ok, err := chat.CanReadSession(ctx, q, conversationID, userID)
	if err != nil {
		return Response{}, false, err
	}
	if !ok {
		return Response{}, false, chat.ErrNotFound
	}
	row, err := q.GetChatSessionWithTeam(ctx, conversationID)
	if err != nil {
		return Response{}, false, err
	}
	sess := row.TblChatSession

	// 진행 중인 턴이 있으면 내용이 아직 바뀌므로 앞의 보고서를 쓰지 않는다
	active, err := q.ExistsRunWithStatus(ctx, store.ExistsRunWithStatusParams{SessionID: sess.ID, Statuses: []string{"running", "awaiting_approval", "recovery_required"}})
	if err != nil {
		return Response{}, false, err
	}
	if !active {
		last, err := q.MaxTurnNo(ctx, sess.ID)
		if err != nil {
			return Response{}, false, err
		}
		existing, err := q.FindUpToDateConversationReport(ctx, store.FindUpToDateConversationReportParams{
			ConversationID: &sess.ID, UserID: &userID, LastTurn: last, GeneratingSince: s.now().Add(-stalledAfter),
		})
		if err == nil {
			return response(existing), false, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return Response{}, false, err
		}
	}
	if err := s.consumeQuota(ctx, userID); err != nil {
		return Response{}, false, err
	}
	zone, err := teamZone(ctx, q, row.TeamID, tz)
	if err != nil {
		return Response{}, false, err
	}
	owner := userID
	r, err := q.CreateReport(ctx, store.CreateReportParams{
		ID: uuid.Must(uuid.NewV7()), Kind: KindConversation, ClusterID: sess.ClusterID, ConversationID: &sess.ID, OwnerID: &owner,
		Shared: sess.Visibility == chat.VisibilityShared, Title: sess.Title, TimeZone: zone.String(), CreatedAt: s.now(),
	})
	if err != nil {
		return Response{}, false, err
	}
	s.generator.Request(r.ID)
	return response(r), true, nil
}

// weeklyTitle 은 "<클러스터> 주간 보고서 (시작일 ~ 끝일)" 이다 (날짜는 그 시간대). 200자에서 자른다.
func weeklyTitle(clusterName string, start, end time.Time, zone *time.Location) string {
	t := clusterName + " 주간 보고서 (" + start.In(zone).Format("2006-01-02") + " ~ " + end.In(zone).Format("2006-01-02") + ")"
	return takeUTF16(t, titleLimit)
}

// CreateWeekly 는 클러스터의 최근 일주일(그 시간대) 주간 보고서를 직접 만든다. 마지막 자동 주간 보고서가 담은 기간은 다시 담지 않는다.
func (s *Service) CreateWeekly(ctx context.Context, clusterID, userID uuid.UUID, tz *time.Location) (Response, error) {
	q := store.New(s.db)
	c, err := cluster.Readable(ctx, q, clusterID, userID)
	if err != nil {
		return Response{}, err
	}
	if err := s.consumeQuota(ctx, userID); err != nil {
		return Response{}, err
	}
	zone, err := teamZone(ctx, q, c.TeamID, tz)
	if err != nil {
		return Response{}, err
	}
	now := s.now()
	start := team.WeekBefore(now, zone)
	last, err := q.LastScheduledReportEnd(ctx, c.ID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return Response{}, err
	}
	if last != nil && last.After(start) {
		start = *last
	}
	owner := userID
	r, err := q.CreateReport(ctx, store.CreateReportParams{
		ID: uuid.Must(uuid.NewV7()), Kind: KindWeekly, ClusterID: c.ID, OwnerID: &owner, Shared: true,
		Title: weeklyTitle(c.Name, start, now, zone), PeriodStart: &start, PeriodEnd: &now, TimeZone: zone.String(), CreatedAt: now,
	})
	if err != nil {
		return Response{}, err
	}
	s.generator.Request(r.ID)
	return response(r), nil
}

// List 는 내가 볼 수 있는 보고서다 (최근에 만든 것부터).
func (s *Service) List(ctx context.Context, userID uuid.UUID, clusterID *uuid.UUID) ([]Summary, error) {
	rows, err := store.New(s.db).ListReportsVisibleTo(ctx, store.ListReportsVisibleToParams{UserID: &userID, ClusterID: clusterID})
	if err != nil {
		return nil, err
	}
	out := make([]Summary, len(rows))
	for i, r := range rows {
		out[i] = Summary{
			ID: r.ID, Kind: r.Kind, ClusterID: r.ClusterID, ConversationID: r.ConversationID, OwnerID: r.OwnerID, Shared: r.Shared,
			Title: r.Title, Status: r.Status, PeriodStart: jsontime.Ptr(r.PeriodStart), PeriodEnd: jsontime.Ptr(r.PeriodEnd),
			AIRefined: r.AiRefined, Version: r.Version, CreatedAt: jsontime.At(r.CreatedAt), UpdatedAt: jsontime.At(r.UpdatedAt),
		}
	}
	return out, nil
}

// Get 은 보고서 하나다.
func (s *Service) Get(ctx context.Context, id, userID uuid.UUID) (Response, error) {
	q := store.New(s.db)
	r, err := get(ctx, q, id, false)
	if err != nil {
		return Response{}, err
	}
	if err := readable(ctx, q, r, userID); err != nil {
		return Response{}, err
	}
	return response(r), nil
}

// Update 는 보고서를 고친다. 읽을 수 있으면 고칠 수 있다. 읽어 온 version 이 아니면 409 REPORT_CHANGED.
func (s *Service) Update(ctx context.Context, id, userID uuid.UUID, title, content string, version int32) (Response, error) {
	var out Response
	err := pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{}, func(tx pgx.Tx) error {
		q := store.New(tx)
		r, err := get(ctx, q, id, true)
		if err != nil {
			return err
		}
		if err := readable(ctx, q, r, userID); err != nil {
			return err
		}
		if r.Status == statusGenerating {
			return ErrNotReady
		}
		if r.Version != version {
			return ErrChanged
		}
		body := jsonnul.String(content)
		now := s.now()
		edited, err := q.EditReport(ctx, store.EditReportParams{ID: r.ID, Title: jsonnul.String(title), Content: &body, EditedBy: &userID, EditedAt: &now})
		if err != nil {
			return err
		}
		out = response(edited)
		return nil
	})
	return out, err
}

// Delete 는 보고서를 지운다. 만든 사람이나 팀 관리자만.
func (s *Service) Delete(ctx context.Context, id, userID uuid.UUID) error {
	return pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{}, func(tx pgx.Tx) error {
		q := store.New(tx)
		r, err := get(ctx, q, id, true)
		if err != nil {
			return err
		}
		if err := readable(ctx, q, r, userID); err != nil {
			return err
		}
		if r.OwnerID == nil || *r.OwnerID != userID {
			teamID, err := teamOf(ctx, q, r)
			if err != nil {
				return err
			}
			if err := team.RequireAdmin(ctx, q, teamID, userID); errors.Is(err, team.ErrNotTeamMember) || errors.Is(err, team.ErrNotTeamAdmin) {
				return errDeleterRequired
			} else if err != nil {
				return err
			}
		}
		return q.DeleteReport(ctx, r.ID)
	})
}

// takeUTF16 은 Kotlin String.take(n) 처럼 UTF-16 단위로 자르되 글자를 반으로 가르지 않는다.
func takeUTF16(s string, n int) string {
	units := 0
	for i, r := range s {
		w := 1
		if r >= 0x10000 {
			w = 2
		}
		if units+w > n {
			return s[:i]
		}
		units += w
	}
	return s
}
