// Package auth 는 로그인이다: JWT, 쿠키, 리프레시 세션(Redis), GitHub OAuth, 인증 미들웨어.
// Kotlin 의 auth 패키지와 global/security 의 JwtTokenProvider·AuthCookies·AuthenticationInterceptor 를 옮겼다.
package auth

import (
	"errors"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

// 토큰 종류 (claim "type"). Kotlin TokenType 과 같은 값이다.
const (
	TypeAccess  = "access"
	TypeRefresh = "refresh"
	// TypeHostingAgent 는 호스팅 에이전트 토큰이다 (1시간). 에이전트 API(RequiredAgent)만 받는다.
	TypeHostingAgent = "hosting_agent"
)

// claims 는 Kotlin(jjwt)이 만드는 토큰과 같은 필드다.
//
//	{"jti": 무작위 UUID, "sub": 사용자 UUID, "type": "access"|"refresh", "sid": 로그인 세션 id, "iat": …, "exp": …}
//
// jwt.RegisteredClaims 를 이름 없이 넣어(임베딩) jti·sub·iat·exp 를 물려받고, 우리 필드 둘만 더한다.
type claims struct {
	jwt.RegisteredClaims
	Type      string `json:"type"`
	SessionID string `json:"sid,omitempty"`
}

// Subject 는 토큰의 주인과 로그인 세션이다. 세션 도입 전 토큰은 SessionID 가 빈 문자열이다.
type Subject struct {
	UserID    uuid.UUID
	SessionID string
}

// Tokens 는 HS256 JWT 를 만들고 읽는다. 키가 Kotlin 의 JWT_SECRET 과 같으면 서로의 토큰을 읽는다.
type Tokens struct {
	key        []byte
	accessTTL  time.Duration
	refreshTTL time.Duration
	now        func() time.Time // 테스트에서 시간을 바꾸려고 함수로 둔다
}

// NewTokens 는 Kotlin 처럼 비밀 문자열의 UTF-8 바이트를 그대로 HMAC 키로 쓴다.
func NewTokens(secret string, accessTTL, refreshTTL time.Duration) *Tokens {
	return &Tokens{key: []byte(secret), accessTTL: accessTTL, refreshTTL: refreshTTL, now: time.Now}
}

// Access 는 액세스 토큰을 만든다.
func (t *Tokens) Access(userID uuid.UUID, sessionID string) (string, error) {
	return t.sign(userID, sessionID, TypeAccess, t.accessTTL)
}

// Refresh 는 리프레시 토큰을 만든다.
func (t *Tokens) Refresh(userID uuid.UUID, sessionID string) (string, error) {
	return t.sign(userID, sessionID, TypeRefresh, t.refreshTTL)
}

func (t *Tokens) sign(userID uuid.UUID, sessionID, typ string, ttl time.Duration) (string, error) {
	now := t.now()
	c := claims{
		RegisteredClaims: jwt.RegisteredClaims{
			ID:        uuid.NewString(),
			Subject:   userID.String(),
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(ttl)),
		},
		Type:      typ,
		SessionID: sessionID,
	}
	// jjwt 는 헤더에 alg 만 넣는다. golang-jwt 는 typ:"JWT" 도 넣지만, 읽는 쪽은 둘 다 상관하지 않는다.
	return jwt.NewWithClaims(jwt.SigningMethodHS256, c).SignedString(t.key)
}

// HostingAgent 는 호스팅 에이전트 토큰을 만든다 (Kotlin generateHostingAgentToken, 1시간).
func (t *Tokens) HostingAgent(userID uuid.UUID) (string, error) {
	return t.sign(userID, "", TypeHostingAgent, time.Hour)
}

// Parse 는 서명·만료를 확인하고 종류가 want 인지 본다.
//
// Kotlin 과 같은 규칙: 만료면 ErrExpiredToken, 서명이 틀리거나 깨졌으면 ErrInvalidToken,
// 종류가 다르거나 sub 가 UUID 가 아니면 ok=false (부른 쪽이 ErrInvalidToken 으로 바꾼다).
func (t *Tokens) Parse(token, want string) (Subject, bool, error) {
	var c claims
	_, err := jwt.ParseWithClaims(token, &c, func(*jwt.Token) (any, error) { return t.key, nil },
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithTimeFunc(t.now),
	)
	switch {
	case errors.Is(err, jwt.ErrTokenExpired):
		return Subject{}, false, ErrExpiredToken
	case err != nil:
		return Subject{}, false, ErrInvalidToken
	}
	if c.Type != want {
		return Subject{}, false, nil
	}
	userID, err := uuid.Parse(c.Subject)
	if err != nil {
		return Subject{}, false, nil
	}
	return Subject{UserID: userID, SessionID: c.SessionID}, true, nil
}
