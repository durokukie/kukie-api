package cluster

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"math"
	"regexp"
	"strconv"
	"time"

	goredis "github.com/redis/go-redis/v9"
)

// 클라우드 셸 한 줄 연결 코드 (Kotlin InstallCodes). 256비트 난수를 base64url(패딩 없음)로 적어 셸에서 따옴표 없이 쓸 수 있고,
// 저장소에는 SHA-256 해시만 둔다.
const (
	// InstallCodeTTL 은 코드가 살아 있는 시간이다. 클라우드 셸을 열고 명령이 끝날 때까지 넉넉히 둔다.
	InstallCodeTTL = time.Hour
	// InstallCodeMaxAttempts 는 한 코드로 연결을 마치려 할 수 있는 횟수다. 셸의 재시도를 몇 번 돌려도 남게 둔다.
	InstallCodeMaxAttempts = 60
	installCodeBytes       = 32
)

var installCodeShape = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

// NewInstallCode 는 새 코드다.
func NewInstallCode() string {
	b := make([]byte, installCodeBytes)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// HashInstallCode 는 저장소 키에 쓰는 코드의 SHA-256 16진수다.
func HashInstallCode(code string) string {
	sum := sha256.Sum256([]byte(code))
	return hex.EncodeToString(sum[:])
}

// installCodeStore 는 Kotlin RedisInstallCodeStore 다. 키는 Kotlin 과 글자까지 같아 두 서버가 서로의 코드를 읽는다.
//   - 코드 해시마다 Redis 해시 하나(<prefix><해시>)에 칸들을 두고,
//   - 코드를 만든 쪽(owner, 예: issuer:<팀>:<관리자>)마다 지금 코드의 해시(<prefix><owner>)를 두어 다시 만들면 앞 코드를 지우고,
//   - 연결을 마치려 한 횟수(<prefix>attempts:<해시>)를 센다.
//
// 모두 코드와 같이 만료된다.
type installCodeStore struct {
	rdb    *goredis.Client
	prefix string
}

func (s installCodeStore) codeKey(hash string) string    { return s.prefix + hash }
func (s installCodeStore) attemptKey(hash string) string { return s.prefix + "attempts:" + hash }
func (s installCodeStore) ownerKey(owner string) string  { return s.prefix + owner }

// replace 는 이 owner 가 먼저 발급한 코드가 있으면 지우고 새 코드로 바꾼다 (Kotlin 과 같은 순서의 명령).
func (s installCodeStore) replace(ctx context.Context, hash, owner string, fields map[string]string, ttl time.Duration) error {
	values := make([]any, 0, len(fields)*2)
	for k, v := range fields {
		values = append(values, k, v)
	}
	if err := s.rdb.HSet(ctx, s.codeKey(hash), values...).Err(); err != nil {
		return err
	}
	if err := s.rdb.Expire(ctx, s.codeKey(hash), ttl).Err(); err != nil {
		return err
	}
	previous, err := s.rdb.SetArgs(ctx, s.ownerKey(owner), hash, goredis.SetArgs{Get: true}).Result()
	if err != nil && !errors.Is(err, goredis.Nil) {
		return err
	}
	if err := s.rdb.Expire(ctx, s.ownerKey(owner), ttl).Err(); err != nil {
		return err
	}
	if previous != "" && previous != hash {
		return s.rdb.Del(ctx, s.codeKey(previous), s.attemptKey(previous)).Err()
	}
	return nil
}

// find 는 칸들이다. 없거나 만료됐으면 nil. 읽어도 지우지 않는다.
func (s installCodeStore) find(ctx context.Context, hash string) (map[string]string, error) {
	fields, err := s.rdb.HGetAll(ctx, s.codeKey(hash)).Result()
	if err != nil || len(fields) == 0 {
		return nil, err
	}
	return fields, nil
}

func (s installCodeStore) delete(ctx context.Context, hash, owner string) error {
	if err := s.rdb.Del(ctx, s.codeKey(hash), s.attemptKey(hash)).Err(); err != nil {
		return err
	}
	// 그사이 새 코드를 발급했으면 그 코드의 owner 표시는 남긴다
	return deleteIfSameScript.Run(ctx, s.rdb, []string{s.ownerKey(owner)}, hash).Err()
}

// countAttempt 는 이 코드로 연결을 마치려 한 횟수를 하나 올려 돌려준다. 셈은 ttl 뒤에 사라진다.
func (s installCodeStore) countAttempt(ctx context.Context, hash string, ttl time.Duration) (int64, error) {
	n, err := countAttemptScript.Run(ctx, s.rdb, []string{s.attemptKey(hash)}, strconv.FormatInt(int64(ttl.Seconds()), 10)).Int64()
	if errors.Is(err, goredis.Nil) {
		return math.MaxInt64, nil
	}
	return n, err
}

// 아래 Lua 는 Kotlin RedisInstallCodeStore 의 것을 글자 그대로 옮겼다.

// 첫 시도가 창을 연다. 셈과 만료를 한 번에 해서, 만료가 빠진 키가 영구히 남지 않는다
var countAttemptScript = goredis.NewScript(`local count = redis.call('INCR', KEYS[1])
if count == 1 or redis.call('TTL', KEYS[1]) < 0 then redis.call('EXPIRE', KEYS[1], tonumber(ARGV[1])) end
return count`)

var deleteIfSameScript = goredis.NewScript(`if redis.call('GET', KEYS[1]) == ARGV[1] then return redis.call('DEL', KEYS[1]) end
return 0`)

// findInstallCode 는 모양이 틀린 코드면 저장소를 보지 않고 nil 이다. 없거나 만료된 코드도 nil 이다 (Kotlin InstallCodes.find).
func findInstallCode(ctx context.Context, s installCodeStore, code string) (map[string]string, error) {
	if !installCodeShape.MatchString(code) {
		return nil, nil
	}
	return s.find(ctx, HashInstallCode(code))
}
