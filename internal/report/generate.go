package report

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/durokukie/kukie-api/internal/chat"
	"github.com/durokukie/kukie-api/internal/store"
)

// Source 는 보고서를 만들 자료다 (Kotlin ReportSource). 주간 보고서는 대화마다 기간 안의 턴만 담는다.
type Source struct {
	Kind          string
	ClusterName   string
	PeriodStart   *time.Time
	PeriodEnd     *time.Time
	Conversations []chat.Worklog
}

// Outline 은 AI 가 고른 턴 묶음과 요약이다 (Kotlin ReportOutline). 변경의 사실(누가·결과)은 여기서 읽지 않는다.
type Outline struct {
	Summary *string
	Tasks   []Task
}

// Task 는 작업 하나다.
type Task struct {
	Title     string
	Summary   *string
	Turns     []TurnRef
	FollowUps []string
}

// TurnRef 는 대화의 턴 하나다.
type TurnRef struct {
	ConversationID uuid.UUID
	Seq            int32
}

// Outliner 는 자료를 AI 로 정리한다. 쓸 수 없게 설정됐으면 (nil, nil), 부르다 실패하면 error.
type Outliner interface {
	Outline(ctx context.Context, src Source) (*Outline, error)
}

// NoOutliner 는 AI 를 쓰지 않는다 (키가 없을 때).
type NoOutliner struct{}

// Outline 은 늘 nil 이다.
func (NoOutliner) Outline(context.Context, Source) (*Outline, error) { return nil, nil }

// Metrics 는 기간 중 클러스터 운영 지표다. 비율은 0~1, 못 읽은 항목은 nil.
type Metrics struct {
	Nodes                     *int
	NodeReady, APIServerUp    *float64
	WorkloadsAvailable        *float64
	CPUAverage, CPUPeak       *float64
	MemoryAverage, MemoryPeak *float64
	Restarts                  *int64
	TopRestarts               []PodRestarts
}

// PodRestarts 는 재시작이 많은 파드다.
type PodRestarts struct {
	Namespace, Pod string
	Count          int64
}

// MetricsResult 는 지표를 읽은 결과다 (Kotlin ClusterMetricsResult). Available 이 nil 이면 Reason 을 본다.
type MetricsResult struct {
	Available *Metrics
	Reason    string // MetricsNoPrometheus 또는 MetricsUnreadable
}

// 못 읽은 까닭
const (
	MetricsNoPrometheus = "no-prometheus" // 클러스터에 Prometheus 가 없다
	MetricsUnreadable   = "unreadable"    // 권한이 없거나 닿지 못했다
)

// MetricsReader 는 클러스터의 운영 지표를 읽는다. 못 읽어도 던지지 않고 까닭을 준다.
type MetricsReader interface {
	Read(ctx context.Context, c store.TblCluster, from, to time.Time) MetricsResult
}

// NoMetrics 는 늘 "읽지 못함"이다. 고객 클러스터 API 를 부르는 기능(ClusterApi)을 아직 옮기지 않았다.
type NoMetrics struct{}

// Read 는 늘 Unreadable 이다.
func (NoMetrics) Read(context.Context, store.TblCluster, time.Time, time.Time) MetricsResult {
	return MetricsResult{Reason: MetricsUnreadable}
}

// maxConcurrent 는 팀들의 회차가 같은 분에 몰려도 AI 를 한꺼번에 부르지 않게 한다.
const maxConcurrent = 4

// Generator 는 보고서 본문을 뒤에서 만든다 (Kotlin GenerateReportService + ReportGenerationListener).
type Generator struct {
	db       *pgxpool.Pool
	outliner Outliner
	metrics  MetricsReader
	logger   *slog.Logger
	now      func() time.Time

	slots    chan struct{}
	mu       sync.Mutex
	inFlight map[uuid.UUID]bool
	wg       sync.WaitGroup
}

// NewGenerator 를 만든다.
func NewGenerator(db *pgxpool.Pool, outliner Outliner, metrics MetricsReader, logger *slog.Logger) *Generator {
	return &Generator{db: db, outliner: outliner, metrics: metrics, logger: logger, now: func() time.Time { return time.Now().UTC() },
		slots: make(chan struct{}, maxConcurrent), inFlight: map[uuid.UUID]bool{}}
}

