package app

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/durokukie/kukie-api/internal/team"
)

type teamBody struct {
	ID             string         `json:"id"`
	Name           string         `json:"name"`
	Role           string         `json:"role"`
	ReportSchedule map[string]any `json:"reportSchedule"`
}

// errCode 는 오류 응답의 code 를 꺼낸다.
func (a testApp) errCode(method, path, body string, h []string) (int, string) {
	rec := a.do(method, path, body, h...)
	if rec.Code < 400 {
		return rec.Code, ""
	}
	return rec.Code, decode[map[string]string](a.t, rec)["code"]
}

// 3단계 끝난 기준: 팀 만들기 → 초대 → 초대함 → 수락 → 권한 → 역할 변경 알림 → 일정 → 나가기·내보내기 → 삭제.
func TestTeamFlow(t *testing.T) {
	a := newTestApp(t, nil)
	adminID, admin := a.user(t, "관리자", "admin@example.com")
	bobID, bob := a.user(t, "Bob", "bob@example.com")
	_, carol := a.user(t, "Carol", "carol@example.com")

	// 1. 만들기 → 201, 만든 사람은 ADMIN, 기본 보고서 일정
	rec := a.do("POST", "/teams", `{"name":"Kukie"}`, admin...)
	require.Equal(t, 201, rec.Code, rec.Body.String())
	created := decode[teamBody](t, rec)
	assert.Equal(t, "ADMIN", created.Role)
	assert.Equal(t, map[string]any{"enabled": true, "day": "MONDAY", "time": "09:00:00", "timeZone": "Asia/Seoul",
		"nextAt": created.ReportSchedule["nextAt"]}, created.ReportSchedule)
	assert.NotContains(t, created.ReportSchedule["nextAt"], "Z", "시간대 없는 LocalDateTime 모양")
	teamPath := "/teams/" + created.ID

	rec = a.do("GET", "/teams", "", admin...)
	require.Equal(t, 200, rec.Code)
	assert.Len(t, decode[[]teamBody](t, rec), 1)
	rec = a.do("GET", "/teams", "", bob...)
	assert.Equal(t, "[]", strings.TrimSpace(rec.Body.String()), "팀이 없으면 빈 배열 (null 아님)")

	// 2. 팀 이름 검증
	for _, bad := range []string{`{"name":"  "}`, `{"name":"a\nb"}`, `{"name":"` + strings.Repeat("가", 51) + `"}`, `{}`} {
		st, c := a.errCode("POST", "/teams", bad, admin)
		assert.Equal(t, 400, st, bad)
		assert.Equal(t, "BAD_REQUEST", c, bad)
	}
	st, _ := a.errCode("POST", "/teams", `{"name":"`+strings.Repeat("가", 50)+`"}`, admin)
	assert.Equal(t, 201, st, "50자는 된다")

	// 3. 남의 팀은 못 본다
	st, c := a.errCode("GET", teamPath+"/members", "", bob)
	assert.Equal(t, []any{403, "NOT_TEAM_MEMBER"}, []any{st, c})
	st, c = a.errCode("GET", "/teams/not-a-uuid/members", "", bob)
	assert.Equal(t, []any{400, "BAD_REQUEST"}, []any{st, c})
	st, c = a.errCode("GET", teamPath+"/members", "", nil)
	assert.Equal(t, []any{401, "UNAUTHORIZED"}, []any{st, c})

	// 4. 초대 → 같은 주소 다시 → 409
	rec = a.do("POST", teamPath+"/invitations", `{"email":"Bob@Example.com"}`, admin...)
	require.Equal(t, 201, rec.Code, rec.Body.String())
	inv := decode[map[string]any](t, rec)
	assert.Equal(t, "bob@example.com", inv["email"])
	assert.Equal(t, "PENDING", inv["status"])
	st, c = a.errCode("POST", teamPath+"/invitations", `{"email":"bob@example.com"}`, admin)
	assert.Equal(t, []any{409, "INVITATION_ALREADY_SENT"}, []any{st, c})
	st, _ = a.errCode("POST", teamPath+"/invitations", `{"email":"not-an-email"}`, admin)
	assert.Equal(t, 400, st)

	// 5. Bob 의 초대함
	rec = a.do("GET", "/inbox", "", bob...)
	require.Equal(t, 200, rec.Code)
	box := decode[map[string][]map[string]any](t, rec)
	require.Len(t, box["invitations"], 1)
	assert.Equal(t, "관리자", box["invitations"][0]["invitedBy"])
	assert.Equal(t, "Kukie", box["invitations"][0]["team"].(map[string]any)["name"])
	assert.Empty(t, box["notifications"])

	// 6. 남의 초대는 못 받는다 → Bob 수락 → 멤버 2명
	invID := inv["id"].(string)
	st, c = a.errCode("POST", "/teams/invitations/"+invID+"/accept", "", carol)
	assert.Equal(t, []any{403, "NOT_MY_INVITATION"}, []any{st, c})
	assert.Equal(t, 204, a.do("POST", "/teams/invitations/"+invID+"/accept", "", bob...).Code)
	st, c = a.errCode("POST", "/teams/invitations/"+invID+"/accept", "", bob)
	assert.Equal(t, []any{409, "ALREADY_TEAM_MEMBER"}, []any{st, c})

	rec = a.do("GET", teamPath+"/members", "", bob...)
	require.Equal(t, 200, rec.Code)
	members := decode[[]map[string]any](t, rec)
	require.Len(t, members, 2)
	assert.Equal(t, "MEMBER", members[1]["role"])
	assert.Nil(t, members[1]["avatarUrl"])
	assert.NotEmpty(t, members[1]["joinedAt"])

	// 7. 멤버는 관리자 일을 못 한다. 이미 멤버면 초대 409
	st, c = a.errCode("PATCH", teamPath, `{"name":"x"}`, bob)
	assert.Equal(t, []any{403, "INSUFFICIENT_TEAM_ROLE"}, []any{st, c})
	st, c = a.errCode("POST", teamPath+"/invitations", `{"email":"bob@example.com"}`, admin)
	assert.Equal(t, []any{409, "ALREADY_TEAM_MEMBER"}, []any{st, c})

	// 8. 보낸 초대 목록: 처리된 시각과 초대한 사람
	rec = a.do("GET", teamPath+"/invitations", "", admin...)
	require.Equal(t, 200, rec.Code)
	sent := decode[[]map[string]any](t, rec)
	require.Len(t, sent, 1)
	assert.Equal(t, "ACCEPTED", sent[0]["status"])
	assert.NotNil(t, sent[0]["respondedAt"])
	assert.Equal(t, map[string]any{"id": adminID.String(), "name": "관리자"}, sent[0]["invitedBy"])

	// 9. 역할 변경 → 알림 → 읽음
	assert.Equal(t, 204, a.do("PATCH", teamPath+"/members/"+bobID.String(), `{"role":"ADMIN"}`, admin...).Code)
	box = decode[map[string][]map[string]any](t, a.do("GET", "/inbox", "", bob...))
	require.Len(t, box["notifications"], 1)
	n := box["notifications"][0]
	assert.Equal(t, "TEAM_ROLE_CHANGED", n["kind"])
	assert.Equal(t, map[string]any{"teamId": created.ID, "teamName": "Kukie", "role": "ADMIN"}, n["payload"])
	assert.Nil(t, n["readAt"])
	st, c = a.errCode("POST", "/inbox/notifications/"+n["id"].(string)+"/read", "", carol)
	assert.Equal(t, []any{403, "NOT_MY_NOTIFICATION"}, []any{st, c})
	assert.Equal(t, 204, a.do("POST", "/inbox/notifications/"+n["id"].(string)+"/read", "", bob...).Code)
	box = decode[map[string][]map[string]any](t, a.do("GET", "/inbox", "", bob...))
	assert.NotNil(t, box["notifications"][0]["readAt"])
	st, c = a.errCode("POST", "/inbox/notifications/"+uuid.NewString()+"/read", "", bob)
	assert.Equal(t, []any{404, "NOTIFICATION_NOT_FOUND"}, []any{st, c})

	// 10. 이름·보고서 일정
	rec = a.do("PATCH", teamPath, `{"name":"Kukie 2"}`, bob...)
	require.Equal(t, 200, rec.Code, rec.Body.String())
	assert.Equal(t, "Kukie 2", decode[teamBody](t, rec).Name)
	rec = a.do("PUT", teamPath+"/report-schedule", `{"enabled":false,"day":"SUNDAY","time":"18:30","timeZone":"America/New_York"}`, admin...)
	require.Equal(t, 200, rec.Code, rec.Body.String())
	assert.Equal(t, map[string]any{"enabled": false, "day": "SUNDAY", "time": "18:30:00", "timeZone": "America/New_York", "nextAt": nil},
		decode[teamBody](t, rec).ReportSchedule)
	st, c = a.errCode("PUT", teamPath+"/report-schedule", `{"enabled":true,"day":"MONDAY","time":"09:00","timeZone":"Mars/Base"}`, admin)
	assert.Equal(t, []any{400, "INVALID_REPORT_ZONE"}, []any{st, c})

	// 11. 메일 링크로 수락 (두 번 눌러도 된다), 틀린 링크
	rec = a.do("POST", teamPath+"/invitations", `{"email":"carol@example.com"}`, admin...)
	require.Equal(t, 201, rec.Code)
	carolInv := uuid.MustParse(decode[map[string]any](t, rec)["id"].(string))
	token, err := team.NewLinkCodec(testSecret).Encode(carolInv)
	require.NoError(t, err)
	for range 2 {
		rec = a.do("POST", "/teams/invitations/accept", `{"token":"`+token+`"}`, carol...)
		require.Equal(t, 200, rec.Code, rec.Body.String())
		assert.Equal(t, "MEMBER", decode[teamBody](t, rec).Role)
	}
	loginToken, _ := a.tokens.Access(bobID, "s")
	for _, bad := range []string{"garbage", loginToken} {
		st, c = a.errCode("POST", "/teams/invitations/accept", `{"token":"`+bad+`"}`, carol)
		assert.Equal(t, []any{400, "INVALID_INVITATION_LINK"}, []any{st, c}, "로그인 토큰은 초대 링크로 못 쓴다")
	}

	// 12. 거절, 만료, 취소
	_, dave := a.user(t, "Dave", "dave@example.com")
	rec = a.do("POST", teamPath+"/invitations", `{"email":"dave@example.com"}`, admin...)
	daveInv := decode[map[string]any](t, rec)["id"].(string)
	assert.Equal(t, 204, a.do("POST", "/teams/invitations/"+daveInv+"/decline", "", dave...).Code)
	st, c = a.errCode("POST", "/teams/invitations/"+daveInv+"/decline", "", dave)
	assert.Equal(t, []any{409, "INVITATION_NOT_PENDING"}, []any{st, c})

	_, eve := a.user(t, "Eve", "eve@example.com")
	rec = a.do("POST", teamPath+"/invitations", `{"email":"eve@example.com"}`, admin...)
	eveInv := decode[map[string]any](t, rec)["id"].(string)
	_, err = a.pool.Exec(t.Context(), `update tbl_team_invitation set expires_at = now() - interval '1 day' where id = $1`, eveInv)
	require.NoError(t, err)
	st, c = a.errCode("POST", "/teams/invitations/"+eveInv+"/accept", "", eve)
	assert.Equal(t, []any{410, "INVITATION_EXPIRED"}, []any{st, c})
	assert.Empty(t, decode[map[string][]map[string]any](t, a.do("GET", "/inbox", "", eve...))["invitations"], "만료된 초대는 초대함에 없다")
	rec = a.do("POST", teamPath+"/invitations", `{"email":"eve@example.com"}`, admin...)
	require.Equal(t, 201, rec.Code, "만료된 대기 초대는 정리하고 새로 보낸다")
	newEveInv := decode[map[string]any](t, rec)["id"].(string)

	rec = a.do("POST", "/teams", `{"name":"Other"}`, carol...)
	otherPath := "/teams/" + decode[teamBody](t, rec).ID
	st, c = a.errCode("DELETE", otherPath+"/invitations/"+newEveInv, "", carol)
	assert.Equal(t, []any{404, "INVITATION_NOT_FOUND"}, []any{st, c}, "다른 팀의 초대는 숨긴다")
	assert.Equal(t, 204, a.do("DELETE", teamPath+"/invitations/"+newEveInv, "", admin...).Code)
	st, c = a.errCode("DELETE", teamPath+"/invitations/"+newEveInv, "", admin)
	assert.Equal(t, []any{409, "INVITATION_NOT_PENDING"}, []any{st, c})

	// 13. 마지막 관리자 지키기, 자기 자신 내보내기
	st, c = a.errCode("DELETE", otherPath+"/members/me", "", carol)
	assert.Equal(t, []any{409, "ADMIN_REQUIRED"}, []any{st, c})
	st, c = a.errCode("PATCH", otherPath+"/members/"+uuid.NewString(), `{"role":"MEMBER"}`, carol)
	assert.Equal(t, []any{403, "NOT_TEAM_MEMBER"}, []any{st, c}, "대상이 멤버가 아니면 NOT_TEAM_MEMBER")
	st, c = a.errCode("DELETE", teamPath+"/members/"+adminID.String(), "", admin)
	assert.Equal(t, []any{400, "CANNOT_REMOVE_SELF"}, []any{st, c})

	// 관리자 둘(admin, bob)이면 admin 이 나갈 수 있다. 그다음 bob 이 마지막 관리자
	assert.Equal(t, 204, a.do("DELETE", teamPath+"/members/me", "", admin...).Code)
	st, c = a.errCode("PATCH", teamPath+"/members/"+bobID.String(), `{"role":"MEMBER"}`, bob)
	assert.Equal(t, []any{409, "ADMIN_REQUIRED"}, []any{st, c})

	// 14. 삭제
	assert.Equal(t, 204, a.do("DELETE", teamPath, "", bob...).Code)
	assert.Equal(t, "[]", strings.TrimSpace(a.do("GET", "/teams", "", bob...).Body.String()))
	st, c = a.errCode("GET", teamPath+"/members", "", bob)
	assert.Equal(t, []any{403, "NOT_TEAM_MEMBER"}, []any{st, c})
	var left int
	require.NoError(t, a.pool.QueryRow(t.Context(), `select count(*) from tbl_team_invitation where team_id = $1`, created.ID).Scan(&left))
	assert.Zero(t, left, "초대도 함께 지운다")
}
