package serving

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/durokukie/kukie-api/internal/jsontime"
	"github.com/durokukie/kukie-api/internal/store"
)

// InfoResponse 는 Kotlin ServingInfoResponse 다.
type InfoResponse struct {
	Configured                bool              `json:"configured"`
	APIBaseURL                *string           `json:"apiBaseUrl"`
	Models                    []string          `json:"models"`
	Limits                    Limits            `json:"limits"`
	ConnectionMode            string            `json:"connectionMode" enum:"UNCONFIGURED,HTTPS_COUNTER,CONNECTOR"`
	ConnectionStatus          string            `json:"connectionStatus" enum:"UNKNOWN,EXPIRED,OFFLINE,CONNECTED"`
	ModelsCheckedAt           *jsontime.Instant `json:"modelsCheckedAt"`
	ModelStatuses             []ModelStatus     `json:"modelStatuses"`
	ModelStatusValidForSecond int64             `json:"modelStatusValidForSeconds"`
}

// ModelStatus 는 Kotlin ServingModelStatus 다.
type ModelStatus struct {
	ID      string `json:"id"`
	State   string `json:"state" enum:"AVAILABLE,UNAVAILABLE,UNKNOWN"`
	Enabled bool   `json:"enabled"`
}

// Limits 는 Kotlin ServingLimits 다.
type Limits struct {
	ConcurrentPerKeyPerInstance int   `json:"concurrentPerKeyPerInstance"`
	TotalSeconds                int64 `json:"totalSeconds"`
	IdleSeconds                 int64 `json:"idleSeconds"`
	MaxKeys                     int   `json:"maxKeys"`
	DefaultExpiryDays           int   `json:"defaultExpiryDays"`
	MaxExpiryDays               int   `json:"maxExpiryDays"`
	TokenBudgetSupported        bool  `json:"tokenBudgetSupported"`
}

// AdminInfo 는 관리자가 보는 서빙 상태다 (Kotlin GetAdminServingInfoService). 끈 모델도 보인다.
func (s *Service) AdminInfo(ctx context.Context, clusterID, userID uuid.UUID) (InfoResponse, error) {
	var out InfoResponse
	err := s.readTx(ctx, func(q *store.Queries) error {
		if err := requireAdmin(ctx, q, clusterID, userID); err != nil {
			return err
		}
		var err error
		out, err = s.info(ctx, q, clusterID, true)
		return err
	})
	return out, err
}

// MyInfo 는 초대받은 사람이 보는 서빙 상태다 (Kotlin GetMyServingInfoService). 켠 모델만.
func (s *Service) MyInfo(ctx context.Context, accessID, userID uuid.UUID) (InfoResponse, error) {
	var out InfoResponse
	err := s.readTx(ctx, func(q *store.Queries) error {
		a, err := requireActive(ctx, q, accessID, userID)
		if err != nil {
			return err
		}
		out, err = s.info(ctx, q, a.ClusterID, false)
		return err
	})
	return out, err
}

// info 는 Kotlin ServingInfo.of 다.
func (s *Service) info(ctx context.Context, q *store.Queries, clusterID uuid.UUID, includeDisabled bool) (InfoResponse, error) {
	var apiBase *string
	if s.settings.PublicAPIBaseURL != "" {
		apiBase = &s.settings.PublicAPIBaseURL
	}
	limits := Limits{ConcurrentPerKeyPerInstance: s.settings.MaxConnectionsPerKey, TotalSeconds: s.settings.TotalSeconds, IdleSeconds: s.settings.IdleSeconds,
		MaxKeys: maxKeys, DefaultExpiryDays: defaultExpiryDays, MaxExpiryDays: maxExpiryDays}
	excluded, err := disabledModels(ctx, q, clusterID)
	if err != nil {
		return InfoResponse{}, err
	}
	credential, err := findCredential(ctx, q, clusterID)
	if err != nil {
		return InfoResponse{}, err
	}
	if credential != nil {
		now := s.now()
		active := credential.ExpiresAt.After(now)
		var observed *store.TblConnectorModelStatus
		if st, err := q.GetConnectorModelStatus(ctx, clusterID); err == nil {
			if active && st.TokenHash == credential.TokenHash && st.ReceivedAt.After(now.Add(-statusFreshness)) {
				observed = &st
			}
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return InfoResponse{}, err
		}
		var checked *time.Time
		if observed != nil && observed.CheckedAt != nil && observed.CheckedAt.After(now.Add(-statusFreshness)) && !observed.CheckedAt.After(now.Add(statusFutureLeeway)) {
			checked = observed.CheckedAt
		}
		connection := "CONNECTED"
		switch {
		case !active:
			connection = "EXPIRED"
		case observed == nil:
			connection = "UNKNOWN"
		case !observed.Connected:
			connection = "OFFLINE"
		}
		models := []string{}
		for _, m := range jsonList(credential.Models) {
			if includeDisabled || !excluded[m] {
				models = append(models, m)
			}
		}
		states := make([]ModelStatus, 0, len(models))
		for _, name := range models {
			state := "UNAVAILABLE"
			switch {
			case !active || connection == "OFFLINE":
			case connection != "CONNECTED" || checked == nil:
				state = "UNKNOWN"
			case contains(jsonList(observed.ReadyModels), name):
				state = "AVAILABLE"
			}
			states = append(states, ModelStatus{ID: name, State: state, Enabled: !excluded[name]})
		}
		var valid int64
		if observed != nil && observed.Connected && checked != nil {
			valid = min(45-max(0, seconds(now.Sub(*checked))), 45-max(0, seconds(now.Sub(observed.ReceivedAt))))
			valid = max(0, min(45, valid))
		}
		return InfoResponse{Configured: active, APIBaseURL: apiBase, Models: models, Limits: limits, ConnectionMode: "CONNECTOR",
			ConnectionStatus: connection, ModelsCheckedAt: jsontime.InstantPtr(checked), ModelStatuses: states, ModelStatusValidForSecond: valid}, nil
	}
	e, err := q.GetServingEndpoint(ctx, clusterID)
	configured := err == nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return InfoResponse{}, err
	}
	models := []string{}
	if configured {
		for _, m := range jsonList(e.Models) {
			if includeDisabled || !excluded[m] {
				models = append(models, m)
			}
		}
	}
	mode := "UNCONFIGURED"
	if configured {
		mode = "HTTPS_COUNTER"
	}
	states := make([]ModelStatus, 0, len(models))
	for _, m := range models {
		states = append(states, ModelStatus{ID: m, State: "UNKNOWN", Enabled: !excluded[m]})
	}
	return InfoResponse{Configured: configured, APIBaseURL: apiBase, Models: models, Limits: limits, ConnectionMode: mode,
		ConnectionStatus: "UNKNOWN", ModelStatuses: states}, nil
}

// seconds 는 Java Duration.getSeconds 다 (내림).
func seconds(d time.Duration) int64 {
	s := int64(d / time.Second)
	if d < 0 && d%time.Second != 0 {
		s--
	}
	return s
}
