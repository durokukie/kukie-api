package app

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type conversationBody struct {
	ID        string `json:"id"`
	ClusterID string `json:"clusterId"`
	Namespace string `json:"namespace"`
	TeamID    string `json:"teamId"`
	UserID    string `json:"userId"`
	Title     string `json:"title"`
	Shared    bool   `json:"shared"`
	Version   int    `json:"version"`
	CreatedAt string `json:"createdAt"`
	UpdatedAt string `json:"updatedAt"`
	Running   bool   `json:"running"`
}

type detailBody struct {
	Conversation conversationBody `json:"conversation"`
	Session      struct {
		Context   string   `json:"context"`
		Namespace string   `json:"namespace"`
		Pending   []string `json:"pending"`
	} `json:"session"`
	Turns []map[string]any `json:"turns"`
}

// run 은 대화에 요청 기록 하나를 넣는다 (6단계 내부 API 전에는 에이전트 대신 DB 에 바로).
func (a testApp) run(t *testing.T, conversationID string, turnNo int, status, payload string) uuid.UUID {
	t.Helper()
	id := uuid.Must(uuid.NewV7())
	var p any
	if payload != "" {
		p = payload
	}
	_, err := a.pool.Exec(t.Context(), `insert into tbl_chat_run
		(id, session_id, request_id, turn_no, kind, mode, status, input_text, response_payload, started_at, created_at, updated_at)
		values ($1, $2, $3, $4, 'chat', 'ask', $5, 'hi', $6::jsonb, now(), now(), now())`,
		id, conversationID, "req-"+id.String(), turnNo, status, p)
	require.NoError(t, err)
	return id
}

