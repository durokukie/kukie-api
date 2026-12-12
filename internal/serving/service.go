package serving

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"log/slog"
	"math"
	"net"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/durokukie/kukie-api/internal/apperr"
	"github.com/durokukie/kukie-api/internal/cluster"
	"github.com/durokukie/kukie-api/internal/store"
)

// errUserNotFound 는 Kotlin findByIdOrThrow 의 UserNotFoundException 이다.
var errUserNotFound = apperr.New(http.StatusNotFound, "USER_NOT_FOUND", "존재하지 않는 사용자입니다.")

// Settings 는 서빙 설정이다 (Kotlin ServingRelayProperties·ServingPortalProperties·ConnectorCredentialProperties).
type Settings struct {
	// AllowedHosts 는 카운터로 받을 호스트다 (SERVING_RELAY_ALLOWEDHOSTS, 쉼표로 나눔). 비면 카운터 주소를 받지 않는다.
	AllowedHosts []string
	// MaxConnections 는 이 서버 전체의 동시 중계 수, MaxConnectionsPerKey 는 키 하나의 동시 중계 수다 (32, 4).
	MaxConnections, MaxConnectionsPerKey int
	// ConnectSeconds·IdleSeconds·TotalSeconds 는 카운터 연결·무응답·전체 시간 상한이다 (5, 30, 300).
	ConnectSeconds, IdleSeconds, TotalSeconds int64
	// PublicAPIBaseURL 은 화면에 보여 줄 OpenAI 모양 API 주소다 (SERVING_PORTAL_PUBLICAPIBASEURL). 비면 null.
	PublicAPIBaseURL string
	// 커넥터 자격 수명, 회전 뒤 직전 자격을 받아 주는 겹침, 최소 갱신 간격 (24h, 30m, 30s)
	CredentialLifetime, CredentialOverlap, RenewMinInterval time.Duration
}

// Service 는 서빙의 일이다.
type Service struct {
	db       *pgxpool.Pool
	cipher   *cluster.Cipher
	settings Settings
	logger   *slog.Logger
	now      func() time.Time
	resolver Resolver
	slots    *relaySlots
	client   *http.Client
	dial     func(ctx context.Context, network, address string) (net.Conn, error)
}

// NewService 를 만든다.
func NewService(db *pgxpool.Pool, cipher *cluster.Cipher, settings Settings, logger *slog.Logger) *Service {
	s := &Service{db: db, cipher: cipher, settings: settings, logger: logger, resolver: systemResolver{},
		now: func() time.Time { return time.Now().UTC().Truncate(time.Microsecond) }}
	s.slots = newRelaySlots(settings.MaxConnections, settings.MaxConnectionsPerKey)
	s.client = s.counterClient(nil)
	return s
}

// WithResolver 는 카운터 주소를 찾는 방법을 바꾼다 (시험용). 카운터 클라이언트도 다시 만든다.
func (s *Service) WithResolver(r Resolver) *Service {
	s.resolver = r
	s.client = s.counterClient(nil)
	return s
}

// WithCounter 는 카운터에 붙는 방법을 바꾼다 (시험용): 가짜 카운터의 CA 를 믿고, 주소 검사를 통과한 주소 대신 dial 로 붙는다.
func (s *Service) WithCounter(rootCAs *x509.CertPool, dial func(ctx context.Context, network, address string) (net.Conn, error)) *Service {
	s.dial = dial
	s.client = s.counterClient(rootCAs)
	return s
}

// 권한 (Kotlin ServingAccessPermission·ServingApiKeyPermission)

func requireAdmin(ctx context.Context, q *store.Queries, clusterID, userID uuid.UUID) error {
	_, err := cluster.Writable(ctx, q, clusterID, userID)
	return err
}

// lockCluster 는 삭제와 초대 변경이 클러스터부터 같은 순서로 잠그게 한다.
func lockCluster(ctx context.Context, q *store.Queries, clusterID uuid.UUID) error {
	if _, err := q.LockClusterID(ctx, clusterID); errors.Is(err, pgx.ErrNoRows) {
		return cluster.ErrNotFound
	} else if err != nil {
		return err
	}
	return nil
}

