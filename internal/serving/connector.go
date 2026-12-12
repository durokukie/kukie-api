package serving

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/durokukie/kukie-api/internal/jsontime"
	"github.com/durokukie/kukie-api/internal/store"
)

// 커넥터 한도 (Kotlin IssueConnectorCredentialService·GetConnectorBindingsService·ReportConnectorModelStatusService)
const (
	maxConnectors      = 256
	maxConnectorModels = 100
	statusFreshness    = 45 * time.Second
	statusFutureLeeway = 5 * time.Second
)

// IssuedCredential 은 Kotlin IssuedConnectorCredential 이다. token 은 이때 한 번만 보인다.
type IssuedCredential struct {
	Token     string           `json:"token"`
	ExpiresAt jsontime.Instant `json:"expiresAt"`
	Models    []string         `json:"models"`
}

// RenewedCredential 은 Kotlin RenewedConnectorCredential 이다.
type RenewedCredential struct {
	Token     string           `json:"token"`
	ExpiresAt jsontime.Instant `json:"expiresAt"`
}

// ModelAccess 는 Kotlin ServingModelAccess 다.
type ModelAccess struct {
	ID      string `json:"id"`
	Enabled bool   `json:"enabled"`
}

func previousActive(c store.TblConnectorCredential, now time.Time) bool {
	return c.PreviousTokenHash != nil && c.PreviousExpiresAt != nil && c.PreviousExpiresAt.After(now)
}

func findCredential(ctx context.Context, q *store.Queries, clusterID uuid.UUID) (*store.TblConnectorCredential, error) {
	c, err := q.GetConnectorCredential(ctx, clusterID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

func disabledModels(ctx context.Context, q *store.Queries, clusterID uuid.UUID) (map[string]bool, error) {
	rows, err := q.ListDisabledServingModels(ctx, clusterID)
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(rows))
	for _, m := range rows {
		out[m] = true
	}
	return out, nil
}

func saveCredential(ctx context.Context, q *store.Queries, c store.TblConnectorCredential, now time.Time) error {
	return q.SaveConnectorCredential(ctx, store.SaveConnectorCredentialParams{ClusterID: c.ClusterID, TokenHash: c.TokenHash, Models: c.Models,
		ExpiresAt: c.ExpiresAt, PreviousTokenHash: c.PreviousTokenHash, PreviousExpiresAt: c.PreviousExpiresAt, RotatedAt: c.RotatedAt, CreatedAt: now})
}

// IssueCredential 은 커넥터 자격을 새로 준다 (Kotlin IssueConnectorCredentialService). 이전 자격은 바로 못 쓴다.
func (s *Service) IssueCredential(ctx context.Context, clusterID, userID uuid.UUID, models []string) (IssuedCredential, error) {
	var out IssuedCredential
	err := s.tx(ctx, func(q *store.Queries) error {
		if err := requireAdmin(ctx, q, clusterID, userID); err != nil {
			return err
		}
		if err := lockCluster(ctx, q, clusterID); err != nil {
			return err
		}
		if err := q.LockConnectorCapacity(ctx); err != nil {
			return err
		}
		now := s.now()
		active, err := q.ListActiveConnectorCredentials(ctx, now)
		if err != nil {
			return err
		}
		if len(active) >= maxConnectors {
			existing, err := findCredential(ctx, q, clusterID)
			if err != nil {
				return err
			}
			if existing == nil || !existing.ExpiresAt.After(now) {
				return ErrConnectorLimitReached
			}
		}
		token := newConnectorToken()
		expires := now.Add(s.settings.CredentialLifetime)
		list := distinct(models)
		raw, _ := json.Marshal(list)
		if err := saveCredential(ctx, q, store.TblConnectorCredential{ClusterID: clusterID, TokenHash: hashToken(token), Models: raw, ExpiresAt: expires}, now); err != nil {
			return err
		}
		out = IssuedCredential{Token: token, ExpiresAt: jsontime.InstantAt(expires), Models: list}
		return nil
	})
	return out, err
}

// RevokeCredential 은 커넥터 자격을 바로 만료시킨다 (Kotlin RevokeConnectorCredentialService). 없어도 204.
func (s *Service) RevokeCredential(ctx context.Context, clusterID, userID uuid.UUID) error {
	return s.tx(ctx, func(q *store.Queries) error {
		if err := requireAdmin(ctx, q, clusterID, userID); err != nil {
			return err
		}
		if err := lockCluster(ctx, q, clusterID); err != nil {
			return err
		}
		return q.RevokeConnectorCredential(ctx, store.RevokeConnectorCredentialParams{ClusterID: clusterID, ExpiresAt: s.now()})
	})
}

// RenewCredential 은 게이트웨이가 커넥터 자격을 회전한다 (Kotlin RenewConnectorCredentialService).
// 직전 자격으로 다시 오면 앞선 갱신 응답을 잃은 것이라 직전 자격은 그대로 두고 새 자격을 다시 준다.
func (s *Service) RenewCredential(ctx context.Context, clusterID uuid.UUID, tokenSHA256 string) (RenewedCredential, error) {
	var out RenewedCredential
	err := s.tx(ctx, func(q *store.Queries) error {
		row, err := q.GetConnectorCredentialForUpdate(ctx, clusterID)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrConnectorCredentialInvalid
		} else if err != nil {
			return err
		}
		now := s.now()
		current := row.TokenHash == tokenSHA256 && row.ExpiresAt.After(now)
		retry := !current && row.PreviousTokenHash != nil && *row.PreviousTokenHash == tokenSHA256 && previousActive(row, now)
		if !current && !retry {
			return ErrConnectorCredentialInvalid
		}
		if row.RotatedAt != nil && row.RotatedAt.After(now.Add(-s.settings.RenewMinInterval)) {
			return ErrConnectorRenewTooSoon
		}
		token := newConnectorToken()
		expires := now.Add(s.settings.CredentialLifetime)
		previousHash, previousExpires := row.PreviousTokenHash, row.PreviousExpiresAt
		if current {
			hash := row.TokenHash
			until := now.Add(s.settings.CredentialOverlap)
			if row.ExpiresAt.Before(until) {
				until = row.ExpiresAt
			}
			previousHash, previousExpires = &hash, &until
		}
		if err := saveCredential(ctx, q, store.TblConnectorCredential{ClusterID: row.ClusterID, TokenHash: hashToken(token), Models: row.Models,
			ExpiresAt: expires, PreviousTokenHash: previousHash, PreviousExpiresAt: previousExpires, RotatedAt: &now}, now); err != nil {
			return err
		}
		out = RenewedCredential{Token: token, ExpiresAt: jsontime.InstantAt(expires)}
		return nil
	})
	return out, err
}

