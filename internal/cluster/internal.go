package cluster

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/durokukie/kukie-api/internal/apperr"
	"github.com/durokukie/kukie-api/internal/store"
)

// 에이전트 내부 API 의 오류 (Kotlin ClusterErrorCode)
var (
	ErrChanged = apperr.New(http.StatusConflict, "CLUSTER_CHANGED", "이 대화가 쓰던 클러스터의 접속 대상이 바뀌었습니다. 새 대화를 시작해 주세요.")
	// errNamespaceMissing 은 Kotlin NamespaceNotFoundException(namespace) 의 문구를 만든다.
	errNamespaceMissing = func(ns string) *apperr.Error {
		return apperr.New(http.StatusBadRequest, "NAMESPACE_NOT_FOUND",
			"클러스터에서 "+ns+" 네임스페이스를 찾지 못했습니다(없거나 아직 준비 중입니다). 없다면 kubectl create namespace "+ns+" 로 만들어 주세요.")
	}
)

// ConnectionResponse 는 에이전트가 클러스터에 붙을 정보다 (Kotlin ClusterConnectionResponse). credential 은 kubeconfig 의 사용자 칸이다.
type ConnectionResponse struct {
	ClusterID   uuid.UUID         `json:"clusterId"`
	Name        string            `json:"name"`
	APIServer   string            `json:"apiServer"`
	CaData      *string           `json:"caData"`
	Insecure    bool              `json:"insecure"`
	ContextName string            `json:"contextName"`
	Namespace   string            `json:"namespace"`
	Fingerprint string            `json:"fingerprint"`
	HasGpu      *bool             `json:"hasGpu"`
	Credential  map[string]string `json:"credential"`
}

// Connection 은 Kotlin GetClusterConnectionService 다. 읽을 수 있는 사람만, 그 사이 접속 대상이 바뀌었으면 409.
// kubeconfig 클러스터는 저장한 자격 정보를, EKS·OKE 는 그때 만든 토큰을 준다.
// 토큰을 만들려고 AWS·OCI 를 부르는 동안 DB 연결을 쥐지 않게 트랜잭션을 걸지 않는다.
func (s *Service) Connection(ctx context.Context, clusterID, userID uuid.UUID, expectedFingerprint string, tokens map[string]TokenSource) (ConnectionResponse, error) {
	c, err := Readable(ctx, store.New(s.db), clusterID, userID)
	if err != nil {
		return ConnectionResponse{}, err
	}
	if strings.TrimSpace(expectedFingerprint) != "" && expectedFingerprint != c.Fingerprint {
		return ConnectionResponse{}, ErrChanged
	}
	if s.cipher == nil {
		return ConnectionResponse{}, errors.New("KUKIE_CREDENTIAL_KEY 가 없어 자격 정보를 풀 수 없습니다")
	}
	stored, err := s.cipher.Decrypt(c.Credential)
	if err != nil {
		return ConnectionResponse{}, err
	}
	credential := stored
	if c.Provider != "GENERIC" {
		source, ok := tokens[c.Provider]
		if !ok {
			return ConnectionResponse{}, ErrNoTokenSource
		}
		token, err := source.Token(ctx, c, stored)
		if err != nil {
			return ConnectionResponse{}, err
		}
		if c.Provider == "EKS" && c.CaData != nil {
			if err := requireNamespace(ctx, c, token); err != nil {
				return ConnectionResponse{}, err
			}
		}
		credential = map[string]string{"token": token}
	}
	return ConnectionResponse{ClusterID: c.ID, Name: c.Name, APIServer: c.ApiServer, CaData: c.CaData, Insecure: c.Insecure,
		ContextName: c.ContextName, Namespace: c.DefaultNamespace, Fingerprint: c.Fingerprint, HasGpu: c.HasGpu, Credential: credential}, nil
}

// requireNamespace 는 EKS 의 기본 namespace 가 있는지 default ServiceAccount 로 본다 (Kotlin namespaceStatus, waitForGrant=false).
// 연결마다 부르므로 권한 전파를 기다리지 않는다. 404 로 없다고 확인될 때만 막고, 그 밖(닿지 못함·401·403)은 지나간다.
func requireNamespace(ctx context.Context, c store.TblCluster, token string) error {
	tlsConfig, err := clientTLS(c, nil)
	if err != nil {
		return nil
	}
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: tlsConfig},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		strings.TrimRight(c.ApiServer, "/")+"/api/v1/namespaces/"+c.DefaultNamespace+"/serviceaccounts/default", nil)
	if err != nil {
		return nil
	}
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := client.Do(req)
	if err != nil {
		return nil
	}
	_ = res.Body.Close()
	if res.StatusCode == http.StatusNotFound {
		return errNamespaceMissing(c.DefaultNamespace)
	}
	return nil
}

// RecordCheck 는 에이전트가 확인한 연결 상태를 적는다 (Kotlin UpdateClusterStatusService). 잠근 뒤 지문을 대조한다.
// 값이 그대로면 쓰지 않는다 (JPA 는 바뀐 것이 없으면 updated_at 도 그대로다).
func (s *Service) RecordCheck(ctx context.Context, clusterID uuid.UUID, status string, checkedAt time.Time, fingerprint string) (ClusterResponse, error) {
	return s.lockedUpdate(ctx, clusterID, fingerprint, func(q *store.Queries, c store.TblCluster, now time.Time) (store.TblCluster, error) {
		if c.Status == status && c.LastCheckedAt != nil && c.LastCheckedAt.Equal(checkedAt) {
			return c, nil
		}
		return q.UpdateClusterCheck(ctx, store.UpdateClusterCheckParams{ID: c.ID, Status: status, LastCheckedAt: &checkedAt, UpdatedAt: now})
	})
}

// RecordGpu 는 에이전트가 읽은 GPU 여부를 적는다 (Kotlin UpdateClusterGpuService).
func (s *Service) RecordGpu(ctx context.Context, clusterID uuid.UUID, hasGpu bool, fingerprint string) (ClusterResponse, error) {
	return s.lockedUpdate(ctx, clusterID, fingerprint, func(q *store.Queries, c store.TblCluster, now time.Time) (store.TblCluster, error) {
		if c.HasGpu != nil && *c.HasGpu == hasGpu {
			return c, nil
		}
		return q.UpdateClusterGpu(ctx, store.UpdateClusterGpuParams{ID: c.ID, HasGpu: &hasGpu, UpdatedAt: now})
	})
}

func (s *Service) lockedUpdate(ctx context.Context, clusterID uuid.UUID, fingerprint string,
	update func(*store.Queries, store.TblCluster, time.Time) (store.TblCluster, error)) (ClusterResponse, error) {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return ClusterResponse{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := store.New(tx)
	c, err := q.LockCluster(ctx, clusterID)
	if errors.Is(err, pgx.ErrNoRows) {
		return ClusterResponse{}, ErrNotFound
	}
	if err != nil {
		return ClusterResponse{}, err
	}
	if c.Fingerprint != fingerprint {
		return ClusterResponse{}, ErrChanged
	}
	updated, err := update(q, c, time.Now().UTC())
	if err != nil {
		return ClusterResponse{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return ClusterResponse{}, err
	}
	return response(updated), nil
}
