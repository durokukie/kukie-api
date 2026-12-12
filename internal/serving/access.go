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

// 권한 상태 (Kotlin ServingAccessStatus)
const (
	StatusPending  = "PENDING"
	StatusActive   = "ACTIVE"
	StatusDeclined = "DECLINED"
	StatusRevoked  = "REVOKED"
	StatusExpired  = "EXPIRED"
)

// AccessResponse 는 Kotlin ServingAccessResponse 다.
type AccessResponse struct {
	ID                  uuid.UUID         `json:"id"`
	Email               string            `json:"email"`
	UserID              *uuid.UUID        `json:"userId"`
	Status              string            `json:"status" enum:"PENDING,ACTIVE,DECLINED,REVOKED,EXPIRED"`
	InvitationExpiresAt jsontime.DateTime `json:"invitationExpiresAt"`
}

// AccessPage 는 Kotlin ServingAccessPageResponse 다.
type AccessPage struct {
	Content       []AccessResponse `json:"content"`
	Page          int              `json:"page"`
	Size          int              `json:"size"`
	TotalElements int64            `json:"totalElements"`
	TotalPages    int              `json:"totalPages"`
}

// MyCluster 는 Kotlin MyServingClusterResponse 다.
type MyCluster struct {
	AccessID     uuid.UUID `json:"accessId"`
	ClusterID    uuid.UUID `json:"clusterId"`
	ClusterName  string    `json:"clusterName"`
	ProviderName string    `json:"providerName"`
}

// Invitation 은 Kotlin ServingInvitationResponse 다.
type Invitation struct {
	ID           uuid.UUID         `json:"id"`
	ClusterID    uuid.UUID         `json:"clusterId"`
	ClusterName  string            `json:"clusterName"`
	ProviderName string            `json:"providerName"`
	ExpiresAt    jsontime.DateTime `json:"expiresAt"`
}

// statusAt 은 만료된 PENDING 을 EXPIRED 로 본다 (Kotlin ServingAccess.statusAt).
func statusAt(a store.TblServingAccess, now time.Time) string {
	if a.Status == StatusPending && !a.InvitationExpiresAt.After(now) {
		return StatusExpired
	}
	return a.Status
}

func accessResponse(a store.TblServingAccess, now time.Time) AccessResponse {
	return AccessResponse{ID: a.ID, Email: a.Email, UserID: a.UserID, Status: statusAt(a, now), InvitationExpiresAt: jsontime.At(a.InvitationExpiresAt)}
}

// Invite 는 이메일로 초대한다 (Kotlin InviteServingUserService). 만료된 초대가 있으면 EXPIRED 로 닫고 새로 만든다. 7일 동안 받을 수 있다.
func (s *Service) Invite(ctx context.Context, clusterID, userID uuid.UUID, email string) (AccessResponse, error) {
	var out AccessResponse
	err := s.tx(ctx, func(q *store.Queries) error {
		if err := lockCluster(ctx, q, clusterID); err != nil {
			return err
		}
		if err := requireAdmin(ctx, q, clusterID, userID); err != nil {
			return err
		}
		now := s.now()
		email := normalizeEmail(email)
		existing, err := q.GetLiveServingAccess(ctx, store.GetLiveServingAccessParams{ClusterID: clusterID, Email: email})
		switch {
		case err == nil:
			if statusAt(existing, now) != StatusExpired {
				return ErrAccessAlreadyExists
			}
			if err := q.SetServingAccessStatus(ctx, store.SetServingAccessStatusParams{ID: existing.ID, Status: StatusExpired,
				UserID: existing.UserID, UpdatedAt: now}); err != nil {
				return err
			}
		case !errors.Is(err, pgx.ErrNoRows):
			return err
		}
		a, err := q.InsertServingAccess(ctx, store.InsertServingAccessParams{ID: uuid.Must(uuid.NewV7()), ClusterID: clusterID, Email: email,
			InvitedBy: userID, InvitationExpiresAt: now.AddDate(0, 0, 7), CreatedAt: now})
		if err != nil {
			return err
		}
		out = accessResponse(a, now)
		return nil
	})
	return out, err
}

// Accept 는 내 이메일로 온 초대를 받는다 (Kotlin AcceptServingInvitationService·ServingAccess.accept).
func (s *Service) Accept(ctx context.Context, accessID, userID uuid.UUID) error {
	return s.tx(ctx, func(q *store.Queries) error {
		a, err := lockAccess(ctx, q, accessID, nil)
		if err != nil {
			return err
		}
		email, err := s.userEmail(ctx, q, userID)
		if err != nil {
			return err
		}
		now := s.now()
		if err := requirePendingOwner(a, email, now); err != nil {
			return err
		}
		return q.SetServingAccessStatus(ctx, store.SetServingAccessStatusParams{ID: a.ID, Status: StatusActive, UserID: &userID, UpdatedAt: now})
	})
}

