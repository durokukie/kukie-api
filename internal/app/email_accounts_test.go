package app

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Kotlin UserIntegrationTest·AuthIntegrationTest 의 이메일 계정 경우를 옮겼다. 메일은 보내지 않고(MAIL_SENDER=log)
// 코드는 Kotlin 과 같은 Redis 키에서 읽는다.
func TestEmailAccounts(t *testing.T) {
	a := newTestApp(t, nil)
	code := func(prefix, email string) string {
		v, err := a.rdb.Client.Get(t.Context(), prefix+email).Result()
		require.NoError(t, err)
		return v
	}

	t.Run("인증 코드를 받아 가입하고 이메일로 로그인한다", func(t *testing.T) {
		require.Equal(t, 204, a.do("POST", "/users/verification-code", `{"email":"New@Example.com"}`).Code)
		c := code("verification-code:", "new@example.com")
		assert.Len(t, c, 6)
		ttl, _ := a.rdb.Client.TTL(t.Context(), "verification-code:new@example.com").Result()
		assert.InDelta(t, 180, ttl.Seconds(), 5, "3분")

		st, cd := a.errCode("POST", "/users", `{"name":"새사람","email":"new@example.com","password":"pa55word!","verificationCode":"000000"}`, nil)
		if c != "000000" {
			assert.Equal(t, [2]any{400, "INVALID_VERIFICATION_CODE"}, [2]any{st, cd})
		}
		require.Equal(t, 201, a.do("POST", "/users", `{"name":"새사람","email":"NEW@example.com","password":"pa55word!","verificationCode":"`+c+`"}`).Code)
		_, err := a.rdb.Client.Get(t.Context(), "verification-code:new@example.com").Result()
		assert.Error(t, err, "쓴 코드는 지운다")

		rec := a.do("POST", "/auth/login", `{"email":"new@example.com","password":"pa55word!"}`)
		require.Equal(t, 200, rec.Code, rec.Body.String())
		body := decode[map[string]any](t, rec)
		assert.NotEmpty(t, body["accessToken"])
		assert.NotEmpty(t, rec.Header().Values("Set-Cookie"), "쿠키도 굽는다")
		st, cd = a.errCode("POST", "/auth/login", `{"email":"new@example.com","password":"wrong-pass"}`, nil)
		assert.Equal(t, [2]any{401, "INVALID_CREDENTIALS"}, [2]any{st, cd})
		st, cd = a.errCode("POST", "/auth/login", `{"email":"nobody@example.com","password":"pa55word!"}`, nil)
		assert.Equal(t, [2]any{401, "INVALID_CREDENTIALS"}, [2]any{st, cd}, "없는 이메일도 같은 답")
	})

	t.Run("가입한 이메일로는 인증 코드를 받지 못하고, 입력 검증은 Kotlin 문구다", func(t *testing.T) {
		st, cd := a.errCode("POST", "/users/verification-code", `{"email":"NEW@example.com"}`, nil)
		assert.Equal(t, [2]any{409, "DUPLICATED_EMAIL"}, [2]any{st, cd}, "대소문자는 맞춰 본다")
		st, _ = a.errCode("POST", "/users/verification-code", `{"email":" new@example.com "}`, nil)
		assert.Equal(t, 400, st, "앞뒤 공백은 Kotlin 처럼 @Email 에서 거절한다")
		rec := a.do("POST", "/users", `{"name":"x","email":"x@example.com","password":"has space1","verificationCode":"123456"}`)
		assert.Equal(t, 400, rec.Code)
		assert.Contains(t, rec.Body.String(), "비밀번호는 공백 없이 영문, 숫자, 특수문자만 사용할 수 있습니다.")
		rec = a.do("POST", "/users", `{"name":"x","email":"x@example.com","password":"short","verificationCode":"123456"}`)
		assert.Contains(t, rec.Body.String(), "size must be between 8 and 72")
	})

	t.Run("이름과 비밀번호를 바꾼다", func(t *testing.T) {
		login := decode[map[string]any](t, a.do("POST", "/auth/login", `{"email":"new@example.com","password":"pa55word!"}`))
		h := []string{"Authorization", "Bearer " + login["accessToken"].(string)}
		rec := a.do("PUT", "/users/me", `{"name":"바뀐사람"}`, h...)
		require.Equal(t, 200, rec.Code, rec.Body.String())
		me := decode[map[string]any](t, rec)
		assert.Equal(t, "바뀐사람", me["name"])
		assert.Equal(t, true, me["hasPassword"])
		assert.NotContains(t, me, "servingEnabled", "Kotlin UserResponse.from 은 서빙·호스팅 칸이 없다")

		st, cd := a.errCode("PUT", "/users/me/password", `{"currentPassword":"wrong","newPassword":"newpa55!"}`, h)
		assert.Equal(t, [2]any{400, "INVALID_CURRENT_PASSWORD"}, [2]any{st, cd})
		st, cd = a.errCode("PUT", "/users/me/password", `{"currentPassword":"pa55word!","newPassword":"pa55word!"}`, h)
		assert.Equal(t, [2]any{400, "SAME_PASSWORD"}, [2]any{st, cd})
		require.Equal(t, 204, a.do("PUT", "/users/me/password", `{"currentPassword":"pa55word!","newPassword":"newpa55!"}`, h...).Code)
		assert.Equal(t, 200, a.do("POST", "/auth/login", `{"email":"new@example.com","password":"newpa55!"}`).Code)

		_, github := a.user(t, "깃허브", "gh@example.com")
		st, cd = a.errCode("PUT", "/users/me/password", `{"currentPassword":"whatever","newPassword":"newpa55!"}`, github)
		assert.Equal(t, [2]any{400, "PASSWORD_NOT_SET"}, [2]any{st, cd})
	})

	t.Run("비밀번호 재설정: 없는 이메일도 204, 코드로 바꾼다", func(t *testing.T) {
		assert.Equal(t, 204, a.do("POST", "/auth/password-reset/code", `{"email":"nobody@example.com"}`).Code)
		_, err := a.rdb.Client.Get(t.Context(), "password-reset-code:nobody@example.com").Result()
		assert.Error(t, err, "가입하지 않은 이메일에는 코드를 만들지 않는다")

		require.Equal(t, 204, a.do("POST", "/auth/password-reset/code", `{"email":"New@example.com"}`).Code)
		c := code("password-reset-code:", "new@example.com")
		st, cd := a.errCode("POST", "/auth/password-reset", `{"email":"new@example.com","verificationCode":"`+wrongCode(c)+`","newPassword":"reset123!"}`, nil)
		assert.Equal(t, [2]any{400, "INVALID_VERIFICATION_CODE"}, [2]any{st, cd})
		require.Equal(t, 204, a.do("POST", "/auth/password-reset", `{"email":"new@example.com","verificationCode":"`+c+`","newPassword":"reset123!"}`).Code)
		assert.Equal(t, 200, a.do("POST", "/auth/login", `{"email":"new@example.com","password":"reset123!"}`).Code)
		st, _ = a.errCode("POST", "/auth/password-reset", `{"email":"new@example.com","verificationCode":"`+c+`","newPassword":"again123!"}`, nil)
		assert.Equal(t, 400, st, "쓴 코드는 다시 못 쓴다")
	})
}

func wrongCode(c string) string {
	if c == "000000" {
		return "111111"
	}
	return "000000"
}
