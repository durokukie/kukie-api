package serving

import (
	"context"
	"math"
	"time"

	"github.com/google/uuid"

	"github.com/durokukie/kukie-api/internal/apperr"
	"github.com/durokukie/kukie-api/internal/jsontime"
	"github.com/durokukie/kukie-api/internal/store"
)

// 사용량은 90일 보관한다 (Kotlin ServingUsageMaintenance·usageWindow).
const retentionDays = 90

// UsageTotals 는 Kotlin ServingUsageTotals 다.
type UsageTotals struct {
	Requests     int64 `json:"requests"`
	Completed    int64 `json:"completed"`
	Failed       int64 `json:"failed"`
	InProgress   int64 `json:"inProgress"`
	InputTokens  int64 `json:"inputTokens"`
	OutputTokens int64 `json:"outputTokens"`
	MissingUsage int64 `json:"missingUsage"`
}

// UsageGroup 은 Kotlin ServingUsageGroup 이다.
type UsageGroup struct {
	ID     string      `json:"id"`
	Totals UsageTotals `json:"totals"`
}

// UsageResponse 는 Kotlin ServingUsageResponse 다.
type UsageResponse struct {
	From           string             `json:"from" format:"date"`
	To             string             `json:"to" format:"date"`
	AsOf           jsontime.DateTime  `json:"asOf"`
	LastRecordedAt *jsontime.DateTime `json:"lastRecordedAt"`
	RetentionDays  int                `json:"retentionDays"`
	Totals         UsageTotals        `json:"totals"`
	Daily          []UsageGroup       `json:"daily"`
	ByKey          []UsageGroup       `json:"byKey"`
	ByModel        []UsageGroup       `json:"byModel"`
	ByUser         []UsageGroup       `json:"byUser"`
}

// OverviewTotals 는 Kotlin ServingUsageOverviewTotals 다.
type OverviewTotals struct {
	Requests      int64  `json:"requests"`
	Completed     int64  `json:"completed"`
	Failed        int64  `json:"failed"`
	InProgress    int64  `json:"inProgress"`
	Rejected      int64  `json:"rejected"`
	DurationP50Ms *int64 `json:"durationP50Ms"`
	DurationP95Ms *int64 `json:"durationP95Ms"`
	TtfbP50Ms     *int64 `json:"ttfbP50Ms"`
	TtfbP95Ms     *int64 `json:"ttfbP95Ms"`
	InputTokens   int64  `json:"inputTokens"`
	OutputTokens  int64  `json:"outputTokens"`
}

// RejectionCount 는 Kotlin ServingRejectionCount 다.
type RejectionCount struct {
	Reason string `json:"reason"`
	Count  int64  `json:"count"`
}

// UsageHour 는 Kotlin ServingUsageHour 다.
type UsageHour struct {
	Hour      jsontime.DateTime `json:"hour"`
	Requests  int64             `json:"requests"`
	Failed    int64             `json:"failed"`
	Rejected  int64             `json:"rejected"`
	TtfbP95Ms *int64            `json:"ttfbP95Ms"`
}

// UsageRecent 는 Kotlin ServingUsageRecent 다.
type UsageRecent struct {
	StartedAt    jsontime.DateTime `json:"startedAt"`
	Model        *string           `json:"model"`
	Outcome      string            `json:"outcome"`
	Status       *int32            `json:"status"`
	DurationMs   *int64            `json:"durationMs"`
	TtfbMs       *int64            `json:"ttfbMs"`
	InputTokens  *int64            `json:"inputTokens"`
	OutputTokens *int64            `json:"outputTokens"`
	UserEmail    string            `json:"userEmail"`
}

// OverviewResponse 는 Kotlin ServingUsageOverviewResponse 다.
type OverviewResponse struct {
	AsOf             jsontime.DateTime `json:"asOf"`
	From             jsontime.DateTime `json:"from"`
	Model            *string           `json:"model"`
	Models           []string          `json:"models"`
	Totals           OverviewTotals    `json:"totals"`
	RejectedByReason []RejectionCount  `json:"rejectedByReason"`
	Hourly           []UsageHour       `json:"hourly"`
	Recent           []UsageRecent     `json:"recent"`
}

