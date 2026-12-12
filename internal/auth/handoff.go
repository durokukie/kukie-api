package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	goredis "github.com/redis/go-redis/v9"
)

// HandoffTTL 은 앱 넘겨주기 코드의 수명이다 (Kotlin IssueHandoffCodeService.TTL).
const HandoffTTL = 60 * time.Second

// handoffPrefix 는 Kotlin RedisHandoffCodeRepository 의 키 앞부분이다. 값은 "<회원 id> <code challenge>".
const handoffPrefix = "handoff-code:"

// WithHandoff 는 데스크톱 앱 넘겨주기(시스템 브라우저 로그인 → 앱)를 붙인다.
func (s *Service) WithHandoff(rdb goredis.Cmdable) *Service {
	s.handoff = rdb
	return s
}

// IssueHandoffCode 는 앱에 넘겨줄 1회용 코드를 PKCE 검증값과 함께 맡긴다 (Kotlin IssueHandoffCodeService).
func (s *Service) IssueHandoffCode(ctx context.Context, userID uuid.UUID, codeChallenge string) (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	code := base64.RawURLEncoding.EncodeToString(b)
	return code, s.handoff.Set(ctx, handoffPrefix+code, userID.String()+" "+codeChallenge, HandoffTTL).Err()
}

// ExchangeHandoffCode 는 코드를 PKCE 원본과 대조해 새 로그인 세션을 연다 (Kotlin ExchangeHandoffCodeService).
// 코드는 GETDEL 로 꺼내는 순간 지워져 두 번 쓸 수 없다.
func (s *Service) ExchangeHandoffCode(ctx context.Context, code, codeVerifier string) (TokenPair, error) {
	raw, err := s.handoff.GetDel(ctx, handoffPrefix+code).Result()
	if errors.Is(err, goredis.Nil) {
		return TokenPair{}, ErrInvalidHandoffCode
	}
	if err != nil {
		return TokenPair{}, err
	}
	userText, challenge, ok := strings.Cut(raw, " ")
	userID, perr := uuid.Parse(userText)
	if !ok || perr != nil || !pkceMatches(codeVerifier, challenge) {
		return TokenPair{}, ErrInvalidHandoffCode
	}
	return s.openSession(ctx, userID)
}

// pkceMatches 는 PKCE S256 이다: challenge = base64url(sha256(verifier)), 패딩 없음 (RFC 7636 §4.2). 상수 시간 비교.
func pkceMatches(verifier, challenge string) bool {
	sum := sha256.Sum256([]byte(verifier))
	return subtle.ConstantTimeCompare([]byte(base64.RawURLEncoding.EncodeToString(sum[:])), []byte(challenge)) == 1
}