// Decline 은 초대를 거절한다 (Kotlin DeclineServingInvitationService).
func (s *Service) Decline(ctx context.Context, accessID, userID uuid.UUID) error {
	return s.tx(ctx, func(q *store.Queries) error {
		a, err := lockAccess(ctx, q, accessID, nil)
		if err != nil {
			return err
		}
		email, err := s.userEmail(ctx, q, userID)
		if err != nil {
			return err
		}
		now := s.now()
		if err := requirePendingOwner(a, email, now); err != nil {
			return err
		}
		return q.SetServingAccessStatus(ctx, store.SetServingAccessStatusParams{ID: a.ID, Status: StatusDeclined, UserID: a.UserID, UpdatedAt: now})
	})
}

func requirePendingOwner(a store.TblServingAccess, email string, now time.Time) error {
	if a.Email != email {
		return ErrAccessNotFound
	}
	if a.Status != StatusPending {
		return ErrAccessNotActive
	}
	if !a.InvitationExpiresAt.After(now) {
		return ErrInvitationExpired
	}
	return nil
}

// Revoke 는 관리자가 초대·권한을 거둔다 (Kotlin RevokeServingAccessService). PENDING·ACTIVE 만.
func (s *Service) Revoke(ctx context.Context, clusterID, accessID, userID uuid.UUID) error {
	return s.tx(ctx, func(q *store.Queries) error {
		if err := lockCluster(ctx, q, clusterID); err != nil {
			return err
		}
		if err := requireAdmin(ctx, q, clusterID, userID); err != nil {
			return err
		}
		a, err := lockAccess(ctx, q, accessID, &clusterID)
		if err != nil {
			return err
		}
		if a.Status != StatusPending && a.Status != StatusActive {
			return ErrAccessNotActive
		}
		return q.SetServingAccessStatus(ctx, store.SetServingAccessStatusParams{ID: a.ID, Status: StatusRevoked, UserID: a.UserID, UpdatedAt: s.now()})
	})
}

// Accesses 는 클러스터의 초대·권한을 최근 것부터 준다 (Kotlin GetServingAccessesService).
func (s *Service) Accesses(ctx context.Context, clusterID, userID uuid.UUID, page, size int) (AccessPage, error) {
	limit, offset, err := pageArgs(page, size)
	if err != nil {
		return AccessPage{}, err
	}
	q := store.New(s.db)
	if err := requireAdmin(ctx, q, clusterID, userID); err != nil {
		return AccessPage{}, err
	}
	now := s.now()
	rows, err := q.ListServingAccessesByCluster(ctx, store.ListServingAccessesByClusterParams{ClusterID: clusterID, Limit: limit, Offset: offset})
	if err != nil {
		return AccessPage{}, err
	}
	total, err := q.CountServingAccessesByCluster(ctx, clusterID)
	if err != nil {
		return AccessPage{}, err
	}
	out := AccessPage{Content: make([]AccessResponse, 0, len(rows)), Page: page, Size: size, TotalElements: total, TotalPages: totalPages(total, size)}
	for _, a := range rows {
		out.Content = append(out.Content, accessResponse(a, now))
	}
	return out, nil
}

// MyClusters 는 내가 쓸 수 있는 클러스터다 (Kotlin GetMyServingClustersService).
func (s *Service) MyClusters(ctx context.Context, userID uuid.UUID) ([]MyCluster, error) {
	rows, err := store.New(s.db).ListMyServingClusters(ctx, &userID)
	if err != nil {
		return nil, err
	}
	out := make([]MyCluster, 0, len(rows))
	for _, r := range rows {
		out = append(out, MyCluster{AccessID: r.AccessID, ClusterID: r.ClusterID, ClusterName: r.ClusterName, ProviderName: r.ProviderName})
	}
	return out, nil
}

// MyInvitations 는 내 이메일로 온 만료 전 초대다 (Kotlin GetMyServingInvitationsService).
func (s *Service) MyInvitations(ctx context.Context, userID uuid.UUID) ([]Invitation, error) {
	q := store.New(s.db)
	email, err := s.userEmail(ctx, q, userID)
	if err != nil {
		return nil, err
	}
	rows, err := q.ListMyServingInvitations(ctx, store.ListMyServingInvitationsParams{Email: email, InvitationExpiresAt: s.now()})
	if err != nil {
		return nil, err
	}
	out := make([]Invitation, 0, len(rows))
	for _, r := range rows {
		out = append(out, Invitation{ID: r.ID, ClusterID: r.ClusterID, ClusterName: r.ClusterName, ProviderName: r.ProviderName,
			ExpiresAt: jsontime.At(r.InvitationExpiresAt)})
	}
	return out, nil
}
