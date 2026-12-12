package app

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const agentToken = "agent-token-for-tests"

// plan 은 run 에 실행 계획 하나를 넣는다 (Action Plan API 전에는 DB 에 바로).
func (a testApp) plan(t *testing.T, runID, toolCallID, status, decision string) {
	t.Helper()
	var d any
	if decision != "" {
		d = decision
	}
	_, err := a.pool.Exec(t.Context(), `insert into tbl_action_plan
		(id, code, run_id, tool_call_id, tool_name, status, risk, payload, request_hash, decision, created_at, updated_at)
		values ($1, $2, $3, $4, 'kubectl', $5, 'caution', '{"args":{}}', 'h', $6::jsonb, now(), now())`,
		uuid.Must(uuid.NewV7()), "AP-"+toolCallID, runID, toolCallID, status, d)
	require.NoError(t, err)
}

// 6단계 에이전트 내부 API: 토큰 → 요청 시작(재시도·충돌) → 맥락 → 진행 기록·첫 메시지 제목 → 끝(계획 닫기) → 끊기 → 레포 연결 상태.
func TestAgentRunFlow(t *testing.T) {
	a := newTestApp(t, map[string]string{"KUKIE_INTERNAL_TOKEN": agentToken})
	adminID, admin := a.user(t, "관리자", "admin@example.com")
	_, bob := a.user(t, "Bob", "bob@example.com")
	teamID := uuid.MustParse(decode[teamBody](t, a.do("POST", "/teams", `{"name":"Kukie"}`, admin...)).ID)
	inv := decode[map[string]any](t, a.do("POST", "/teams/"+teamID.String()+"/invitations", `{"email":"bob@example.com"}`, admin...))
	require.Equal(t, 204, a.do("POST", "/teams/invitations/"+inv["id"].(string)+"/accept", "", bob...).Code)
	gen := a.cluster(t, teamID, adminID, "dev", "GENERIC", "default")
	conv := decode[detailBody](t, a.do("POST", "/conversations", `{"clusterId":"`+gen+`"}`, bob...)).Conversation
	shared := decode[detailBody](t, a.do("POST", "/conversations", `{"clusterId":"`+gen+`","shared":true,"title":"공유"}`, admin...)).Conversation

	agent := []string{"X-Kukie-Internal-Token", agentToken}
	bobAgent := append(append([]string{}, agent...), bob...)
	adminAgent := append(append([]string{}, agent...), admin...)
	runs := "/internal/conversations/" + conv.ID + "/runs"

	// 1. 토큰: 내부 토큰을 먼저 보고, 사용자 대신 부르는 경로는 Bearer 도 본다
	for _, h := range [][]string{bob, {"X-Kukie-Internal-Token", "wrong"}, nil} {
		st, cd := a.errCode("POST", runs, `{"requestId":"r1","kind":"chat","mode":"ask"}`, h)
		assert.Equal(t, []any{401, "INVALID_INTERNAL_TOKEN"}, []any{st, cd})
	}
	st, cd := a.errCode("POST", runs, `{"requestId":"r1","kind":"chat","mode":"ask"}`, agent)
	assert.Equal(t, []any{401, "UNAUTHORIZED"}, []any{st, cd})
	st, cd = a.errCode("POST", "/internal/runs/interrupt-orphaned", `{"message":"x"}`, bob)
	assert.Equal(t, []any{401, "INVALID_INTERNAL_TOKEN"}, []any{st, cd})

	// 2. 요청 시작 → 201. 같은 requestId 재시도 → 200 같은 run. 다른 내용 → 409. 끝나기 전 새 요청 → 409
	rec := a.do("POST", runs, `{"requestId":"r1","kind":"chat","mode":"ask","inputText":"  파드  상태\n알려줘 "}`, bobAgent...)
	require.Equal(t, 201, rec.Code, rec.Body.String())
	started := decode[map[string]any](t, rec)
	assert.Equal(t, true, started["created"])
	run := started["run"].(map[string]any)
	runID := run["id"].(string)
	assert.Equal(t, conv.ID, run["conversationId"])
	assert.Equal(t, float64(1), run["seq"])
	assert.Equal(t, "running", run["status"])
	assert.Nil(t, run["finishedAt"])
	assert.Len(t, run, 13, "Kotlin RunResponse 필드 13개")
	touched := decode[detailBody](t, a.do("GET", "/conversations/"+conv.ID, "", bob...)).Conversation
	assert.Equal(t, 2, touched.Version, "요청이 들어오면 대화가 갱신된다")
	assert.True(t, touched.Running)

	rec = a.do("POST", runs, `{"requestId":"r1","kind":"chat","mode":"ask","inputText":"  파드  상태\n알려줘 "}`, bobAgent...)
	require.Equal(t, 200, rec.Code, rec.Body.String())
	replay := decode[map[string]any](t, rec)
	assert.Equal(t, false, replay["created"])
	assert.Equal(t, runID, replay["run"].(map[string]any)["id"])
	st, cd = a.errCode("POST", runs, `{"requestId":"r1","kind":"chat","mode":"ask","inputText":"다른 말"}`, bobAgent)
	assert.Equal(t, []any{409, "REQUEST_MISMATCH"}, []any{st, cd})
	st, cd = a.errCode("POST", runs, `{"requestId":"r2","kind":"chat","mode":"ask"}`, bobAgent)
	assert.Equal(t, []any{409, "ACTIVE_RUN_EXISTS"}, []any{st, cd})
	for _, body := range []string{`{"requestId":"  ","kind":"chat","mode":"ask"}`, `{"requestId":"r","kind":"talk","mode":"ask"}`,
		`{"requestId":"r","kind":"chat"}`, `{"requestId":"` + strings.Repeat("r", 65) + `","kind":"chat","mode":"ask"}`} {
		st, cd = a.errCode("POST", runs, body, bobAgent)
		assert.Equal(t, []any{400, "BAD_REQUEST"}, []any{st, cd}, body)
	}
	st, cd = a.errCode("POST", runs, `{"requestId":"r9","kind":"chat","mode":"ask"}`, adminAgent)
	assert.Equal(t, []any{404, "NOT_FOUND"}, []any{st, cd}, "남의 private 대화는 없는 것과 같다")

	// 3. requestId 로 찾기
	assert.Equal(t, 200, a.do("GET", runs+"/by-request/r1", "", bobAgent...).Code)
	rec = a.do("GET", runs+"/by-request/nope", "", bobAgent...)
	assert.Equal(t, 404, rec.Code)
	assert.Equal(t, map[string]string{"code": "NOT_FOUND", "message": "존재하지 않는 요청 기록입니다."}, decode[map[string]string](t, rec))

	// 4. 맥락: 진행 중인 run 과 그 계획. 승인 목적이면 private 대화는 403
	a.plan(t, runID, "call-approved", "APPROVED", `{"approved":true}`)
	a.plan(t, runID, "call-waiting", "WAITING_APPROVAL", "")
	a.plan(t, runID, "call-rejected", "REJECTED", `{"approved":false}`)
	rec = a.do("GET", "/internal/conversations/"+conv.ID+"/context?purpose=chat", "", bobAgent...)
	require.Equal(t, 200, rec.Code, rec.Body.String())
	c := decode[map[string]any](t, rec)
	assert.Equal(t, runID, c["activeRun"].(map[string]any)["id"])
	assert.Len(t, c["activeRunPlans"], 3)
	assert.Equal(t, []any{}, c["history"])
	assert.Equal(t, "fp", c["conversation"].(map[string]any)["clusterFingerprint"])
	assert.Nil(t, c["conversation"].(map[string]any)["repoLinkState"])
	assert.Len(t, c["conversation"], 10, "Kotlin ChatContextResponse.Chat 필드 10개")
	assert.Len(t, c["activeRunPlans"].([]any)[0], 15, "Kotlin PlanResponse 필드 15개")
	st, cd = a.errCode("GET", "/internal/conversations/"+conv.ID+"/context?purpose=approve", "", bobAgent)
	assert.Equal(t, []any{403, "PRIVATE_SESSION"}, []any{st, cd})
	for _, q := range []string{"?purpose=delete", ""} {
		st, _ = a.errCode("GET", "/internal/conversations/"+conv.ID+"/context"+q, "", bobAgent)
		assert.Equal(t, 400, st, q)
	}
	st, cd = a.errCode("GET", "/internal/conversations/"+shared.ID+"/context?purpose=approve", "", bobAgent)
	assert.Equal(t, []any{403, "NOT_TEAM_ADMIN"}, []any{st, cd}, "shared 대화 승인은 관리자나 만든 사람만")
	assert.Equal(t, 200, a.do("GET", "/internal/conversations/"+shared.ID+"/context?purpose=approve", "", adminAgent...).Code)

	// 5. 진행 기록: 메시지 덧붙이기, NUL 바꾸기, 첫 메시지로 제목 짓기
	patch := "/internal/runs/" + runID
	rec = a.do("PATCH", patch, `{"appendAgentMessages":[{"role":"user"}],"titleFrom":"  파드  상태\n알려줘 "}`, agent...)
	require.Equal(t, 200, rec.Code, rec.Body.String())
	assert.Equal(t, []any{}, decode[map[string]any](t, rec)["closedPlans"])
	rec = a.do("PATCH", patch, `{"appendAgentMessages":[{"role":"model"}],"responsePayload":{"kind":"answer","text":"a\u0000b"},
		"usageSummary":{"tokens":12345678901234567}}`, agent...)
	require.Equal(t, 200, rec.Code, rec.Body.String())
	r := decode[map[string]any](t, rec)["run"].(map[string]any)
	assert.Equal(t, []any{map[string]any{"role": "user"}, map[string]any{"role": "model"}}, r["agentMessages"])
	assert.Equal(t, "a�b", r["responsePayload"].(map[string]any)["text"])
	assert.Contains(t, rec.Body.String(), "12345678901234567", "큰 숫자도 그대로")
	assert.Equal(t, "파드 상태 알려줘", decode[detailBody](t, a.do("GET", "/conversations/"+conv.ID, "", bob...)).Conversation.Title)
	for _, body := range []string{`{"responsePayload":[1]}`, `{"appendAgentMessages":{}}`, `{"status":"done"}`} {
		st, cd = a.errCode("PATCH", patch, body, agent)
		assert.Equal(t, []any{400, "BAD_REQUEST"}, []any{st, cd}, body)
	}
	st, cd = a.errCode("PATCH", "/internal/runs/"+uuid.NewString(), `{"status":"completed"}`, agent)
	assert.Equal(t, []any{404, "NOT_FOUND"}, []any{st, cd})

	// 6. 끝: finishedAt 이 생기고 열린 계획을 닫는다 (승인했는데 결과 없으면 UNKNOWN, 나머지 EXPIRED)
	rec = a.do("PATCH", patch, `{"status":"completed"}`, agent...)
	require.Equal(t, 200, rec.Code, rec.Body.String())
	done := decode[map[string]any](t, rec)
	assert.Equal(t, "completed", done["run"].(map[string]any)["status"])
	assert.NotNil(t, done["run"].(map[string]any)["finishedAt"])
	closed := map[string]string{}
	for _, p := range done["closedPlans"].([]any) {
		closed[p.(map[string]any)["toolCallId"].(string)] = p.(map[string]any)["status"].(string)
	}
	assert.Equal(t, map[string]string{"call-approved": "UNKNOWN", "call-waiting": "EXPIRED"}, closed)

	// 첫 제목은 한 번만: 다음 요청의 titleFrom 은 이미 이름이 있어 무시한다
	rec = a.do("POST", runs, `{"requestId":"r2","kind":"chat","mode":"ask","inputText":"두 번째"}`, bobAgent...)
	require.Equal(t, 201, rec.Code, rec.Body.String())
	second := decode[map[string]any](t, rec)["run"].(map[string]any)
	run2 := second["id"].(string)
	assert.Equal(t, float64(2), second["seq"])
	require.Equal(t, 200, a.do("PATCH", "/internal/runs/"+run2, `{"titleFrom":"두 번째"}`, agent...).Code)
	assert.Equal(t, "파드 상태 알려줘", decode[detailBody](t, a.do("GET", "/conversations/"+conv.ID, "", bob...)).Conversation.Title)

	// 끝난 run 을 다시 진행 상태로 돌리면 한 대화에 진행 중 run 이 둘이 되므로 409
	st, cd = a.errCode("PATCH", patch, `{"status":"running"}`, agent)
	assert.Equal(t, []any{409, "ACTIVE_RUN_EXISTS"}, []any{st, cd})

	// 맥락의 history 는 끝난 run 의 메시지
	c = decode[map[string]any](t, a.do("GET", "/internal/conversations/"+conv.ID+"/context?purpose=chat", "", bobAgent...))
	require.Len(t, c["history"], 1)
	assert.Equal(t, runID, c["history"].([]any)[0].(map[string]any)["runId"])
	assert.Equal(t, run2, c["activeRun"].(map[string]any)["id"])

	// 7. 끊기: 대화 하나, 그리고 에이전트 재시작 때 모든 running
	rec = a.do("POST", "/internal/conversations/"+conv.ID+"/interrupt", `{"message":"사용자가 멈췄습니다"}`, agent...)
	require.Equal(t, 200, rec.Code, rec.Body.String())
	ir := decode[map[string][]any](t, rec)
	require.Len(t, ir["runs"], 1)
	cut := ir["runs"][0].(map[string]any)
	assert.Equal(t, "interrupted", cut["status"])
	assert.Equal(t, map[string]any{"kind": "error", "code": "INTERRUPTED", "message": "사용자가 멈췄습니다", "http_status": float64(409)},
		cut["responsePayload"])
	st, cd = a.errCode("POST", "/internal/conversations/"+uuid.NewString()+"/interrupt", `{"message":"x"}`, agent)
	assert.Equal(t, []any{404, "NOT_FOUND"}, []any{st, cd})
	st, _ = a.errCode("POST", "/internal/conversations/"+conv.ID+"/interrupt", `{"message":"  "}`, agent)
	assert.Equal(t, 400, st)

	a.run(t, shared.ID, 1, "running", `{"kind":"error","code":"LLM_DOWN"}`)
	rec = a.do("POST", "/internal/runs/interrupt-orphaned", `{"message":"재시작"}`, agent...)
	require.Equal(t, 200, rec.Code, rec.Body.String())
	assert.Equal(t, map[string]any{"interrupted": float64(1)}, decode[map[string]any](t, rec))
	turns := decode[detailBody](t, a.do("GET", "/conversations/"+shared.ID, "", admin...)).Turns
	assert.Equal(t, map[string]any{"code": "LLM_DOWN"}, turns[0]["error"], "이미 오류가 있으면 그 오류를 남긴다")
	assert.Equal(t, "interrupted", turns[0]["status"])

	// 8. 레포 연결 상태
	repo := "/internal/conversations/" + conv.ID + "/repo-link-state"
	assert.Equal(t, `{"state":null}`, strings.TrimSpace(a.do("GET", repo, "", agent...).Body.String()))
	rec = a.do("PUT", repo, `{"state":{"repo":"kukie-manifest","linked":true}}`, agent...)
	require.Equal(t, 200, rec.Code, rec.Body.String())
	assert.Equal(t, map[string]any{"repo": "kukie-manifest", "linked": true}, decode[map[string]any](t, a.do("GET", repo, "", agent...))["state"])
	for _, body := range []string{`{}`, `{"state":null}`, `{"state":[1]}`} {
		st, _ = a.errCode("PUT", repo, body, agent)
		assert.Equal(t, 400, st, body)
	}
	st, cd = a.errCode("GET", "/internal/conversations/"+uuid.NewString()+"/repo-link-state", "", agent)
	assert.Equal(t, []any{404, "NOT_FOUND"}, []any{st, cd})
	_ = adminID
}

// 내부 토큰이 없으면 내부 API 는 모두 막힌다 (빈 헤더로도 못 들어온다).
func TestInternalTokenUnset(t *testing.T) {
	a := newTestApp(t, nil)
	st, cd := a.errCode("POST", "/internal/runs/interrupt-orphaned", `{"message":"x"}`, []string{"X-Kukie-Internal-Token", ""})
	assert.Equal(t, []any{401, "INVALID_INTERNAL_TOKEN"}, []any{st, cd})
}
