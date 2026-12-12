package hosting

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	goredis "github.com/redis/go-redis/v9"

	"github.com/durokukie/kukie-api/internal/jsontime"
)

// rateScript 는 Kotlin RedisHostingAgentRateLimit 이다. 첫 요청이 창을 열고, 셈과 만료를 한 번에 해서 만료가 빠진 키가 영구히 막는 일이 없다.
// ponytail: 고정 창이라 경계에서 두 배까지 들어올 수 있다 (Kotlin 과 같다).
var rateScript = goredis.NewScript(`local count = redis.call('INCR', KEYS[1])
if count == 1 or redis.call('TTL', KEYS[1]) < 0 then redis.call('EXPIRE', KEYS[1], tonumber(ARGV[1])) end
return count`)

// RateLimit 은 key 의 요청이 window 안에 limit 번을 넘는지 센다 (Redis hosting:agent:rate:<key>).
type RateLimit struct{ rdb goredis.Cmdable }

// TryAcquire 는 넘었으면 false 다.
func (r RateLimit) TryAcquire(ctx context.Context, key string, limit int, window time.Duration) (bool, error) {
	n, err := rateScript.Run(ctx, r.rdb, []string{"hosting:agent:rate:" + key}, int64(window/time.Second)).Int64()
	if err != nil {
		return false, err
	}
	return n <= int64(limit), nil
}

// cooldown 은 같은 대상에 같은 명령을 방금 보냈는지 본다 (Kotlin RedisHostingCommandCooldown).
type cooldown struct{ rdb goredis.Cmdable }

const (
	// 배포기는 명령을 하나씩 처리한다. 한 앱의 연타가 다른 팀의 명령을 밀어내지 않게 한다
	commandCooldown = time.Minute
	// 덤프는 DB 를 깨우고 배포기 일꾼 하나를 몇 분 쓴다
	dbExportCooldown = 10 * time.Minute
)

func cooldownKey(c HostingCommand) string {
	return "hosting:command:" + c.Team + ":" + c.Target() + ":" + c.Type
}

func (cd cooldown) tryStart(ctx context.Context, c HostingCommand) (bool, error) {
	ttl := commandCooldown
	if c.Type == cmdDBExport {
		ttl = dbExportCooldown
	}
	return cd.rdb.SetNX(ctx, cooldownKey(c), c.CommandID, ttl).Result()
}

// release: 전송 제한 시간(10초)이 대기 시간보다 짧아서, 지우는 키는 언제나 이 명령이 잡은 키다.
func (cd cooldown) release(ctx context.Context, c HostingCommand) {
	cd.rdb.Del(context.WithoutCancel(ctx), cooldownKey(c))
}

// LongPolls 는 에이전트 요청을 붙잡아 기다리는 자리다 (Kotlin HostingLongPolls). 서버 전체에서 32 개까지만 두고,
// 자리가 없으면 429 로 답해 에이전트가 잠시 쉬었다 다시 부르게 한다.
type LongPolls struct{ seats chan struct{} }

// NewLongPolls 를 만든다.
func NewLongPolls() *LongPolls { return &LongPolls{seats: make(chan struct{}, 32)} }

// hold 는 자리를 잡고 fn 을 부른다.
func hold[T any](p *LongPolls, fn func() (T, error)) (T, error) {
	select {
	case p.seats <- struct{}{}:
	default:
		var zero T
		return zero, ErrTooManyRequests
	}
	defer func() { <-p.seats }()
	return fn()
}

// sleep 은 요청이 끊기면 일찍 깬다.
func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// 로그인 요청 (Kotlin HostingAgentLogin). 상태 바꾸기는 모두 "그 상태일 때만"으로 원자적이다.
const (
	loginPending    = "PENDING"
	loginApproved   = "APPROVED"
	loginDenied     = "DENIED"
	loginNotAllowed = "NOT_ALLOWED"
	loginIssued     = "ISSUED"
)

// agentLogin 은 코딩 에이전트의 로그인 요청 하나다. userID 는 허용한 회원.
type agentLogin struct {
	Code        string
	Status      string
	RequestedAt time.Time
	UserID      *uuid.UUID
}

// loginStore 는 로그인 하나를 문자열 값 하나("상태|코드|요청 시각|회원")로 둔다 (Kotlin RedisHostingAgentLoginRepository).
type loginStore struct{ rdb goredis.Cmdable }

var transitionScript = goredis.NewScript(`local value = redis.call('GET', KEYS[1])
if not value or string.sub(value, 1, string.len(ARGV[1])) ~= ARGV[1] then return 0 end
redis.call('SET', KEYS[1], ARGV[2], 'EX', tonumber(ARGV[3]))
redis.call('EXPIRE', KEYS[2], tonumber(ARGV[3]))
return 1`)

func loginKey(hash string) string { return "hosting:agent:login:" + hash }
func codeKey(code string) string  { return "hosting:agent:code:" + code }

func encodeLogin(l agentLogin) string {
	user := ""
	if l.UserID != nil {
		user = l.UserID.String()
	}
	return strings.Join([]string{l.Status, l.Code, instantString(l.RequestedAt), user}, "|")
}

func decodeLogin(v string) (*agentLogin, error) {
	f := strings.Split(v, "|")
	if len(f) != 4 {
		return nil, errors.New("호스팅 로그인 값을 읽지 못했습니다")
	}
	at, err := time.Parse(time.RFC3339Nano, f[2])
	if err != nil {
		return nil, err
	}
	l := &agentLogin{Status: f[0], Code: f[1], RequestedAt: at}
	if f[3] != "" {
		id, err := uuid.Parse(f[3])
		if err != nil {
			return nil, err
		}
		l.UserID = &id
	}
	return l, nil
}

// create 는 코드가 이미 쓰이고 있으면 false 다.
func (s loginStore) create(ctx context.Context, hash string, l agentLogin, ttl time.Duration) (bool, error) {
	ok, err := s.rdb.SetNX(ctx, codeKey(l.Code), hash, ttl).Result()
	if err != nil || !ok {
		return false, err
	}
	return true, s.rdb.Set(ctx, loginKey(hash), encodeLogin(l), ttl).Err()
}

func (s loginStore) findByHash(ctx context.Context, hash string) (*agentLogin, error) {
	v, err := s.rdb.Get(ctx, loginKey(hash)).Result()
	if errors.Is(err, goredis.Nil) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return decodeLogin(v)
}

func (s loginStore) hashByCode(ctx context.Context, code string) (string, error) {
	v, err := s.rdb.Get(ctx, codeKey(code)).Result()
	if errors.Is(err, goredis.Nil) {
		return "", nil
	}
	return v, err
}

// transition 은 지금 상태가 from 일 때만 바꾸고 코드 키와 함께 ttl 을 다시 건다.
func (s loginStore) transition(ctx context.Context, hash, from string, to agentLogin, ttl time.Duration) (bool, error) {
	n, err := transitionScript.Run(ctx, s.rdb, []string{loginKey(hash), codeKey(to.Code)}, from+"|", encodeLogin(to), int64(ttl/time.Second)).Int64()
	return n == 1, err
}

// instantString 은 Java Instant.toString 이다.
func instantString(t time.Time) string { return jsontime.InstantAt(t).String() }
