// Package verification 은 이메일로 보내는 6자리 코드다 (Kotlin RedisVerificationCodeRepository). 키·만료가 Kotlin 과 같아
// 두 서버를 바꿔 끼워도 받은 코드가 그대로 통한다.
package verification

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"time"

	"github.com/redis/go-redis/v9"
)

// Expiration 은 코드가 유효한 시간이다 (Kotlin VerificationCodeRepository.EXPIRATION).
const Expiration = 3 * time.Minute

// Kind 는 코드의 쓰임이고, 값은 Redis 키 앞부분이다.
type Kind string

// 쓰임
const (
	SignUp        Kind = "verification-code:"
	PasswordReset Kind = "password-reset-code:"
)

// Store 는 Redis 에 코드를 둔다. 이메일은 trim + 소문자로 맞춘 값을 받는다.
type Store struct{ rdb *redis.Client }

// NewStore 를 만든다.
func NewStore(rdb *redis.Client) *Store { return &Store{rdb: rdb} }

// Save 는 코드를 Expiration 동안 둔다. 같은 이메일에 다시 보내면 앞의 코드는 덮인다.
func (s *Store) Save(ctx context.Context, kind Kind, email, code string) error {
	return s.rdb.Set(ctx, string(kind)+email, code, Expiration).Err()
}

// Find 는 코드다. 없거나 만료됐으면 "".
func (s *Store) Find(ctx context.Context, kind Kind, email string) (string, error) {
	v, err := s.rdb.Get(ctx, string(kind)+email).Result()
	if errors.Is(err, redis.Nil) {
		return "", nil
	}
	return v, err
}

// Delete 는 코드를 지운다 (한 번 쓰면 끝).
func (s *Store) Delete(ctx context.Context, kind Kind, email string) error {
	return s.rdb.Del(ctx, string(kind)+email).Err()
}

// NewCode 는 000000~999999 의 6자리 코드다.
func NewCode() (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%06d", n.Int64()), nil
}
