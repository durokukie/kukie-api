// Package cluster 는 팀이 등록한 쿠버네티스 클러스터다.
//
// 4단계에서는 읽기·이름과 namespace 바꾸기·삭제만 옮겼다 (Kotlin ClusterController 의 일부).
// kubeconfig 등록·바꾸기, EKS·OKE 연결, setup 은 5단계에서 옮긴다.
package cluster

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/durokukie/kukie-api/internal/apperr"
	"github.com/durokukie/kukie-api/internal/jsontime"
	"github.com/durokukie/kukie-api/internal/store"
	"github.com/durokukie/kukie-api/internal/team"
)

// Kotlin ClusterErrorCode 중 이번에 쓰는 것. NOT_FOUND 는 코드가 전역 NOT_FOUND 와 같고 메시지만 다르다.
var (
	ErrNotFound                 = apperr.New(http.StatusNotFound, "NOT_FOUND", "존재하지 않는 클러스터입니다.")
	ErrNothingToUpdate          = apperr.New(http.StatusBadRequest, "NOTHING_TO_UPDATE", "바꿀 내용이 없습니다.")
	ErrNameTaken                = apperr.New(http.StatusConflict, "CLUSTER_NAME_TAKEN", "같은 이름의 클러스터가 이미 있습니다.")
	ErrAlreadyRegistered        = apperr.New(http.StatusConflict, "CLUSTER_ALREADY_REGISTERED", "이 팀에 같은 클러스터와 namespace 가 이미 등록되어 있습니다.")
	ErrInUse                    = apperr.New(http.StatusConflict, "CLUSTER_IN_USE", "이 클러스터를 쓰는 대화가 있어 삭제할 수 없습니다.")
	ErrHasActiveRun             = apperr.New(http.StatusConflict, "CLUSTER_HAS_ACTIVE_RUN", "이 클러스터의 대화에 아직 끝나지 않은 요청이 있어 삭제할 수 없습니다. 요청이 끝난 뒤 다시 시도해 주세요.")
	ErrProviderMismatch         = apperr.New(http.StatusBadRequest, "CLUSTER_PROVIDER_MISMATCH", "EKS 클러스터는 kubeconfig 나 namespace 를 바꿀 수 없습니다. 다시 등록해 주세요.")
	ErrOkeKubeconfigUnchangable = apperr.New(http.StatusBadRequest, "CLUSTER_PROVIDER_MISMATCH", "Oracle 계정으로 연결한 OKE 클러스터는 kubeconfig 를 바꿀 수 없습니다. 다시 등록해 주세요.")
	// kubeconfig 바꾸기는 5단계에서 옮긴다. Kotlin 에는 없는 코드라 화면은 일반 오류로 보여 준다.
	ErrKubeconfigNotPorted = apperr.New(http.StatusNotImplemented, "NOT_IMPLEMENTED", "kubeconfig 바꾸기는 아직 이 서버로 옮기지 않았습니다.")
)

// 유니크 제약 이름 (Flyway V7·V35)
const (
	nameUnique   = "uk_cluster_team_name"
	targetUnique = "uk_cluster_team_api_server_namespace"
)

// ClusterResponse 는 Kotlin ClusterResponse 와 같은 모양이다. 자격 정보(credential·caData)는 내보내지 않는다.
type ClusterResponse struct {
	ID                  uuid.UUID          `json:"id"`
	TeamID              uuid.UUID          `json:"teamId"`
	RegisteredBy        uuid.UUID          `json:"registeredBy"`
	Name                string             `json:"name"`
	Provider            string             `json:"provider" enum:"GENERIC,EKS,OKE"`
	APIServer           string             `json:"apiServer"`
	Context             string             `json:"context"`
	Namespace           string             `json:"namespace"`
	Fingerprint         string             `json:"fingerprint"`
	Status              string             `json:"status" enum:"connected,disconnected,auth_expired"`
	Insecure            bool               `json:"insecure"`
	LastCheckedAt       *jsontime.DateTime `json:"lastCheckedAt"`
	HasGPU              *bool              `json:"hasGpu" doc:"null 은 아직 모른다 (노드 읽기 권한이 없으면 계속 null)"`
	AccessLevel         *string            `json:"accessLevel" enum:"full,limited" doc:"EKS 에 붙은 권한 레벨. kubeconfig 클러스터는 null"`
	AccessLevelFailedAt *jsontime.DateTime `json:"accessLevelFailedAt" doc:"스택의 레벨로 바꿔 붙이지 못한 때. 문제가 없으면 null"`
	CreatedAt           jsontime.DateTime  `json:"createdAt"`
	UpdatedAt           jsontime.DateTime  `json:"updatedAt"`
}

