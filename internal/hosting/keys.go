package hosting

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/durokukie/kukie-api/internal/jsontime"
	"github.com/durokukie/kukie-api/internal/store"
)

// 에이전트 키 (Kotlin HostingAgentKey). 코딩 에이전트가 사용자 컴퓨터에 두고 쓰는 배포 키로, 30일 쓰지 않으면 만료된다.
const (
	// AgentKeyPrefix 는 키의 앞부분이다 (Kotlin HostingAgentKeyAuthenticator.PREFIX).
	AgentKeyPrefix = "hk_"
	keyUnusedLimit = 30 * 24 * time.Hour
	// 상태 확인은 몇 초마다 오므로 요청마다 쓰지 않게 1분에 한 번만 적는다
	keyUseRecordInterval = time.Minute
	maxKeysPerUser       = 10
)

// Keys 는 에이전트 키를 내주고 확인한다. 키는 해시로만 둔다 (Kotlin HostingAgentKeys).
type Keys struct {
	db  *pgxpool.Pool
	now func() time.Time
}

// NewKeys 를 만든다.
func NewKeys(db *pgxpool.Pool) *Keys {
	return &Keys{db: db, now: func() time.Time { return time.Now().UTC() }}
}

// hashToken 은 SHA-256 hex 다 (Kotlin HostingAgentLogins.hash). 키와 pollToken 에 같이 쓴다.
func hashToken(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func randomURL(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// Issue 는 새 키를 낸다. 회원마다 10개까지 두고, 넘으면 가장 오래 쓰지 않은 키를 지운다.
func (k *Keys) Issue(ctx context.Context, userID uuid.UUID) (string, error) {
	key := AgentKeyPrefix + randomURL(32)
	now := k.now()
	err := pgx.BeginTxFunc(ctx, k.db, pgx.TxOptions{}, func(tx pgx.Tx) error {
		q := store.New(tx)
		if err := q.CreateHostingAgentKey(ctx, store.CreateHostingAgentKeyParams{ID: uuid.Must(uuid.NewV7()), UserID: userID,
			KeyHash: hashToken(key), LastUsedAt: now, CreatedAt: now}); err != nil {
			return err
		}
		keys, err := q.ListHostingAgentKeysByUser(ctx, userID)
		if err != nil {
			return err
		}
		for i := maxKeysPerUser; i < len(keys); i++ {
			if err := q.DeleteHostingAgentKey(ctx, keys[i].ID); err != nil {
				return err
			}
		}
		return nil
	})
	return key, err
}

// UserIDOf 는 키의 주인이다. 없거나 끊었거나 만료된 키면 ok=false (Kotlin userIdOf). 만료된 키는 지운다.
func (k *Keys) UserIDOf(ctx context.Context, key string) (uuid.UUID, bool, error) {
	q := store.New(k.db)
	found, err := q.GetHostingAgentKeyByHash(ctx, hashToken(key))
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, false, nil
	}
	if err != nil {
		return uuid.Nil, false, err
	}
	now := k.now()
	if found.LastUsedAt.Before(now.Add(-keyUnusedLimit)) {
		return uuid.Nil, false, q.DeleteHostingAgentKey(ctx, found.ID)
	}
	if found.LastUsedAt.Before(now.Add(-keyUseRecordInterval)) {
		if err := q.RecordHostingAgentKeyUse(ctx, store.RecordHostingAgentKeyUseParams{ID: found.ID, LastUsedAt: now}); err != nil {
			return uuid.Nil, false, err
		}
	}
	return found.UserID, true, nil
}

// HostingAgentKeyResponse 는 연결한 에이전트다 (Kotlin HostingAgentKeyResponse). lastUsedAt 은 1분 단위로 갱신된다.
type HostingAgentKeyResponse struct {
	ID         uuid.UUID        `json:"id"`
	CreatedAt  jsontime.Instant `json:"createdAt"`
	LastUsedAt jsontime.Instant `json:"lastUsedAt"`
	ExpiresAt  jsontime.Instant `json:"expiresAt"`
}

// List 는 쓸 수 있는 키만, 최근에 쓴 것부터 준다.
func (k *Keys) List(ctx context.Context, userID uuid.UUID) ([]HostingAgentKeyResponse, error) {
	keys, err := store.New(k.db).ListHostingAgentKeysByUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	now := k.now()
	out := []HostingAgentKeyResponse{}
	for _, key := range keys {
		if key.LastUsedAt.Before(now.Add(-keyUnusedLimit)) {
			continue
		}
		out = append(out, HostingAgentKeyResponse{ID: key.ID, CreatedAt: jsontime.InstantAt(key.CreatedAt), LastUsedAt: jsontime.InstantAt(key.LastUsedAt),
			ExpiresAt: jsontime.InstantAt(key.LastUsedAt.Add(keyUnusedLimit))})
	}
	return out, nil
}

// Revoke 는 키를 끊는다. 남의 키나 이미 끊은 키여도 같은 답을 준다.
func (k *Keys) Revoke(ctx context.Context, userID, keyID uuid.UUID) error {
	return store.New(k.db).DeleteHostingAgentKeyOfUser(ctx, store.DeleteHostingAgentKeyOfUserParams{ID: keyID, UserID: userID})
}
