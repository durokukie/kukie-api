// Package cluster 는 팀이 등록한 쿠버네티스 클러스터다.
//
// 옮긴 것: 읽기, kubeconfig 등록·바꾸기, 이름·namespace 바꾸기, 삭제 (Kotlin ClusterController), setup,
// AWS 계정 연결·EKS 등록 (aws.go), OCI Cloud Shell 한 줄 OKE 연결 (okeinstall.go).
// 아직: 클러스터를 지울 때의 EKS access entry 정리, GPU 노드·서빙.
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

// Service 는 클러스터 등록·읽기·바꾸기·삭제다.
type Service struct {
	db     *pgxpool.Pool
	logger *slog.Logger
	cipher *Cipher
	addrs  *AddressChecker
	now    func() time.Time
}

// NewService 를 만든다.
func NewService(db *pgxpool.Pool, logger *slog.Logger, cipher *Cipher, addrs *AddressChecker) *Service {
	return &Service{db: db, logger: logger, cipher: cipher, addrs: addrs, now: func() time.Time { return time.Now().UTC() }}
}

// RegisterInput 은 등록 요청이다 (Kotlin RegisterClusterCommand). 문자열은 handler 가 이미 다듬었다.
type RegisterInput struct {
	UserID, TeamID     uuid.UUID
	Name, Kubeconfig   string
	Context, Namespace string // 비면 kubeconfig 의 값
}

// Register 는 kubeconfig 로 클러스터를 등록한다. 팀 관리자만.
// kubeconfig 검사가 DNS 를 기다리는 동안 DB 연결을 쥐지 않게 트랜잭션을 걸지 않는다 (Kotlin 과 같다).
func (s *Service) Register(ctx context.Context, in RegisterInput) (ClusterResponse, error) {
	q := store.New(s.db)
	if err := team.RequireAdmin(ctx, q, in.TeamID, in.UserID); err != nil {
		return ClusterResponse{}, err
	}
	k, err := ParseKubeconfig(ctx, in.Kubeconfig, in.Context, s.addrs)
	if err != nil {
		return ClusterResponse{}, err
	}
	namespace := in.Namespace
	if namespace == "" {
		namespace = k.Namespace
	}
	taken, err := q.ExistsOtherClusterTarget(ctx, store.ExistsOtherClusterTargetParams{
		TeamID: in.TeamID, ApiServer: k.APIServer, DefaultNamespace: namespace, ID: uuid.Nil,
	})
	if err != nil {
		return ClusterResponse{}, err
	}
	if taken {
		return ClusterResponse{}, ErrAlreadyRegistered
	}
	sealed, err := s.cipher.Encrypt(k.Credential)
	if err != nil {
		return ClusterResponse{}, err
	}
	c, err := q.CreateCluster(ctx, store.CreateClusterParams{
		ID: uuid.Must(uuid.NewV7()), TeamID: in.TeamID, RegisteredBy: in.UserID, Name: in.Name,
		ApiServer: k.APIServer, CaData: k.CAData, Insecure: k.Insecure, Credential: sealed,
		ContextName: k.ContextName, DefaultNamespace: namespace, Fingerprint: Fingerprint(k.APIServer, k.CAData),
		CreatedAt: s.now(),
	})
	if err != nil {
		return ClusterResponse{}, uniqueToDomain(err)
	}
	return response(c), nil
}