// Request 는 보고서를 뒤에서 만들게 넘긴다. 요청한 쪽은 기다리지 않는다.
// 차례를 기다리는 보고서가 멈춘 보고서로 잡혀 또 넘어와도 두 번 만들지 않는다.
func (g *Generator) Request(id uuid.UUID) {
	g.mu.Lock()
	if g.inFlight[id] {
		g.mu.Unlock()
		return
	}
	g.inFlight[id] = true
	g.mu.Unlock()
	g.wg.Go(func() {
		defer func() {
			g.mu.Lock()
			delete(g.inFlight, id)
			g.mu.Unlock()
		}()
		g.slots <- struct{}{}
		defer func() { <-g.slots }()
		if err := g.Generate(context.Background(), id); err != nil {
			g.logger.Error("보고서를 만들지 못했습니다 — 멈춘 보고서 확인 때 다시 합니다", "report", id, "err", err)
		}
	})
}

// Wait 는 넘겨받은 일이 모두 끝날 때까지 기다린다 (서버를 끌 때, 시험에서).
func (g *Generator) Wait() { g.wg.Wait() }

// Generate 는 보고서 하나를 만든다. AI 와 클러스터를 기다리는 동안 DB 연결을 쥐지 않으려고 읽기와 쓰기를 따로 한다.
func (g *Generator) Generate(ctx context.Context, id uuid.UUID) error {
	q := store.New(g.db)
	r, err := q.GetReport(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && r.Status != statusGenerating) {
		return nil
	}
	if err != nil {
		return err
	}
	src, throughTurn, c, orphaned, err := g.material(ctx, q, r)
	if err != nil {
		return err
	}
	if orphaned {
		// 만드는 사이 대화가 지워졌다. 남기지 않는다
		return pgx.BeginTxFunc(ctx, g.db, pgx.TxOptions{}, func(tx pgx.Tx) error {
			q := store.New(tx)
			locked, err := q.LockReport(ctx, id)
			if errors.Is(err, pgx.ErrNoRows) || (err == nil && locked.Status != statusGenerating) {
				return nil
			}
			if err != nil {
				return err
			}
			return q.DeleteReport(ctx, id)
		})
	}
	outline := g.outline(ctx, id, src)
	var metrics *MetricsResult
	if r.Kind == KindWeekly && src.PeriodStart != nil && src.PeriodEnd != nil {
		m := g.metrics.Read(ctx, c, *src.PeriodStart, *src.PeriodEnd)
		metrics = &m
	}
	return pgx.BeginTxFunc(ctx, g.db, pgx.TxOptions{}, func(tx pgx.Tx) error {
		q := store.New(tx)
		locked, err := q.LockReport(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && locked.Status != statusGenerating) {
			return nil
		}
		if err != nil {
			return err
		}
		zone := zoneOf(locked.TimeZone)
		content := Render(locked.Title, zone, src, outline, metrics)
		if err := q.CompleteReport(ctx, store.CompleteReportParams{
			ID: id, Content: &content, AiRefined: outline != nil, ThroughTurn: throughTurn, UpdatedAt: g.now(),
		}); err != nil {
			return err
		}
		if locked.Kind == KindWeekly && locked.OwnerID == nil {
			return notifyTeam(ctx, q, locked, c, g.now())
		}
		return nil
	})
}

func zoneOf(name string) *time.Location {
	if loc, err := time.LoadLocation(name); err == nil && name != "" && name != "Local" {
		return loc
	}
	return time.UTC
}

