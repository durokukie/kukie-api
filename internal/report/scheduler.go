package report

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/durokukie/kukie-api/internal/store"
	"github.com/durokukie/kukie-api/internal/team"
)

// Scheduler 는 매분(UTC 0초) 두 가지를 한다 (Kotlin WeeklyReportScheduler):
// 회차가 된 팀의 주간 보고서 만들기, 멈춘 보고서 다시 만들기. 서버가 여러 대여도 행 잠금(skip locked)으로 한 번만 한다.
type Scheduler struct {
	db        *pgxpool.Pool
	generator *Generator
	logger    *slog.Logger
}

// NewScheduler 를 만든다.
func NewScheduler(db *pgxpool.Pool, generator *Generator, logger *slog.Logger) *Scheduler {
	return &Scheduler{db: db, generator: generator, logger: logger}
}

// Run 은 ctx 가 끝날 때까지 매분 돈다.
func (s *Scheduler) Run(ctx context.Context) {
	for {
		now := time.Now().UTC()
		next := now.Truncate(time.Minute).Add(time.Minute)
		select {
		case <-ctx.Done():
			return
		case <-time.After(next.Sub(now)):
		}
		tick := time.Now().UTC()
		if err := s.CreateScheduled(ctx, tick); err != nil {
			s.logger.Error("주간 보고서 회차 확인에 실패했습니다", "err", err)
		}
		if err := s.ResumeStalled(ctx, tick); err != nil {
			s.logger.Error("멈춘 보고서 확인에 실패했습니다", "err", err)
		}
	}
}

// CreateScheduled 는 회차가 된 팀마다, 지난 일주일(그 시간대)에 공유 대화가 있던 클러스터의 주간 보고서를 만들고 다음 회차로 넘긴다.
// 팀마다 따로 커밋해 한 팀의 실패가 다른 팀을 막지 않게 한다. 같은 회차를 다시 돌려도 보고서는 하나다.
func (s *Scheduler) CreateScheduled(ctx context.Context, now time.Time) error {
	ids, err := store.New(s.db).ListReportDueTeamIDs(ctx, now)
	if err != nil {
		return err
	}
	for _, id := range ids {
		var created []uuid.UUID
		err := pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{}, func(tx pgx.Tx) error {
			created = nil
			q := store.New(tx)
			t, err := q.LockReportDueTeam(ctx, store.LockReportDueTeamParams{ID: id, ReportNextAt: now})
			if errors.Is(err, pgx.ErrNoRows) {
				return nil // 다른 서버가 잡았거나 이미 넘겼다
			}
			if err != nil {
				return err
			}
			next, periodEnd, ok := team.DueReportSlot(t, now)
			if !ok {
				return nil
			}
			if err := q.SetTeamReportNextAt(ctx, store.SetTeamReportNextAtParams{ID: t.ID, ReportNextAt: next}); err != nil {
				return err
			}
			zone := team.ReportZone(t)
			periodStart := team.WeekBefore(periodEnd, zone)
			clusterIDs, err := q.ListSharedClusterIDsActiveBetween(ctx, store.ListSharedClusterIDsActiveBetweenParams{
				TeamID: t.ID, StartedAt: periodStart, StartedAt_2: periodEnd,
			})
			if err != nil {
				return err
			}
			for _, cid := range clusterIDs {
				exists, err := q.ExistsScheduledReport(ctx, store.ExistsScheduledReportParams{ClusterID: cid, PeriodEnd: &periodEnd})
				if err != nil {
					return err
				}
				if exists {
					continue
				}
				c, err := q.GetCluster(ctx, cid)
				if err != nil {
					return err
				}
				start, end := periodStart, periodEnd
				r, err := q.CreateReport(ctx, store.CreateReportParams{
					ID: uuid.Must(uuid.NewV7()), Kind: KindWeekly, ClusterID: c.ID, Shared: true,
					Title: weeklyTitle(c.Name, start, end, zone), PeriodStart: &start, PeriodEnd: &end, TimeZone: zone.String(), CreatedAt: now,
				})
				if err != nil {
					return err
				}
				created = append(created, r.ID)
			}
			return nil
		})
		if err != nil {
			s.logger.Error("주간 보고서 회차를 넘기지 못했습니다 — 다음 tick 에 다시 합니다", "team", id, "err", err)
			continue
		}
		// 커밋한 뒤에 넘긴다
		for _, rid := range created {
			s.generator.Request(rid)
		}
	}
	return nil
}

// ResumeStalled 는 10분 넘게 바뀌지 않은 GENERATING 보고서를 다시 만든다. 만든 지 하루가 지난 것은 그대로 둔다.
func (s *Scheduler) ResumeStalled(ctx context.Context, now time.Time) error {
	var ids []uuid.UUID
	err := pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{}, func(tx pgx.Tx) error {
		q := store.New(tx)
		var err error
		ids, err = q.LockStalledReportIDs(ctx, store.LockStalledReportIDsParams{
			StalledBefore: now.Add(-stalledAfter), CreatedAfter: now.Add(-giveUpAfter), MaxRows: 20,
		})
		if err != nil || len(ids) == 0 {
			return err
		}
		// 끝나기 전에 다음 tick 이 또 넘기지 않게 한다
		return q.TouchReports(ctx, store.TouchReportsParams{Now: now, Ids: ids})
	})
	if err != nil {
		return err
	}
	for _, id := range ids {
		s.generator.Request(id)
	}
	return nil
}