// usageWindow 는 Kotlin usageWindow 다: 끝은 오늘(UTC)까지, 시작은 89일 전까지. 없으면 끝은 오늘, 시작은 끝의 6일 전.
func usageWindow(now time.Time, from, to *time.Time) (time.Time, time.Time, error) {
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	end := today
	if to != nil {
		end = *to
	}
	start := end.AddDate(0, 0, -6)
	if from != nil {
		start = *from
	}
	if start.After(end) || end.After(today) || start.Before(today.AddDate(0, 0, -89)) {
		return start, end, apperr.BadRequest
	}
	return start, end, nil
}

// MyUsage 는 내 권한의 사용량이다 (Kotlin GetMyServingUsageService). 권한 상태와 관계없이 내 것이면 본다.
func (s *Service) MyUsage(ctx context.Context, accessID, userID uuid.UUID, from, to *time.Time) (UsageResponse, error) {
	var out UsageResponse
	err := s.readTx(ctx, func(q *store.Queries) error {
		a, err := requireOwner(ctx, q, accessID, userID)
		if err != nil {
			return err
		}
		start, end, err := usageWindow(s.now(), from, to)
		if err != nil {
			return err
		}
		out, err = s.usage(ctx, q, a.ClusterID, &userID, start, end, false)
		return err
	})
	return out, err
}

// AdminUsage 는 클러스터의 사용량이다 (Kotlin GetAdminServingUsageService). user 를 주면 그 사람 것만.
func (s *Service) AdminUsage(ctx context.Context, clusterID, userID uuid.UUID, filterUser *uuid.UUID, from, to *time.Time) (UsageResponse, error) {
	var out UsageResponse
	err := s.readTx(ctx, func(q *store.Queries) error {
		if err := requireAdmin(ctx, q, clusterID, userID); err != nil {
			return err
		}
		start, end, err := usageWindow(s.now(), from, to)
		if err != nil {
			return err
		}
		out, err = s.usage(ctx, q, clusterID, filterUser, start, end, true)
		return err
	})
	return out, err
}

type usageRow interface {
	store.ServingUsageByDayRow | store.ServingUsageByKeyRow | store.ServingUsageByModelRow | store.ServingUsageByUserRow
}

func groups[R usageRow](rows []R, err error) ([]UsageGroup, error) {
	if err != nil {
		return nil, err
	}
	out := make([]UsageGroup, 0, len(rows))
	for _, r := range rows {
		v := store.ServingUsageByDayRow(r)
		out = append(out, UsageGroup{ID: v.GroupID, Totals: UsageTotals{Requests: v.Requests, Completed: v.Completed, Failed: v.Failed,
			InProgress: v.InProgress, InputTokens: v.InputTokens, OutputTokens: v.OutputTokens, MissingUsage: v.MissingUsage}})
	}
	return out, nil
}

// usage 는 Kotlin PostgresServingUsageQueries.query 다.
func (s *Service) usage(ctx context.Context, q *store.Queries, clusterID uuid.UUID, userID *uuid.UUID, from, to time.Time, admin bool) (UsageResponse, error) {
	now := s.now()
	until := to.AddDate(0, 0, 1)
	t, err := q.ServingUsageTotals(ctx, store.ServingUsageTotalsParams{Now: now, ClusterID: clusterID, FromAt: from, UntilAt: until, UserID: userID})
	if err != nil {
		return UsageResponse{}, err
	}
	out := UsageResponse{From: from.Format(time.DateOnly), To: to.Format(time.DateOnly), AsOf: jsontime.At(now), RetentionDays: retentionDays,
		Totals: UsageTotals{Requests: t.Requests, Completed: t.Completed, Failed: t.Failed, InProgress: t.InProgress, InputTokens: t.InputTokens,
			OutputTokens: t.OutputTokens, MissingUsage: t.MissingUsage}, ByUser: []UsageGroup{}}
	if t.Requests > 0 {
		last := jsontime.At(t.LastRecorded)
		out.LastRecordedAt = &last
	}
	if out.Daily, err = groups(q.ServingUsageByDay(ctx, store.ServingUsageByDayParams{Now: now, ClusterID: clusterID, FromAt: from, UntilAt: until, UserID: userID})); err != nil {
		return out, err
	}
	if out.ByKey, err = groups(q.ServingUsageByKey(ctx, store.ServingUsageByKeyParams{Now: now, ClusterID: clusterID, FromAt: from, UntilAt: until, UserID: userID})); err != nil {
		return out, err
	}
	if out.ByModel, err = groups(q.ServingUsageByModel(ctx, store.ServingUsageByModelParams{Now: now, ClusterID: clusterID, FromAt: from, UntilAt: until, UserID: userID})); err != nil {
		return out, err
	}
	if admin {
		if out.ByUser, err = groups(q.ServingUsageByUser(ctx, store.ServingUsageByUserParams{Now: now, ClusterID: clusterID, FromAt: from, UntilAt: until, UserID: userID})); err != nil {
			return out, err
		}
	}
	return out, nil
}

