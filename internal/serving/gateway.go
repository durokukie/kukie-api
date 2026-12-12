package serving

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"

	"github.com/durokukie/kukie-api/internal/jsontime"
	"github.com/durokukie/kukie-api/internal/store"
)

// 게이트웨이 한도 (Kotlin GetGatewayKeySnapshotService·RecordGatewayUsageService)
const (
	maxSnapshotKeys = 50_000
	usageMaxAge     = 24 * time.Hour
	usageMaxSkew    = 5 * time.Minute
)

// Binding 은 Kotlin ConnectorBinding 이다.
type Binding struct {
	ClusterID           uuid.UUID         `json:"clusterId"`
	TokenSHA256         string            `json:"tokenSha256"`
	ExpiresAt           jsontime.Instant  `json:"expiresAt"`
	PreviousTokenSHA256 *string           `json:"previousTokenSha256"`
	PreviousExpiresAt   *jsontime.Instant `json:"previousExpiresAt"`
}

// Bindings 는 Kotlin GetConnectorBindingsService 의 답 {"bindings": […]} 이다.
type Bindings struct {
	Bindings []Binding `json:"bindings"`
}

// SnapshotKey 는 Kotlin GatewayKeySnapshotKey 다.
type SnapshotKey struct {
	TokenSHA256 string           `json:"tokenSha256"`
	KeyID       uuid.UUID        `json:"keyId"`
	ClusterID   uuid.UUID        `json:"clusterId"`
	ExpiresAt   jsontime.Instant `json:"expiresAt"`
}

// KeySnapshot 은 Kotlin GatewayKeySnapshot 이다.
type KeySnapshot struct {
	Keys          []SnapshotKey       `json:"keys"`
	ClusterModels map[string][]string `json:"clusterModels"`
}

// Bindings 는 만료 전 커넥터 자격들이다. 직전 자격도 겹침 기간 안이면 함께 준다.
func (s *Service) Bindings(ctx context.Context) (Bindings, error) {
	now := s.now()
	rows, err := store.New(s.db).ListActiveConnectorCredentials(ctx, now)
	if err != nil {
		return Bindings{}, err
	}
	if len(rows) > maxConnectors {
		return Bindings{}, ErrConnectorRegistryInvalid
	}
	out := Bindings{Bindings: make([]Binding, 0, len(rows))}
	for _, r := range rows {
		b := Binding{ClusterID: r.ClusterID, TokenSHA256: r.TokenHash, ExpiresAt: jsontime.InstantAt(r.ExpiresAt)}
		if previousActive(r, now) {
			b.PreviousTokenSHA256 = r.PreviousTokenHash
			b.PreviousExpiresAt = jsontime.InstantPtr(r.PreviousExpiresAt)
		}
		out.Bindings = append(out.Bindings, b)
	}
	return out, nil
}

// KeySnapshot 은 지금 쓸 수 있는 키와 클러스터별 모델이다 (Kotlin GetGatewayKeySnapshotService).
func (s *Service) KeySnapshot(ctx context.Context) (KeySnapshot, error) {
	q := store.New(s.db)
	now := s.now()
	rows, err := q.ListUsableGatewayKeys(ctx, store.ListUsableGatewayKeysParams{ExpiresAt: now, Limit: maxSnapshotKeys + 1})
	if err != nil {
		return KeySnapshot{}, err
	}
	if len(rows) > maxSnapshotKeys {
		return KeySnapshot{}, ErrKeySnapshotTooLarge
	}
	out := KeySnapshot{Keys: make([]SnapshotKey, 0, len(rows)), ClusterModels: map[string][]string{}}
	for _, r := range rows {
		out.Keys = append(out.Keys, SnapshotKey{TokenSHA256: r.TokenHash, KeyID: r.KeyID, ClusterID: r.ClusterID, ExpiresAt: jsontime.InstantAt(r.ExpiresAt)})
		if _, ok := out.ClusterModels[r.ClusterID.String()]; ok {
			continue
		}
		models, err := s.gatewayModels(ctx, q, r.ClusterID, now)
		if err != nil {
			return KeySnapshot{}, err
		}
		out.ClusterModels[r.ClusterID.String()] = models
	}
	return out, nil
}

// ModelStatusItem 은 Kotlin GatewayModelStatusItem 이다.
type ModelStatusItem struct {
	ClusterID   uuid.UUID
	TokenSHA256 string
	Connected   bool
	CheckedAt   *time.Time
	ReadyModels []string
}

