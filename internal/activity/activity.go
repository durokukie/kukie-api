// Package activity 는 "지금 쓰는 사람" 수를 세려고 로그인한 요청의 사용자 id 를 Redis HyperLogLog 에 넣는다.
// Kotlin activity 패키지(RecordActiveUserService·RedisActiveUserRepository)와 같은 키를 쓴다.
package activity

import (
	"context"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"
	goredis "github.com/redis/go-redis/v9"
)

const (
	keyPrefix     = "active-users"
	minuteTTL     = 2 * time.Hour
	hourTTL       = 26 * time.Hour
	maxRemembered = 10_000
)

// Recorder 는 같은 사용자를 1분에 한 번만 Redis 에 쓴다. 실패해도 요청은 막지 않는다.
type Recorder struct {
	rdb    goredis.Cmdable
	logger *slog.Logger
	now    func() time.Time

	mu       sync.Mutex // 여러 요청(goroutine)이 같은 map 을 동시에 고치지 않게 잠근다
	recorded map[uuid.UUID]time.Time
}

// NewRecorder 를 만든다.
func NewRecorder(rdb goredis.Cmdable, logger *slog.Logger) *Recorder {
	return &Recorder{rdb: rdb, logger: logger, now: time.Now, recorded: map[uuid.UUID]time.Time{}}
}

// Record 는 인증된 요청마다 불린다.
func (r *Recorder) Record(ctx context.Context, userID uuid.UUID) {
	now := r.now()
	minute := now.Truncate(time.Minute)
	if !r.firstThisMinute(userID, minute) {
		return
	}

	minuteKey := keyPrefix + ":m:" + strconv.FormatInt(now.Unix()/60, 10)
	hourKey := keyPrefix + ":h:" + strconv.FormatInt(now.Unix()/3600, 10)
	// Pipelined: 명령 넷을 한 번에 보낸다 (왕복 한 번)
	_, err := r.rdb.Pipelined(ctx, func(p goredis.Pipeliner) error {
		p.PFAdd(ctx, minuteKey, userID.String())
		p.PFAdd(ctx, hourKey, userID.String())
		p.Expire(ctx, minuteKey, minuteTTL)
		p.Expire(ctx, hourKey, hourTTL)
		return nil
	})
	if err != nil {
		r.logger.WarnContext(ctx, "active user record failed", "err", err)
	}
}

func (r *Recorder) firstThisMinute(userID uuid.UUID, minute time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.recorded[userID].Equal(minute) {
		return false
	}
	r.recorded[userID] = minute
	if len(r.recorded) > maxRemembered {
		for id, m := range r.recorded {
			if !m.Equal(minute) {
				delete(r.recorded, id)
			}
		}
	}
	return true
}