func response(c store.TblCluster) ClusterResponse {
	return ClusterResponse{
		ID: c.ID, TeamID: c.TeamID, RegisteredBy: c.RegisteredBy, Name: c.Name, Provider: c.Provider,
		APIServer: c.ApiServer, Context: c.ContextName, Namespace: c.DefaultNamespace, Fingerprint: c.Fingerprint,
		Status: c.Status, Insecure: c.Insecure, LastCheckedAt: jsontime.Ptr(c.LastCheckedAt), HasGPU: c.HasGpu,
		AccessLevel: c.AccessLevel, AccessLevelFailedAt: jsontime.Ptr(c.AccessLevelFailedAt),
		CreatedAt: jsontime.At(c.CreatedAt), UpdatedAt: jsontime.At(c.UpdatedAt),
	}
}

// Service 는 클러스터 읽기·바꾸기·삭제다.
type Service struct {
	db     *pgxpool.Pool
	logger *slog.Logger
	now    func() time.Time
}

// NewService 를 만든다.
func NewService(db *pgxpool.Pool, logger *slog.Logger) *Service {
	return &Service{db: db, logger: logger, now: func() time.Time { return time.Now().UTC() }}
}

// readable 은 그 클러스터를 볼 수 있는지 본다 (Kotlin ClusterPermission.requireReadable).
// 남의 팀 클러스터는 없는 것과 같게 404 다.
func readable(ctx context.Context, q *store.Queries, clusterID, userID uuid.UUID) (store.TblCluster, error) {
	c, err := q.GetCluster(ctx, clusterID)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrNotFound
	}
	if err != nil {
		return c, err
	}
	if _, err := team.RequireMember(ctx, q, c.TeamID, userID); errors.Is(err, team.ErrNotTeamMember) {
		return c, ErrNotFound
	} else if err != nil {
		return c, err
	}
	return c, nil
}

// writable 은 볼 수 있고 그 팀 관리자인지 본다 (Kotlin requireWritable).
func writable(ctx context.Context, q *store.Queries, clusterID, userID uuid.UUID) (store.TblCluster, error) {
	c, err := readable(ctx, q, clusterID, userID)
	if err != nil {
		return c, err
	}
	return c, team.RequireAdmin(ctx, q, c.TeamID, userID)
}

// List 는 클러스터 목록이다. teamID 가 없으면 내가 멤버인 모든 팀의 클러스터, 있으면 그 팀 것만 (멤버가 아니면 403).
func (s *Service) List(ctx context.Context, userID uuid.UUID, teamID *uuid.UUID) ([]ClusterResponse, error) {
	q := store.New(s.db)
	var (
		cs  []store.TblCluster
		err error
	)
	if teamID == nil {
		cs, err = q.ListClustersVisibleTo(ctx, userID)
	} else {
		if _, err := team.RequireMember(ctx, q, *teamID, userID); err != nil {
			return nil, err
		}
		cs, err = q.ListClustersByTeam(ctx, *teamID)
	}
	if err != nil {
		return nil, err
	}
	out := make([]ClusterResponse, 0, len(cs))
	for _, c := range cs {
		out = append(out, response(c))
	}
	return out, nil
}

// Get 은 클러스터 하나다.
func (s *Service) Get(ctx context.Context, clusterID, userID uuid.UUID) (ClusterResponse, error) {
	c, err := readable(ctx, store.New(s.db), clusterID, userID)
	return response(c), err
}

// ConversationCount 는 이 클러스터를 쓰는 대화 수다 (삭제 확인 창이 쓴다). 관리자만.
func (s *Service) ConversationCount(ctx context.Context, clusterID, userID uuid.UUID) (int64, error) {
	q := store.New(s.db)
	c, err := writable(ctx, q, clusterID, userID)
	if err != nil {
		return 0, err
	}
	return q.CountChatSessionsByCluster(ctx, c.ID)
}