// lockAccess 는 권한의 클러스터를 잠그고 권한을 읽는다. expected 를 주면 그 클러스터 것만.
func lockAccess(ctx context.Context, q *store.Queries, accessID uuid.UUID, expected *uuid.UUID) (store.TblServingAccess, error) {
	clusterID, err := q.GetServingAccessClusterID(ctx, accessID)
	if errors.Is(err, pgx.ErrNoRows) {
		return store.TblServingAccess{}, ErrAccessNotFound
	} else if err != nil {
		return store.TblServingAccess{}, err
	}
	if expected != nil && clusterID != *expected {
		return store.TblServingAccess{}, ErrAccessNotFound
	}
	if err := lockCluster(ctx, q, clusterID); err != nil {
		return store.TblServingAccess{}, err
	}
	return getAccess(ctx, q, accessID)
}

func getAccess(ctx context.Context, q *store.Queries, accessID uuid.UUID) (store.TblServingAccess, error) {
	a, err := q.GetServingAccess(ctx, accessID)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, ErrAccessNotFound
	}
	return a, err
}

// requireActive 는 내 ACTIVE 권한이다.
func requireActive(ctx context.Context, q *store.Queries, accessID, userID uuid.UUID) (store.TblServingAccess, error) {
	a, err := getAccess(ctx, q, accessID)
	if err != nil {
		return a, err
	}
	if a.UserID == nil || *a.UserID != userID || a.Status != StatusActive {
		return a, ErrAccessNotFound
	}
	return a, nil
}

// requireOwner 는 상태와 관계없이 내 권한이다 (Kotlin ServingApiKeyPermission.requireOwner).
func requireOwner(ctx context.Context, q *store.Queries, accessID, userID uuid.UUID) (store.TblServingAccess, error) {
	a, err := getAccess(ctx, q, accessID)
	if err != nil {
		return a, err
	}
	if a.UserID == nil || *a.UserID != userID {
		return a, ErrAccessNotFound
	}
	return a, nil
}

// requireAccessAdmin 은 클러스터 관리자이고 권한이 그 클러스터 것인지 본다 (Kotlin ServingApiKeyPermission.requireAdmin).
func requireAccessAdmin(ctx context.Context, q *store.Queries, clusterID, accessID, userID uuid.UUID) (store.TblServingAccess, error) {
	if err := requireAdmin(ctx, q, clusterID, userID); err != nil {
		return store.TblServingAccess{}, err
	}
	a, err := getAccess(ctx, q, accessID)
	if err != nil {
		return a, err
	}
	if a.ClusterID != clusterID {
		return a, ErrAccessNotFound
	}
	return a, nil
}

func (s *Service) tx(ctx context.Context, fn func(q *store.Queries) error) error {
	return pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{}, func(tx pgx.Tx) error { return fn(store.New(tx)) })
}

// readTx 는 Kotlin @Transactional(readOnly = true, isolation = REPEATABLE_READ) 이다. 여러 쿼리가 같은 순간을 본다.
func (s *Service) readTx(ctx context.Context, fn func(q *store.Queries) error) error {
	return pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly},
		func(tx pgx.Tx) error { return fn(store.New(tx)) })
}

func (s *Service) userEmail(ctx context.Context, q *store.Queries, userID uuid.UUID) (string, error) {
	u, err := q.GetUserByID(ctx, userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", errUserNotFound
	} else if err != nil {
		return "", err
	}
	return normalizeEmail(u.Email), nil
}

// normalizeEmail 은 Kotlin Email 값 객체처럼 앞뒤 공백을 지우고 소문자로 바꾼다.
func normalizeEmail(s string) string {
	return strings.ToLower(strings.TrimFunc(s, func(r rune) bool { return r <= ' ' }))
}

// 페이지 (Spring Data Page)

func pageArgs(page, size int) (limit, offset int32, err error) {
	if page < 0 || size < 1 || size > 100 {
		return 0, 0, apperr.BadRequest
	}
	return int32(size), int32(page * size), nil
}

func totalPages(total int64, size int) int {
	return int(math.Ceil(float64(total) / float64(size)))
}

// 토큰 (Kotlin ServingKeyTokens·ConnectorTokens)

var keyFormat = regexp.MustCompile(`^kk_[A-Za-z0-9_-]{43}$`)

// newKeyToken 은 kk_ + 32바이트 base64url(패딩 없음)이다.
func newKeyToken() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return "kk_" + base64.RawURLEncoding.EncodeToString(b)
}

// hashToken 은 SHA-256 16진수 소문자다. 키·커넥터 자격 둘 다 이 모양으로 저장한다.
func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// newConnectorToken 은 32바이트 16진수 소문자다.
func newConnectorToken() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