// ReportModelStatus 는 커넥터가 본 모델 상태를 적는다 (Kotlin ReportConnectorModelStatusService).
// 클러스터에 새로 뜬 모델은 공개 설정 목록에 꺼진 채로 올린다. 관리자가 켜기 전까지는 API 요청을 막는다.
func (s *Service) ReportModelStatus(ctx context.Context, items []ModelStatusItem) error {
	return s.tx(ctx, func(q *store.Queries) error {
		now := s.now()
		for _, item := range items {
			var checked *time.Time
			if item.CheckedAt != nil && !item.CheckedAt.After(now.Add(statusFutureLeeway)) && item.CheckedAt.After(now.Add(-statusFreshness)) {
				c := item.CheckedAt.UTC().Round(time.Microsecond)
				checked = &c
			}
			ready := []string{}
			if checked != nil && item.Connected {
				ready = distinct(item.ReadyModels)
			}
			raw, _ := json.Marshal(ready)
			if err := q.SaveConnectorModelStatus(ctx, store.SaveConnectorModelStatusParams{Connected: item.Connected, CheckedAt: checked, ReceivedAt: now,
				ReadyModels: raw, ClusterID: item.ClusterID, TokenHash: item.TokenSHA256}); err != nil {
				return err
			}
			if err := s.addDiscovered(ctx, q, item.ClusterID, item.TokenSHA256, ready, now); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Service) addDiscovered(ctx context.Context, q *store.Queries, clusterID uuid.UUID, tokenHash string, ready []string, now time.Time) error {
	if len(ready) == 0 {
		return nil
	}
	// 대부분의 보고는 새 모델이 없다. 잠그지 않고 먼저 보고, 새 모델이 있을 때만 행을 잠근다.
	known, err := findCredential(ctx, q, clusterID)
	if err != nil || known == nil {
		return err
	}
	knownModels := jsonList(known.Models)
	allKnown := true
	for _, m := range ready {
		if !contains(knownModels, m) {
			allKnown = false
			break
		}
	}
	if allKnown {
		return nil
	}
	c, err := q.GetConnectorCredentialForUpdate(ctx, clusterID)
	if err != nil {
		return nil //nolint:nilerr // Kotlin 도 행이 없으면 그냥 끝낸다
	}
	if c.TokenHash != tokenHash || !c.ExpiresAt.After(now) {
		return nil
	}
	models := jsonList(c.Models)
	var fresh []string
	for _, m := range ready {
		if !contains(models, m) {
			fresh = append(fresh, m)
		}
	}
	added := fresh[:min(len(fresh), max(0, maxConnectorModels-len(models)))]
	if len(added) < len(fresh) {
		s.logger.Warn("connector model list is full; new models were not added", "count", len(fresh)-len(added), "cluster", clusterID)
	}
	if len(added) == 0 {
		return nil
	}
	for _, m := range added {
		if err := setEnabled(ctx, q, clusterID, m, false, now); err != nil {
			return err
		}
	}
	c.Models, _ = json.Marshal(append(models, added...))
	return saveCredential(ctx, q, c, now)
}

// UsageRecord 는 Kotlin GatewayUsageRecord 다.
type UsageRecord struct {
	RequestID      uuid.UUID
	KeyID          uuid.UUID
	Model          *string
	StartedAt      time.Time
	DurationMillis int64
	Outcome        string
	Status         int
	TokensKnown    bool
	InputTokens    *int64
	OutputTokens   *int64
	TtfbMillis     *int64
}

// RejectionRecord 는 Kotlin GatewayRejectionRecord 다: 게이트웨이가 중계 전에 거절한 요청을 키·모델·사유·분 단위로 센 것.
type RejectionRecord struct {
	ID     uuid.UUID
	KeyID  uuid.UUID
	Model  *string
	Reason string
	Minute time.Time
	Count  int
}

// RecordGatewayUsage 는 게이트웨이가 끝낸 요청과 거절 수를 적는다 (Kotlin RecordGatewayUsageService).
// 하루보다 오래됐거나 5분보다 앞선 기록, 모르는 키의 기록은 건너뛴다. 같은 id 는 한 번만 들어간다.
func (s *Service) RecordGatewayUsage(ctx context.Context, records []UsageRecord, rejections []RejectionRecord) error {
	return s.tx(ctx, func(q *store.Queries) error {
		now := s.now()
		oldest, latest := now.Add(-usageMaxAge), now.Add(usageMaxSkew)
		inWindow := func(t time.Time) bool { return !t.Before(oldest) && !t.After(latest) }
		var keep []UsageRecord
		var keepRejections []RejectionRecord
		ids := []uuid.UUID{}
		for _, r := range records {
			if inWindow(r.StartedAt) {
				keep = append(keep, r)
				ids = append(ids, r.KeyID)
			}
		}
		for _, r := range rejections {
			r.Minute = r.Minute.UTC().Truncate(time.Minute)
			if inWindow(r.Minute) {
				keepRejections = append(keepRejections, r)
				ids = append(ids, r.KeyID)
			}
		}
		identities := map[uuid.UUID]identity{}
		if len(ids) > 0 {
			rows, err := q.ListServingKeyIdentities(ctx, ids)
			if err != nil {
				return err
			}
			for _, r := range rows {
				identities[r.KeyID] = identity{KeyID: r.KeyID, AccessID: r.AccessID, ClusterID: r.ClusterID, UserID: r.UserID}
			}
		}
		written := 0
		for _, r := range keep {
			id, ok := identities[r.KeyID]
			if !ok {
				continue
			}
			known := r.TokensKnown && r.InputTokens != nil && r.OutputTokens != nil
			status := r.Status
			var wire *int32
			if status >= 100 {
				wire = ptr(int32(status))
			} else {
				status = 502
			}
			var in, out *int64
			if known {
				in, out = nonNegative(r.InputTokens), nonNegative(r.OutputTokens)
			}
			started := r.StartedAt.UTC().Round(time.Microsecond)
			duration := max(0, r.DurationMillis)
			if err := q.InsertFinishedServingUsage(ctx, store.InsertFinishedServingUsageParams{ID: r.RequestID, KeyID: id.KeyID, AccessID: id.AccessID,
				ClusterID: id.ClusterID, UserID: id.UserID, Model: r.Model, StartedAt: started,
				DeadlineAt: started.Add(time.Duration(s.settings.TotalSeconds+60) * time.Second), FinishedAt: ptr(started.Add(time.Duration(duration) * time.Millisecond)),
				DurationMillis: &duration, HttpStatus: ptr(int32(status)), WireStatus: wire, Outcome: normalizeOutcome(r.Outcome), InputTokens: in, OutputTokens: out,
				UsageMissing: r.Model != nil && !known, CreatedAt: now, TtfbMillis: nonNegative(r.TtfbMillis)}); err != nil {
				return err
			}
			written++
		}
		if skipped := len(records) - written; skipped > 0 {
			s.logger.Warn("serving gateway usage batch skipped records (unknown key or out-of-window start)", "skipped", skipped, "total", len(records))
		}
		rejected := 0
		for _, r := range keepRejections {
			id, ok := identities[r.KeyID]
			if !ok {
				continue
			}
			if err := q.InsertServingRejection(ctx, store.InsertServingRejectionParams{ID: r.ID, KeyID: id.KeyID, AccessID: id.AccessID, ClusterID: id.ClusterID,
				UserID: id.UserID, Model: r.Model, Reason: r.Reason, Minute: r.Minute, Count: int32(r.Count), CreatedAt: now}); err != nil {
				return err
			}
			rejected++
		}
		if skipped := len(rejections) - rejected; skipped > 0 {
			s.logger.Warn("serving gateway usage batch skipped rejections (unknown key or out-of-window minute)", "skipped", skipped, "total", len(rejections))
		}
		return nil
	})
}

// identity 는 Kotlin AuthenticatedServingKey 다.
type identity struct{ KeyID, AccessID, ClusterID, UserID uuid.UUID }

var outcomes = map[string]bool{"COMPLETED": true, "FAILED": true, "TIMEOUT": true, "CANCELLED": true, "INCOMPLETE": true}

// normalizeOutcome 은 대문자로 바꾸고 모르는 값은 FAILED 로 둔다 (Kotlin PostgresServingUsageWriter.normalize).
func normalizeOutcome(o string) string {
	u := toUpperASCII(o)
	if outcomes[u] {
		return u
	}
	return "FAILED"
}

func toUpperASCII(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'a' && c <= 'z' {
			b[i] = c - 32
		}
	}
	return string(b)
}

func nonNegative(v *int64) *int64 {
	if v == nil || *v < 0 {
		return nil
	}
	return v
}
