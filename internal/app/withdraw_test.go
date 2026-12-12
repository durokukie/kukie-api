package app

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Kotlin DeleteAccountServiceTest 의 경우를 옮겼다.
func TestWithdraw(t *testing.T) {
	a := newTestApp(t, nil)
	adminID, admin := a.user(t, "관리자", "admin@example.com")
	_, bob := a.user(t, "밥", "bob@example.com")

	// 함께 쓰는 팀: 관리자가 만들고 밥을 들인다
	shared := decode[map[string]any](t, a.do("POST", "/teams", `{"name":"Shared"}`, admin...))["id"].(string)
	inv := decode[map[string]any](t, a.do("POST", "/teams/"+shared+"/invitations", `{"email":"bob@example.com"}`, admin...))["id"].(string)
	require.Equal(t, 204, a.do("POST", "/teams/invitations/"+inv+"/accept", "", bob...).Code)
	// 관리자 혼자인 팀
	alone := decode[map[string]any](t, a.do("POST", "/teams", `{"name":"Alone"}`, admin...))["id"].(string)

	st, cd := a.errCode("DELETE", "/users/me", "", admin)
	assert.Equal(t, [2]any{409, "LAST_ADMIN_OF_TEAM"}, [2]any{st, cd}, "밥이 남은 팀의 유일한 관리자")
	var teams int
	require.NoError(t, a.pool.QueryRow(t.Context(), `select count(*) from tbl_team where id = $1`, alone).Scan(&teams))
	assert.Equal(t, 1, teams, "거절되면 아무것도 지우지 않는다")

	// 밥은 그냥 구성원이라 나갈 수 있다
	_, err := a.pool.Exec(t.Context(), `insert into tbl_notification (id, user_id, kind, created_at, updated_at) select gen_random_uuid(), id, 'TEAM_JOINED', now(), now() from tbl_user where email = 'bob@example.com'`)
	require.NoError(t, err)
	rec := a.do("DELETE", "/users/me", "", bob...)
	require.Equal(t, 204, rec.Code, rec.Body.String())
	assert.NotEmpty(t, rec.Header().Values("Set-Cookie"), "쿠키를 지운다")
	var name, email string
	var deleted bool
	require.NoError(t, a.pool.QueryRow(t.Context(),
		`select name, email, deleted_at is not null from tbl_user where name = '탈퇴한 사용자'`).Scan(&name, &email, &deleted))
	assert.Regexp(t, `^deleted\+[0-9a-f-]{36}@deleted\.invalid$`, email)
	assert.True(t, deleted)
	var n int
	require.NoError(t, a.pool.QueryRow(t.Context(), `select count(*) from tbl_notification`).Scan(&n))
	assert.Zero(t, n, "알림을 지운다")
	require.NoError(t, a.pool.QueryRow(t.Context(), `select count(*) from tbl_team_membership where team_id = $1`, shared).Scan(&n))
	assert.Equal(t, 1, n, "함께 쓰는 팀에서는 빠지기만 한다")
	assert.Equal(t, 401, a.do("GET", "/users/me", "", bob...).Code, "탈퇴한 회원은 /users/me 를 못 쓴다")
	assert.Equal(t, 204, a.do("POST", "/users/verification-code", `{"email":"bob@example.com"}`).Code,
		"같은 이메일로 다시 가입할 수 있다 (코드 받기가 409 가 아니다)")

	// 이제 관리자는 혼자이니 두 팀 다 같이 지워진다
	require.Equal(t, 204, a.do("DELETE", "/users/me", "", admin...).Code)
	require.NoError(t, a.pool.QueryRow(t.Context(), `select count(*) from tbl_team`).Scan(&n))
	assert.Zero(t, n)
	keys, err := a.rdb.Client.Keys(t.Context(), "refresh-token:*"+adminID.String()+"*").Result()
	require.NoError(t, err)
	assert.Empty(t, keys, "로그인 세션을 모두 지운다")
}