// ModelAccessList 는 커넥터 모델과 공개 여부다 (Kotlin GetServingModelAccessService).
func (s *Service) ModelAccessList(ctx context.Context, clusterID, userID uuid.UUID) ([]ModelAccess, error) {
	q := store.New(s.db)
	if err := requireAdmin(ctx, q, clusterID, userID); err != nil {
		return nil, err
	}
	excluded, err := disabledModels(ctx, q, clusterID)
	if err != nil {
		return nil, err
	}
	c, err := findCredential(ctx, q, clusterID)
	if err != nil {
		return nil, err
	}
	out := []ModelAccess{}
	if c != nil {
		for _, m := range jsonList(c.Models) {
			out = append(out, ModelAccess{ID: m, Enabled: !excluded[m]})
		}
	}
	return out, nil
}

// SetModelAccess 는 커넥터 모델 하나를 켜거나 끈다 (Kotlin UpdateServingModelAccessService).
func (s *Service) SetModelAccess(ctx context.Context, clusterID, userID uuid.UUID, model string, enabled bool) error {
	return s.tx(ctx, func(q *store.Queries) error {
		if err := requireAdmin(ctx, q, clusterID, userID); err != nil {
			return err
		}
		if err := lockCluster(ctx, q, clusterID); err != nil {
			return err
		}
		c, err := findCredential(ctx, q, clusterID)
		if err != nil {
			return err
		}
		if c == nil {
			return ErrEndpointNotConfigured
		}
		if !contains(jsonList(c.Models), model) {
			return ErrModelNotRegistered
		}
		return setEnabled(ctx, q, clusterID, model, enabled, s.now())
	})
}

func setEnabled(ctx context.Context, q *store.Queries, clusterID uuid.UUID, model string, enabled bool, now time.Time) error {
	if enabled {
		return q.EnableServingModel(ctx, store.EnableServingModelParams{ClusterID: clusterID, Model: model})
	}
	return q.DisableServingModel(ctx, store.DisableServingModelParams{ClusterID: clusterID, Model: model, UpdatedAt: now})
}

// gatewayModels 는 게이트웨이가 키로 열어 줄 모델이다 (Kotlin GatewayKeyPermission.models).
// 커넥터가 있으면 만료 전 커넥터의 켠 모델, 없으면 카운터 주소의 켠 모델.
func (s *Service) gatewayModels(ctx context.Context, q *store.Queries, clusterID uuid.UUID, now time.Time) ([]string, error) {
	c, err := findCredential(ctx, q, clusterID)
	if err != nil {
		return nil, err
	}
	excluded, err := disabledModels(ctx, q, clusterID)
	if err != nil {
		return nil, err
	}
	var source []string
	if c != nil {
		if !c.ExpiresAt.After(now) {
			return []string{}, nil
		}
		source = jsonList(c.Models)
	} else {
		e, err := q.GetServingEndpoint(ctx, clusterID)
		if errors.Is(err, pgx.ErrNoRows) {
			return []string{}, nil
		} else if err != nil {
			return nil, err
		}
		source = jsonList(e.Models)
	}
	out := []string{}
	for _, m := range source {
		if !excluded[m] {
			out = append(out, m)
		}
	}
	return out, nil
}
