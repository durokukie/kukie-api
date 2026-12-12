package serving

import (
	"context"
	"time"

	"github.com/durokukie/kukie-api/internal/store"
)

// Clean 은 매시 정각(UTC)의 정리다 (Kotlin ServingUsageMaintenance): 마감이 지난 IN_PROGRESS 를 INTERRUPTED 로 닫고,
// 89일 전 0시보다 앞선 사용량·거절을 지운다.
func (s *Service) Clean(ctx context.Context) error {
	return s.tx(ctx, func(q *store.Queries) error {
		now := s.now()
		if err := q.InterruptStaleServingUsage(ctx, now); err != nil {
			return err
		}
		cutoff := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, -89)
		if err := q.DeleteOldServingUsage(ctx, cutoff); err != nil {
			return err
		}
		return q.DeleteOldServingRejections(ctx, cutoff)
	})
}

// RunMaintenance 는 ctx 가 끝날 때까지 매시 정각에 Clean 을 부른다 (Kotlin @Scheduled(cron = "0 0 * * * *", zone = "UTC")).
func (s *Service) RunMaintenance(ctx context.Context) {
	for {
		now := time.Now().UTC()
		next := now.Truncate(time.Hour).Add(time.Hour)
		select {
		case <-ctx.Done():
			return
		case <-time.After(next.Sub(now)):
		}
		if err := s.Clean(ctx); err != nil && ctx.Err() == nil {
			s.logger.Error("서빙 사용량 정리 실패", "error", err)
		}
	}
}