// Overview 는 현재 시를 포함한 최근 24개 UTC 시간의 요약이다 (Kotlin GetAdminServingUsageOverviewService). model 을 주면 그 모델로 좁힌다.
func (s *Service) Overview(ctx context.Context, clusterID, userID uuid.UUID, model *string) (OverviewResponse, error) {
	var out OverviewResponse
	err := s.readTx(ctx, func(q *store.Queries) error {
		if err := requireAdmin(ctx, q, clusterID, userID); err != nil {
			return err
		}
		if model != nil && blank(*model) {
			model = nil
		}
		now := s.now()
		from := now.Truncate(time.Hour).Add(-23 * time.Hour)
		until := from.Add(24 * time.Hour)
		models, err := q.ServingOverviewModels(ctx, store.ServingOverviewModelsParams{ClusterID: clusterID, FromAt: from, UntilAt: until})
		if err != nil {
			return err
		}
		reasons, err := q.ServingOverviewRejections(ctx, store.ServingOverviewRejectionsParams{ClusterID: clusterID, FromAt: from, UntilAt: until, Model: model})
		if err != nil {
			return err
		}
		byReason := make([]RejectionCount, 0, len(reasons))
		var rejected int64
		for _, r := range reasons {
			byReason = append(byReason, RejectionCount{Reason: r.Reason, Count: r.Count})
			rejected += r.Count
		}
		t, err := q.ServingOverviewTotals(ctx, store.ServingOverviewTotalsParams{Now: now, ClusterID: clusterID, FromAt: from, UntilAt: until, Model: model})
		if err != nil {
			return err
		}
		hours, err := q.ServingOverviewHourly(ctx, store.ServingOverviewHourlyParams{FromAt: from, LastAt: from.Add(23 * time.Hour), Now: now, ClusterID: clusterID,
			UntilAt: until, Model: model})
		if err != nil {
			return err
		}
		recent, err := q.ServingOverviewRecent(ctx, store.ServingOverviewRecentParams{Now: now, ClusterID: clusterID, FromAt: from, UntilAt: until, Model: model})
		if err != nil {
			return err
		}
		out = OverviewResponse{AsOf: jsontime.At(now), From: jsontime.At(from), Model: model, Models: models, RejectedByReason: byReason,
			Totals: OverviewTotals{Requests: t.Requests, Completed: t.Completed, Failed: t.Failed, InProgress: t.InProgress, Rejected: rejected,
				DurationP50Ms: rounded(t.DurationP50), DurationP95Ms: rounded(t.DurationP95), TtfbP50Ms: rounded(t.TtfbP50), TtfbP95Ms: rounded(t.TtfbP95),
				InputTokens: t.InputTokens, OutputTokens: t.OutputTokens},
			Hourly: make([]UsageHour, 0, len(hours)), Recent: make([]UsageRecent, 0, len(recent))}
		for _, h := range hours {
			out.Hourly = append(out.Hourly, UsageHour{Hour: jsontime.At(h.Hour), Requests: h.Requests, Failed: h.Failed, Rejected: h.Rejected, TtfbP95Ms: rounded(h.TtfbP95)})
		}
		for _, r := range recent {
			out.Recent = append(out.Recent, UsageRecent{StartedAt: jsontime.At(r.StartedAt), Model: r.Model, Outcome: r.Outcome, Status: r.HttpStatus,
				DurationMs: r.DurationMillis, TtfbMs: r.TtfbMillis, InputTokens: r.InputTokens, OutputTokens: r.OutputTokens, UserEmail: r.Email})
		}
		return nil
	})
	return out, err
}

// rounded 는 Kotlin roundToLong 이다. SQL 이 값 없음을 -1 로 준다.
func rounded(v float64) *int64 {
	if v < 0 {
		return nil
	}
	r := int64(math.Floor(v + 0.5))
	return &r
}