// 6단계 대화: 만들기 → 목록(공개 범위) → 상세(요청 기록·대기 계획) → 이름 바꾸기 → 삭제(권한·진행 중 요청).
func TestConversationFlow(t *testing.T) {
	a := newTestApp(t, nil)
	adminID, admin := a.user(t, "관리자", "admin@example.com")
	bobID, bob := a.user(t, "Bob", "bob@example.com")
	_, carol := a.user(t, "Carol", "carol@example.com")

	teamID := uuid.MustParse(decode[teamBody](t, a.do("POST", "/teams", `{"name":"Kukie"}`, admin...)).ID)
	otherTeam := uuid.MustParse(decode[teamBody](t, a.do("POST", "/teams", `{"name":"Other"}`, carol...)).ID)
	inv := decode[map[string]any](t, a.do("POST", "/teams/"+teamID.String()+"/invitations", `{"email":"bob@example.com"}`, admin...))
	require.Equal(t, 204, a.do("POST", "/teams/invitations/"+inv["id"].(string)+"/accept", "", bob...).Code)

	gen := a.cluster(t, teamID, adminID, "dev", "GENERIC", "default")
	eks := a.cluster(t, teamID, adminID, "prod-eks", "EKS", "app")
	_, err := a.pool.Exec(t.Context(), `update tbl_cluster set access_level = 'limited' where id = $1`, eks)
	require.NoError(t, err)
	foreign := a.cluster(t, otherTeam, adminID, "theirs", "GENERIC", "default")

	// 1. 만들기: 기본은 private·「새 대화」·등록한 namespace
	rec := a.do("POST", "/conversations", `{"clusterId":"`+gen+`"}`, bob...)
	require.Equal(t, 201, rec.Code, rec.Body.String())
	created := decode[detailBody](t, rec)
	mine := created.Conversation
	assert.Equal(t, "새 대화", mine.Title)
	assert.False(t, mine.Shared)
	assert.Equal(t, 1, mine.Version)
	assert.Equal(t, "default", mine.Namespace)
	assert.Equal(t, teamID.String(), mine.TeamID, "대화의 팀은 클러스터가 정한다")
	assert.Equal(t, bobID.String(), mine.UserID)
	assert.NotContains(t, mine.CreatedAt, "Z")
	assert.Equal(t, "ctx", created.Session.Context)
	assert.Equal(t, []string{}, created.Session.Pending)
	assert.Nil(t, created.Turns, "만들기 응답에는 turns 가 없다")
	assert.Len(t, decode[map[string]map[string]any](t, rec)["conversation"], 11, "Kotlin ChatResponse 필드 11개")

	rec = a.do("POST", "/conversations",
		`{"clusterId":"`+gen+`","teamId":"`+teamID.String()+`","title":"  배포 점검  ","shared":true,"namespace":" team-a "}`, admin...)
	require.Equal(t, 201, rec.Code, rec.Body.String())
	shared := decode[detailBody](t, rec).Conversation
	assert.Equal(t, "배포 점검", shared.Title)
	assert.True(t, shared.Shared)
	assert.Equal(t, "team-a", shared.Namespace)

	for body, want := range map[string]string{
		`{}`:                 "CLUSTER_REQUIRED",
		`{"clusterId":null}`: "CLUSTER_REQUIRED",
		`{"clusterId":"` + gen + `","teamId":"` + otherTeam.String() + `"}`:      "CLUSTER_TEAM_MISMATCH",
		`{"clusterId":"` + gen + `","namespace":"kube-system"}`:                  "INVALID_NAMESPACE",
		`{"clusterId":"` + gen + `","namespace":"Team_A"}`:                       "INVALID_NAMESPACE",
		`{"clusterId":"` + eks + `","namespace":"other"}`:                        "NAMESPACE_NOT_ALLOWED",
		`{"clusterId":"` + foreign + `"}`:                                        "NOT_FOUND",
		`{"clusterId":"nope"}`:                                                   "BAD_REQUEST",
		`{"clusterId":"` + gen + `","title":"` + strings.Repeat("가", 201) + `"}`: "BAD_REQUEST",
	} {
		_, cd := a.errCode("POST", "/conversations", body, bob)
		assert.Equal(t, want, cd, body)
	}
	rec = a.do("POST", "/conversations", `{"clusterId":"`+eks+`","namespace":"app"}`, bob...)
	assert.Equal(t, 201, rec.Code, "limited EKS 도 등록한 namespace 는 된다")
	eksConv := decode[detailBody](t, rec).Conversation

	// 2. 목록: 내 private + 팀 shared. 남의 private 은 안 보인다. 최근에 바뀐 것부터
	ids := func(h []string, query string) []string {
		var out []string
		for _, c := range decode[[]conversationBody](t, a.do("GET", "/conversations"+query, "", h...)) {
			out = append(out, c.ID)
		}
		return out
	}
	assert.Equal(t, []string{eksConv.ID, shared.ID, mine.ID}, ids(bob, ""))
	assert.Equal(t, []string{shared.ID}, ids(admin, ""), "Bob 의 private 대화는 관리자도 못 본다")
	assert.Equal(t, []string{shared.ID, mine.ID}, ids(bob, "?clusterId="+gen))
	assert.Empty(t, ids(carol, ""))
	assert.Equal(t, "[]", strings.TrimSpace(a.do("GET", "/conversations", "", carol...).Body.String()), "없으면 빈 배열")

	// 3. 상세: 요청 기록과 오류 응답, 승인 대기 계획
	a.run(t, shared.ID, 1, "completed", `{"kind":"answer","text":"ok"}`)
	a.run(t, shared.ID, 2, "failed", `{"kind":"error","code":"LLM_DOWN","message":"x"}`)
	waiting := a.run(t, shared.ID, 3, "awaiting_approval", "")
	for i, st := range []string{"WAITING_APPROVAL", "APPLIED", "EXECUTING"} {
		_, err := a.pool.Exec(t.Context(), `insert into tbl_action_plan
			(id, code, run_id, tool_call_id, tool_name, status, risk, payload, request_hash, decision, execution_result,
			 failure_reason, applied_at, created_at, updated_at)
			values ($1, $2, $3, $4, 'kubectl', $5, 'low', '{}', 'h', $6::jsonb, $7::jsonb, null, $8, now() + make_interval(secs => $9), now())`,
			uuid.Must(uuid.NewV7()), "AP-"+st, waiting, "call-"+st, st,
			map[bool]any{true: `{}`, false: nil}[st != "WAITING_APPROVAL"], map[bool]any{true: `{}`, false: nil}[st == "APPLIED"],
			map[bool]any{true: "2026-01-01", false: nil}[st == "APPLIED"], i)
		require.NoError(t, err, st)
	}
	rec = a.do("GET", "/conversations/"+shared.ID, "", bob...)
	require.Equal(t, 200, rec.Code, rec.Body.String())
	d := decode[detailBody](t, rec)
	assert.False(t, d.Conversation.Running, "승인 대기는 running 이 아니다")
	assert.Equal(t, []string{"call-WAITING_APPROVAL", "call-EXECUTING"}, d.Session.Pending)
	require.Len(t, d.Turns, 3)
	assert.Equal(t, map[string]any{"kind": "answer", "text": "ok"}, d.Turns[0]["payload"])
	assert.Nil(t, d.Turns[0]["error"])
	assert.Nil(t, d.Turns[1]["payload"])
	assert.Equal(t, map[string]any{"code": "LLM_DOWN", "message": "x"}, d.Turns[1]["error"], "오류에서는 kind 를 뺀다")
	assert.Equal(t, float64(3), d.Turns[2]["seq"])
	assert.Equal(t, "awaiting_approval", d.Turns[2]["status"])
	assert.Nil(t, d.Turns[2]["finishedAt"])
	assert.Len(t, d.Turns[0], 11, "Kotlin TurnResponse 필드 11개")

	running := a.run(t, mine.ID, 1, "running", "")
	assert.True(t, decode[detailBody](t, a.do("GET", "/conversations/"+mine.ID, "", bob...)).Conversation.Running)
	assert.True(t, decode[[]conversationBody](t, a.do("GET", "/conversations?clusterId="+gen, "", bob...))[1].Running)
	for _, h := range [][]string{admin, carol} {
		st, cd := a.errCode("GET", "/conversations/"+mine.ID, "", h)
		assert.Equal(t, []any{404, "NOT_FOUND"}, []any{st, cd}, "남의 private 대화는 없는 것과 같다")
	}
	assert.Equal(t, "존재하지 않는 대화입니다.", decode[map[string]string](t, a.do("GET", "/conversations/"+uuid.NewString(), "", bob...))["message"])

	// 4. 이름 바꾸기: private 은 만든 사람, shared 는 만든 사람이나 관리자. updatedAt 은 그대로
	rec = a.do("PATCH", "/conversations/"+mine.ID, `{"title":"  새 이름 "}`, bob...)
	require.Equal(t, 200, rec.Code, rec.Body.String())
	renamed := decode[conversationBody](t, rec)
	assert.Equal(t, "새 이름", renamed.Title)
	assert.Equal(t, 2, renamed.Version)
	assert.Equal(t, mine.UpdatedAt, renamed.UpdatedAt)
	assert.True(t, renamed.Running)
	for _, body := range []string{`{"title":"   "}`, `{}`, `{"title":"` + strings.Repeat("가", 201) + `"}`} {
		st, cd := a.errCode("PATCH", "/conversations/"+mine.ID, body, bob)
		assert.Equal(t, []any{400, "BAD_REQUEST"}, []any{st, cd}, body)
	}
	assert.Equal(t, 200, a.do("PATCH", "/conversations/"+shared.ID, `{"title":"관리자가"}`, admin...).Code)
	st, cd := a.errCode("PATCH", "/conversations/"+shared.ID, `{"title":"Bob 이"}`, bob)
	assert.Equal(t, []any{403, "NOT_TEAM_ADMIN"}, []any{st, cd}, "shared 는 만든 사람이나 관리자만")
	assert.Equal(t, "공유 대화는 만든 사람이나 팀 관리자만 이름을 바꿀 수 있습니다.",
		decode[map[string]string](t, a.do("PATCH", "/conversations/"+shared.ID, `{"title":"x"}`, bob...))["message"])

	// 5. 삭제: 끝나지 않은 요청이 있으면 409, shared 는 관리자만
	st, cd = a.errCode("DELETE", "/conversations/"+mine.ID, "", bob)
	assert.Equal(t, []any{409, "ACTIVE_RUN_EXISTS"}, []any{st, cd})
	_, err = a.pool.Exec(t.Context(), `update tbl_chat_run set status = 'completed' where id = $1`, running)
	require.NoError(t, err)
	assert.Equal(t, 204, a.do("DELETE", "/conversations/"+mine.ID, "", bob...).Code)
	st, _ = a.errCode("GET", "/conversations/"+mine.ID, "", bob)
	assert.Equal(t, 404, st)

	_, err = a.pool.Exec(t.Context(), `update tbl_chat_run set status = 'interrupted' where id = $1`, waiting)
	require.NoError(t, err)
	st, cd = a.errCode("DELETE", "/conversations/"+shared.ID, "", bob)
	assert.Equal(t, []any{403, "NOT_TEAM_ADMIN"}, []any{st, cd})
	assert.Equal(t, 204, a.do("DELETE", "/conversations/"+shared.ID, "", admin...).Code)
	var left int
	require.NoError(t, a.pool.QueryRow(t.Context(), `select (select count(*) from tbl_chat_run where session_id = $1)
		+ (select count(*) from tbl_action_plan where run_id = $2)`, shared.ID, waiting).Scan(&left))
	assert.Zero(t, left, "요청 기록·실행 계획도 함께 지운다")
}
