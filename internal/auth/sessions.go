package auth

import (
	"context"
	"errors"

	"time"

	"github.com/google/uuid"
	goredis "github.com/redis/go-redis/v9"
)

// SessionStore 는 리프레시 토큰을 로그인(세션)마다 하나씩 Redis 에 둔다 (Kotlin RedisRefreshTokenRepository).
// 한 사용자가 여러 창·기기에서 로그인해도 서로를 끊지 않는다.
//
// 키 모양과 Lua 스크립트를 Kotlin 과 글자 그대로 맞췄다. 두 서버가 같은 Redis 를 보면 서로의 세션을 이어 쓴다.
//
//	refresh-token:{userId}:<sessionId>  해시 cur·prev·rotatedAt, TTL = 리프레시 토큰 수명 (쓸 때마다 늘림)
//	refresh-token:{userId}:sessions     ZSET, 점수 = 마지막으로 쓴 시각(ms). 상한을 넘으면 점수가 낮은 것부터 지움
//	refresh-token:<userId>              세션 도입 전 옛 키 (옮기는 동안만 읽음)
//
// {userId} 는 Redis Cluster 해시 태그다. 한 사용자의 키가 같은 슬롯에 있어 스크립트가 원자적으로 다룬다.
type SessionStore struct {
	rdb goredis.Scripter
	ttl time.Duration
	now func() time.Time
}

const (
	keyPrefix = "refresh-token:"
	// MaxSessionsPerUser 는 한 사용자가 동시에 유지하는 로그인 수다. 넘으면 가장 오래 안 쓴 것부터 끊는다.
	MaxSessionsPerUser = 10
	// reuseGrace 는 같은 브라우저의 두 탭이 같은 쿠키로 동시에 재발급할 때, 늦은 쪽을 재사용으로 보지 않는 시간이다.
	reuseGrace = 10 * time.Second
)

// NewSessionStore 를 만든다. ttl 은 리프레시 토큰 수명이다.
func NewSessionStore(rdb goredis.Scripter, ttl time.Duration) *SessionStore {
	return &SessionStore{rdb: rdb, ttl: ttl, now: time.Now}
}

// Rotation 은 Rotate 의 결과다 (Kotlin sealed interface RefreshTokenRotation).
type Rotation int

const (
	// Rotated: 지금 토큰이 맞아 새 토큰으로 바꿨다.
	Rotated Rotation = iota
	// RecentlyRotated: 방금 바뀐 직전 토큰이 겹침 시간 안에 다시 왔다. 지금 토큰을 그대로 돌려준다.
	RecentlyRotated
	// Reused: 이미 돌려 쓴 옛 토큰이 다시 왔다. 그 세션을 지웠다 (토큰 도난 의심).
	Reused
	// Missing: 세션이 없다 (로그아웃·만료·상한으로 지워짐).
	Missing
)

func sessionPrefix(userID uuid.UUID) string { return keyPrefix + "{" + userID.String() + "}:" }
func sessionKey(userID uuid.UUID, sessionID string) string {
	return sessionPrefix(userID) + sessionID
}
func indexKey(userID uuid.UUID) string  { return sessionPrefix(userID) + "sessions" }
func legacyKey(userID uuid.UUID) string { return keyPrefix + userID.String() }

func (s *SessionStore) nowMs() int64 { return s.now().UnixMilli() }

// Create 는 새 세션을 연다. 사용자 세션이 상한을 넘으면 가장 오래 안 쓴 세션부터 지운다.
func (s *SessionStore) Create(ctx context.Context, userID uuid.UUID, sessionID, refreshToken string) error {
	now := s.nowMs()
	return createScript.Run(ctx, s.rdb,
		[]string{sessionKey(userID, sessionID), indexKey(userID)},
		sessionID, refreshToken, now, s.ttl.Milliseconds(), MaxSessionsPerUser,
		sessionPrefix(userID), now-s.ttl.Milliseconds(),
	).Err()
}

// Rotate 는 그 세션의 토큰이 presented 면 next 로 바꾼다. RecentlyRotated 면 두 번째 값이 지금 토큰이다.
func (s *SessionStore) Rotate(ctx context.Context, userID uuid.UUID, sessionID, presented, next string) (Rotation, string, error) {
	res, err := rotateScript.Run(ctx, s.rdb,
		[]string{sessionKey(userID, sessionID), indexKey(userID)},
		sessionID, presented, next, s.nowMs(), s.ttl.Milliseconds(), reuseGrace.Milliseconds(),
	).StringSlice()
	if err != nil {
		return Missing, "", err
	}
	switch res[0] {
	case "rotated":
		return Rotated, "", nil
	case "recent":
		return RecentlyRotated, res[1], nil
	case "reused":
		return Reused, "", nil
	default:
		return Missing, "", nil
	}
}

// Delete 는 그 세션만 지운다. 다른 세션은 그대로 둔다.
func (s *SessionStore) Delete(ctx context.Context, userID uuid.UUID, sessionID string) error {
	return deleteScript.Run(ctx, s.rdb, []string{sessionKey(userID, sessionID), indexKey(userID)}, sessionID).Err()
}

