package auth

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testSecret = "kukie-test-secret-0123456789abcdef"

// kotlinToken 은 Kotlin(jjwt)이 만드는 모양 그대로 손으로 만든 토큰이다 (exp = 2100년).
// 헤더 {"alg":"HS256"}, 본문 {"jti","sub","type":"access","sid","iat","exp"}, 키 = testSecret 의 UTF-8 바이트.
const kotlinToken = "eyJhbGciOiJIUzI1NiJ9." +
	"eyJqdGkiOiIzZjFjMmI5ZS0xMTExLTQyMjItODMzMy05NDQ0NTU1NTY2NjYiLCJzdWIiOiIwMTkwYTFiMi1jM2Q0LTdlNWYtOGE2Yi03YzhkOWUwZjFhMmIiLCJ0eXBlIjoiYWNjZXNzIiwic2lkIjoiNmIwZjVjMWUtMjIyMi00MzMzLTg0NDQtOTU1NTY2NjY3Nzc3IiwiaWF0IjoxNzY1NDk3NjAwLCJleHAiOjQxMDI0NDQ4MDB9." +
	"eCF4bRLeKZbs9cJt-SvN8XFdVDEG2k5f6MetmJsRRx8"

func TestReadsKotlinToken(t *testing.T) {
	tokens := NewTokens(testSecret, 30*time.Minute, 30*24*time.Hour)

	sub, ok, err := tokens.Parse(kotlinToken, TypeAccess)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, uuid.MustParse("0190a1b2-c3d4-7e5f-8a6b-7c8d9e0f1a2b"), sub.UserID)
	assert.Equal(t, "6b0f5c1e-2222-4333-8444-955566667777", sub.SessionID)

	// 같은 토큰을 refresh 로 읽으면 종류가 달라 ok=false (Kotlin parseByTokenType 이 null)
	_, ok, err = tokens.Parse(kotlinToken, TypeRefresh)
	require.NoError(t, err)
	assert.False(t, ok)
}

func TestWritesKotlinShape(t *testing.T) {
	tokens := NewTokens(testSecret, 30*time.Minute, 30*24*time.Hour)
	userID := uuid.Must(uuid.NewV7())

	tok, err := tokens.Access(userID, "sess-1")
	require.NoError(t, err)

	// 본문을 풀어 Kotlin 이 읽는 필드가 다 있는지 본다
	parts := strings.Split(tok, ".")
	require.Len(t, parts, 3)
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	require.NoError(t, err)
	var body map[string]any
	require.NoError(t, json.Unmarshal(raw, &body))
	assert.Equal(t, userID.String(), body["sub"])
	assert.Equal(t, "access", body["type"])
	assert.Equal(t, "sess-1", body["sid"])
	assert.NotEmpty(t, body["jti"])
	assert.InDelta(t, 30*60, body["exp"].(float64)-body["iat"].(float64), 1)

	header, err := base64.RawURLEncoding.DecodeString(parts[0])
	require.NoError(t, err)
	assert.Contains(t, string(header), `"alg":"HS256"`)
}

func TestParseErrors(t *testing.T) {
	now := time.Now()
	tokens := NewTokens(testSecret, time.Minute, time.Hour)
	tokens.now = func() time.Time { return now }
	tok, err := tokens.Access(uuid.New(), "s")
	require.NoError(t, err)

	t.Run("expired", func(t *testing.T) {
		later := NewTokens(testSecret, time.Minute, time.Hour)
		later.now = func() time.Time { return now.Add(2 * time.Minute) }
		_, _, err := later.Parse(tok, TypeAccess)
		assert.Equal(t, ErrExpiredToken, err)
	})
	t.Run("wrong key", func(t *testing.T) {
		other := NewTokens("another-secret-0123456789abcdef0123", time.Minute, time.Hour)
		_, _, err := other.Parse(tok, TypeAccess)
		assert.Equal(t, ErrInvalidToken, err)
	})
	t.Run("garbage", func(t *testing.T) {
		_, _, err := tokens.Parse("not.a.jwt", TypeAccess)
		assert.Equal(t, ErrInvalidToken, err)
	})
}