// material 은 보고서 자료다. 대화 보고서의 대화가 지워졌으면 orphaned.
func (g *Generator) material(ctx context.Context, q *store.Queries, r store.TblReport) (Source, *int32, store.TblCluster, bool, error) {
	c, err := q.GetCluster(ctx, r.ClusterID)
	if err != nil {
		return Source{}, nil, c, false, err
	}
	zone := zoneOf(r.TimeZone)
	if r.Kind == KindConversation {
		if r.ConversationID == nil {
			return Source{}, nil, c, true, nil
		}
		sess, err := q.GetChatSession(ctx, *r.ConversationID)
		if errors.Is(err, pgx.ErrNoRows) {
			return Source{}, nil, c, true, nil
		}
		if err != nil {
			return Source{}, nil, c, false, err
		}
		runs, err := q.ListTurns(ctx, sess.ID)
		if err != nil {
			return Source{}, nil, c, false, err
		}
		w, err := chat.AssembleWorklog(ctx, q, sess, c, runs, zone, g.now())
		if err != nil {
			return Source{}, nil, c, false, err
		}
		// 진행 중인 턴은 세지 않는다: 그 턴이 끝난 뒤 다시 만들면 새 보고서가 돼야 한다
		var through *int32
		for _, run := range runs {
			if !chat.IsActiveStatus(run.Status) && (through == nil || run.TurnNo > *through) {
				n := run.TurnNo
				through = &n
			}
		}
		return Source{Kind: r.Kind, ClusterName: c.Name, Conversations: []chat.Worklog{w}}, through, c, false, nil
	}
	from, to := *r.PeriodStart, *r.PeriodEnd
	sessions, err := q.ListSharedSessionsActiveBetween(ctx, store.ListSharedSessionsActiveBetweenParams{ClusterID: c.ID, StartedAt: from, StartedAt_2: to})
	if err != nil {
		return Source{}, nil, c, false, err
	}
	src := Source{Kind: r.Kind, ClusterName: c.Name, PeriodStart: &from, PeriodEnd: &to, Conversations: []chat.Worklog{}}
	for _, sess := range sessions {
		rows, err := q.ListTurnsBetween(ctx, store.ListTurnsBetweenParams{SessionID: sess.ID, StartedAt: from, StartedAt_2: to})
		if err != nil {
			return Source{}, nil, c, false, err
		}
		runs := make([]store.ListTurnsRow, len(rows))
		for i, row := range rows {
			runs[i] = store.ListTurnsRow(row)
		}
		w, err := chat.AssembleWorklog(ctx, q, sess, c, runs, zone, g.now())
		if err != nil {
			return Source{}, nil, c, false, err
		}
		src.Conversations = append(src.Conversations, w)
	}
	return src, nil, c, false, nil
}

// outline 은 AI 정리다. chat 턴이 하나도 없으면 부르지 않는다. 실패하면 기본형으로 만든다.
func (g *Generator) outline(ctx context.Context, id uuid.UUID, src Source) *Outline {
	hasChat := false
	for _, w := range src.Conversations {
		for _, t := range w.Turns {
			if t.Kind == "chat" {
				hasChat = true
			}
		}
	}
	if !hasChat {
		return nil
	}
	o, err := g.outliner.Outline(ctx, src)
	if err != nil {
		g.logger.Warn("보고서를 AI 로 정리하지 못해 기본형으로 만듭니다", "report", id, "reason", err)
		return nil
	}
	return o
}

// notifyTeam 은 자동 주간 보고서가 완성되면 팀 구성원 모두에게 알린다.
func notifyTeam(ctx context.Context, q *store.Queries, r store.TblReport, c store.TblCluster, now time.Time) error {
	t, err := q.GetTeam(ctx, c.TeamID)
	if err != nil {
		return err
	}
	members, err := q.ListMembershipsByTeam(ctx, t.ID)
	if err != nil {
		return err
	}
	for _, m := range members {
		if err := q.CreateReportNotification(ctx, store.CreateReportNotificationParams{
			ID: uuid.Must(uuid.NewV7()), UserID: m.UserID, TeamID: &t.ID, TeamName: &t.Name, ReportID: &r.ID, Subject: &r.Title, CreatedAt: now,
		}); err != nil {
			return err
		}
	}
	return nil
}

// Use 는 AI 정리와 지표 읽기를 바꾼다 (시험에서 가짜를 넣는다).
func (g *Generator) Use(outliner Outliner, metrics MetricsReader) {
	g.outliner, g.metrics = outliner, metrics
}