// Update 는 이름·기본 namespace 를 바꾼다. 둘 다 nil 이면 400 NOTHING_TO_UPDATE.
// kubeconfig 를 바꾸는 요청은 5단계에서 옮긴다.
func (s *Service) Update(ctx context.Context, clusterID, userID uuid.UUID, name, namespace *string, kubeconfig bool) (ClusterResponse, error) {
	var out ClusterResponse
	err := pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{}, func(tx pgx.Tx) error {
		q := store.New(tx)
		c, err := writable(ctx, q, clusterID, userID)
		if err != nil {
			return err
		}
		if name == nil && namespace == nil && !kubeconfig {
			return ErrNothingToUpdate
		}
		// EKS 접근 정책은 등록한 namespace 에만 붙어 있어 연결 정보와 namespace 를 바꾸면 접속이 끊긴다
		if c.Provider == "EKS" && (kubeconfig || namespace != nil) {
			return ErrProviderMismatch
		}
		// OKE 는 Oracle 계정 연결로 토큰을 만들므로 kubeconfig 로 바꾸면 연결이 끊긴다
		if c.Provider == "OKE" && kubeconfig {
			return ErrOkeKubeconfigUnchangable
		}
		if kubeconfig {
			return ErrKubeconfigNotPorted
		}

		newName, newNS := c.Name, c.DefaultNamespace
		if name != nil {
			newName = *name
		}
		if namespace != nil {
			newNS = *namespace
		}
		taken, err := q.ExistsOtherClusterTarget(ctx, store.ExistsOtherClusterTargetParams{
			TeamID: c.TeamID, ApiServer: c.ApiServer, DefaultNamespace: newNS, ID: c.ID,
		})
		if err != nil {
			return err
		}
		if taken {
			return ErrAlreadyRegistered
		}
		updated, err := q.UpdateClusterNameAndNamespace(ctx, store.UpdateClusterNameAndNamespaceParams{
			ID: c.ID, Name: newName, DefaultNamespace: newNS, UpdatedAt: s.now(),
		})
		if err != nil {
			return uniqueToDomain(err)
		}
		out = response(updated)
		return nil
	})
	return out, err
}

func uniqueToDomain(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		switch pgErr.ConstraintName {
		case nameUnique:
			return ErrNameTaken
		case targetUnique:
			return ErrAlreadyRegistered
		}
	}
	return err
}

// Delete 는 클러스터를 지운다. 쓰는 대화가 있으면 deleteConversations 일 때만 함께 지운다.
// 요청 시작·갱신과 같은 순서(클러스터 → 방 → run → 계획)로 잠가 그사이 새 요청이 끼지 못하게 한다.
func (s *Service) Delete(ctx context.Context, clusterID, userID uuid.UUID, deleteConversations bool) error {
	q := store.New(s.db)
	c, err := writable(ctx, q, clusterID, userID)
	if err != nil {
		return err
	}
	err = pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{}, func(tx pgx.Tx) error {
		q := store.New(tx)
		if _, err := q.LockClusterID(ctx, clusterID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		sessions, err := q.LockChatSessionIDsByCluster(ctx, clusterID)
		if err != nil {
			return err
		}
		if len(sessions) > 0 {
			if !deleteConversations {
				return ErrInUse
			}
			active, err := q.ExistsActiveRunInSessions(ctx, sessions)
			if err != nil {
				return err
			}
			if active {
				return ErrHasActiveRun
			}
			for _, del := range []func(context.Context, uuid.UUID) error{
				q.DeleteActionPlansByCluster, q.DeleteChatRunsByCluster, q.DeleteChatSessionsByCluster,
			} {
				if err := del(ctx, clusterID); err != nil {
					return err
				}
			}
		}
		if err := q.DeleteReportsByCluster(ctx, clusterID); err != nil {
			return err
		}
		return q.DeleteCluster(ctx, clusterID)
	})
	if err != nil {
		return err
	}
	if c.Provider == "EKS" {
		// Kotlin 은 여기서 고객 EKS 의 access entry 를 정리한다(실패해도 삭제는 막지 않는다). 5단계에서 옮긴다
		s.logger.WarnContext(ctx, "EKS access entry 정리는 아직 옮기지 않았습니다. 고객 EKS 에 Kukie 접근 항목이 남습니다", "cluster", clusterID)
	}
	return nil
}

// trimToNil 은 Kotlin 의 trim()?.ifEmpty { null } 이다.
func trimToNil(s *string) *string {
	if s == nil {
		return nil
	}
	t := strings.TrimSpace(*s)
	if t == "" {
		return nil
	}
	return &t
}

func trim(s string) string { return strings.TrimSpace(s) }