// Readable 은 그 클러스터를 볼 수 있는지 본다 (Kotlin ClusterPermission.requireReadable).
// 남의 팀 클러스터는 없는 것과 같게 404 다.
func Readable(ctx context.Context, q *store.Queries, clusterID, userID uuid.UUID) (store.TblCluster, error) {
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

// Writable 은 볼 수 있고 그 팀 관리자인지 본다 (Kotlin requireWritable).
func Writable(ctx context.Context, q *store.Queries, clusterID, userID uuid.UUID) (store.TblCluster, error) {
	c, err := Readable(ctx, q, clusterID, userID)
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
	c, err := Readable(ctx, store.New(s.db), clusterID, userID)
	return response(c), err
}

// ConversationCount 는 이 클러스터를 쓰는 대화 수다 (삭제 확인 창이 쓴다). 관리자만.
func (s *Service) ConversationCount(ctx context.Context, clusterID, userID uuid.UUID) (int64, error) {
	q := store.New(s.db)
	c, err := Writable(ctx, q, clusterID, userID)
	if err != nil {
		return 0, err
	}
	return q.CountChatSessionsByCluster(ctx, c.ID)
}

// Update 는 이름·기본 namespace·kubeconfig(접속 대상과 자격 정보)를 바꾼다. 셋 다 없으면 400 NOTHING_TO_UPDATE.
// kubeconfig 를 바꾸면 상태는 disconnected, GPU 여부는 모름으로 돌아간다. context 이름은 대화마다 복사해 두므로 그대로 둔다.
func (s *Service) Update(ctx context.Context, clusterID, userID uuid.UUID, name, namespace, kubeconfigText *string, kubeContext string) (ClusterResponse, error) {
	kubeconfig := kubeconfigText != nil
	// 권한·종류 검사를 먼저 하고, kubeconfig 검사(DNS)는 트랜잭션 밖에서 한다.
	// 그사이 바뀐 값을 덮지 않게 트랜잭션에서 다시 읽어 고친다 (Kotlin 과 같다).
	current, err := Writable(ctx, store.New(s.db), clusterID, userID)
	if err != nil {
		return ClusterResponse{}, err
	}
	if name == nil && namespace == nil && !kubeconfig {
		return ClusterResponse{}, ErrNothingToUpdate
	}
	if current.Provider == "EKS" && (kubeconfig || namespace != nil) {
		return ClusterResponse{}, ErrProviderMismatch
	}
	if current.Provider == "OKE" && kubeconfig {
		return ClusterResponse{}, ErrOkeKubeconfigUnchangable
	}
	var parsed *Kubeconfig
	if kubeconfig {
		k, err := ParseKubeconfig(ctx, *kubeconfigText, kubeContext, s.addrs)
		if err != nil {
			return ClusterResponse{}, err
		}
		parsed = &k
	}

	var out ClusterResponse
	err = pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{}, func(tx pgx.Tx) error {
		q := store.New(tx)
		c, err := Writable(ctx, q, clusterID, userID)
		if err != nil {
			return err
		}
		// EKS 접근 정책은 등록한 namespace 에만 붙어 있어 연결 정보와 namespace 를 바꾸면 접속이 끊긴다.
		// OKE 는 Oracle 계정 연결로 토큰을 만들므로 kubeconfig 로 바꾸면 연결이 끊긴다. (위에서 이미 봤지만 그사이 바뀌었을 수 있다)
		if c.Provider == "EKS" && (kubeconfig || namespace != nil) {
			return ErrProviderMismatch
		}
		if c.Provider == "OKE" && kubeconfig {
			return ErrOkeKubeconfigUnchangable
		}

		newName, newNS, apiServer := c.Name, c.DefaultNamespace, c.ApiServer
		if name != nil {
			newName = *name
		}
		if namespace != nil {
			newNS = *namespace
		}
		if parsed != nil {
			apiServer = parsed.APIServer
		}
		taken, err := q.ExistsOtherClusterTarget(ctx, store.ExistsOtherClusterTargetParams{
			TeamID: c.TeamID, ApiServer: apiServer, DefaultNamespace: newNS, ID: c.ID,
		})
		if err != nil {
			return err
		}
		if taken {
			return ErrAlreadyRegistered
		}
		var updated store.TblCluster
		if parsed == nil {
			updated, err = q.UpdateClusterNameAndNamespace(ctx, store.UpdateClusterNameAndNamespaceParams{
				ID: c.ID, Name: newName, DefaultNamespace: newNS, UpdatedAt: s.now(),
			})
		} else {
			var sealed string
			if sealed, err = s.cipher.Encrypt(parsed.Credential); err != nil {
				return err
			}
			updated, err = q.ReplaceClusterConnection(ctx, store.ReplaceClusterConnectionParams{
				ID: c.ID, Name: newName, DefaultNamespace: newNS, ApiServer: parsed.APIServer, CaData: parsed.CAData,
				Insecure: parsed.Insecure, Credential: sealed, Fingerprint: Fingerprint(parsed.APIServer, parsed.CAData),
				UpdatedAt: s.now(),
			})
		}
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
	c, err := Writable(ctx, q, clusterID, userID)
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