// TakeLegacy 는 세션 도입 전 키의 토큰이 presented 면 true 를 주고, 그 키를 겹침 시간 뒤에 사라지게 한다.
func (s *SessionStore) TakeLegacy(ctx context.Context, userID uuid.UUID, presented string) (bool, error) {
	n, err := takeLegacyScript.Run(ctx, s.rdb, []string{legacyKey(userID)}, presented, reuseGrace.Milliseconds()).Int()
	if errors.Is(err, goredis.Nil) {
		return false, nil
	}
	return n == 1, err
}

// DeleteAll 은 그 회원의 모든 세션과 옛 키를 지운다 (탈퇴. Kotlin RedisRefreshTokenRepository.deleteAll).
func (s *SessionStore) DeleteAll(ctx context.Context, userID uuid.UUID) error {
	if err := deleteAllScript.Run(ctx, s.rdb, []string{indexKey(userID)}, sessionPrefix(userID)).Err(); err != nil {
		return err
	}
	return s.DeleteLegacy(ctx, userID)
}

// DeleteLegacy 는 세션 도입 전 키를 지운다 (세션 id 없는 옛 액세스 토큰으로 로그아웃할 때).
func (s *SessionStore) DeleteLegacy(ctx context.Context, userID uuid.UUID) error {
	return deleteLegacyScript.Run(ctx, s.rdb, []string{legacyKey(userID)}).Err()
}

// 아래 Lua 스크립트는 Kotlin RedisRefreshTokenRepository 의 것을 글자 그대로 옮겼다.
// goredis.NewScript 는 EVALSHA 를 먼저 시도하고, Redis 에 스크립트가 없으면 EVAL 로 올린다.

// KEYS: 세션, 목록 / ARGV: sessionId, token, now, ttlMillis, max, sessionKeyPrefix, 만료로 볼 점수
var createScript = goredis.NewScript(`
redis.call('HSET', KEYS[1], 'cur', ARGV[2])
redis.call('PEXPIRE', KEYS[1], ARGV[4])
redis.call('ZREMRANGEBYSCORE', KEYS[2], '-inf', '(' .. ARGV[7])
redis.call('ZADD', KEYS[2], ARGV[3], ARGV[1])
local extra = redis.call('ZCARD', KEYS[2]) - tonumber(ARGV[5])
if extra > 0 then
  local evicted = redis.call('ZRANGE', KEYS[2], 0, extra - 1)
  for _, sid in ipairs(evicted) do
    redis.call('DEL', ARGV[6] .. sid)
    redis.call('ZREM', KEYS[2], sid)
  end
end
redis.call('PEXPIRE', KEYS[2], ARGV[4])
return 1`)

// KEYS: 세션, 목록 / ARGV: sessionId, presented, next, now, ttlMillis, graceMillis
var rotateScript = goredis.NewScript(`
local cur = redis.call('HGET', KEYS[1], 'cur')
if not cur then
  redis.call('ZREM', KEYS[2], ARGV[1])
  return {'missing'}
end
if cur == ARGV[2] then
  redis.call('HSET', KEYS[1], 'cur', ARGV[3], 'prev', ARGV[2], 'rotatedAt', ARGV[4])
  redis.call('PEXPIRE', KEYS[1], ARGV[5])
  redis.call('ZADD', KEYS[2], ARGV[4], ARGV[1])
  redis.call('PEXPIRE', KEYS[2], ARGV[5])
  return {'rotated'}
end
local prev = redis.call('HGET', KEYS[1], 'prev')
local rotatedAt = tonumber(redis.call('HGET', KEYS[1], 'rotatedAt') or '0')
if prev == ARGV[2] and tonumber(ARGV[4]) - rotatedAt <= tonumber(ARGV[6]) then
  return {'recent', cur}
end
redis.call('DEL', KEYS[1])
redis.call('ZREM', KEYS[2], ARGV[1])
return {'reused'}`)

// KEYS: 세션, 목록 / ARGV: sessionId
var deleteScript = goredis.NewScript(`
redis.call('DEL', KEYS[1])
redis.call('ZREM', KEYS[2], ARGV[1])
return 1`)

// 맞으면 바로 지우지 않고 겹침 시간 뒤에 사라지게 한다. 배포 직후 같은 브라우저 두 탭이 같은 옛 토큰으로 동시에 와도 둘 다 옮겨 간다
// KEYS: 옛 키 / ARGV: presented, graceMillis
var takeLegacyScript = goredis.NewScript(`
if redis.call('GET', KEYS[1]) ~= ARGV[1] then
  return 0
end
local ttl = redis.call('PTTL', KEYS[1])
if ttl < 0 or ttl > tonumber(ARGV[2]) then
  redis.call('PEXPIRE', KEYS[1], ARGV[2])
end
return 1`)

// Kotlin 은 그냥 DEL 이다. 여기서는 Store 가 스크립트 실행기(Scripter)만 받으므로 한 줄짜리 스크립트로 같은 일을 한다.
// KEYS: 목록 / ARGV: sessionKeyPrefix
var deleteAllScript = goredis.NewScript(`
for _, sessionId in ipairs(redis.call('ZRANGE', KEYS[1], 0, -1)) do
  redis.call('DEL', ARGV[1] .. sessionId)
end
redis.call('DEL', KEYS[1])
return 1
`)

var deleteLegacyScript = goredis.NewScript(`return redis.call('DEL', KEYS[1])`)
