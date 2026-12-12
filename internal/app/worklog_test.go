package app

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// answerPayload 는 Kotlin ChatIntegrationTest.answerPayload 와 같은 에이전트 답이다.
func answerPayload(output string) string {
	return `{"kind":"answer","skill":"shared","response":{"narration":"메모리가 부족해요",
		"steps":[{"step_label":"로그 조회","access":"read-only","command":"kubectl logs deploy/api -n web","output":` + quote(output) + `,"explanations":[]}],
		"suggested_next_action":"한도를 올리세요",
		"finding":{"cause":"OOMKilled","evidence":"로그","recommendation":"한도 올리기"}}}`
}

func quote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(s) + `"`
}

// planPayload 는 Kotlin ActionPlanFixture.payload + 예행 결과 + 판단 가이드다.
const planPayload = `{"args":{"kind":"deployment","name":"web","replicas":3},"skill":"실습",
	"target":{"context":"prod","namespace":"web","resources":[{"kind":"deployment","name":"web"}]},
	"command":["kubectl","scale","deployment/web","--replicas=3","-n","web"],
	"intent":"web 디플로이먼트를 3개로 늘린다",
	"dry_run_result":{"status":"succeeded","stdout":"deployment.apps/web scaled (server dry run)","stderr":"","at":"2026-12-12T01:00:00Z"},
	"decision_guidance":"되돌리려면 replicas 를 1 로 줄이면 된다"}`

func (a testApp) decidedPlan(t *testing.T, runID uuid.UUID, toolCallID string, by uuid.UUID, approved bool) {
	t.Helper()
	status, result, appliedAt := "REJECTED", any(nil), any(nil)
	decision := `{"approved":false,"user_id":"` + by.String() + `","at":"2026-12-12T01:02:05Z"}`
	if approved {
		status, appliedAt = "APPLIED", "2026-12-12T01:02:10"
		decision = `{"approved":true,"user_id":"` + by.String() + `","at":"2026-12-12T01:02:05Z"}`
		result = `{"success":true,"stdout":"deployment.apps/web scaled","stderr":"","exit_code":0,"at":"2026-12-12T01:02:10Z"}`
	}
	_, err := a.pool.Exec(t.Context(), `insert into tbl_action_plan
		(id, code, run_id, tool_call_id, tool_name, status, risk, payload, request_hash, decision, execution_result,
		 applied_at, created_at, updated_at)
		values ($1, $2, $3, $4, 'scale_resource', $5, 'caution', $6::jsonb, 'h', $7::jsonb, $8::jsonb, $9::timestamp,
		        '2026-12-12T01:00:00'::timestamp + make_interval(secs => $10), now())`,
		uuid.Must(uuid.NewV7()), "ap-"+runID.String()[24:]+"-"+toolCallID, runID, toolCallID, status, planPayload, decision, result, appliedAt,
		map[bool]int{true: 0, false: 1}[approved])
	require.NoError(t, err)
}

func (a testApp) setRequester(t *testing.T, runID uuid.UUID, userID *uuid.UUID) {
	t.Helper()
	_, err := a.pool.Exec(t.Context(), `update tbl_chat_run set requested_by = $2, finished_at = started_at + interval '18 seconds'
		where id = $1`, runID, userID)
	require.NoError(t, err)
}

// Kotlin ChatIntegrationTest 의 작업내역 시험들을 옮겼다.
func TestWorklog(t *testing.T) {
	a := newTestApp(t, nil)
	meID, me := a.user(t, "Me", "me@example.com")
	bokID, bok := a.user(t, "Bok", "bok@example.com")
	teamID := uuid.MustParse(decode[teamBody](t, a.do("POST", "/teams", `{"name":"Kukie"}`, me...)).ID)
	inv := decode[map[string]any](t, a.do("POST", "/teams/"+teamID.String()+"/invitations", `{"email":"bok@example.com"}`, me...))
	require.Equal(t, 204, a.do("POST", "/teams/invitations/"+inv["id"].(string)+"/accept", "", bok...).Code)
	dev := a.cluster(t, teamID, meID, "dev", "GENERIC", "web")
	shared := decode[detailBody](t, a.do("POST", "/conversations", `{"clusterId":"`+dev+`","shared":true}`, me...)).Conversation

	// 1. JSON: 요청·명령·변경·답을 모은다
	asked := a.run(t, shared.ID, 1, "completed", answerPayload(strings.Repeat("x", 4001)))
	a.setRequester(t, asked, &bokID)
	failed := a.run(t, shared.ID, 2, "failed", `{"kind":"error","code":"RUN_FAILED","message":"실패","http_status":500}`)
	a.setRequester(t, failed, nil)
	a.decidedPlan(t, asked, "call-1", meID, true)
	a.decidedPlan(t, asked, "call-2", meID, false)

	rec := a.do("GET", "/conversations/"+shared.ID+"/worklog?tz=Asia/Seoul", "", me...)
	require.Equal(t, 200, rec.Code, rec.Body.String())
	w := decode[map[string]any](t, rec)
	assert.Equal(t, "kukie.worklog/v1", w["schema"])
	assert.True(t, strings.HasSuffix(w["exportedAt"].(string), "Z"))
	assert.NotContains(t, w["exportedAt"], ".", "내보낸 시각은 초까지")
	assert.Equal(t, "Asia/Seoul", w["timeZone"])
	assert.Equal(t, "+09:00", w["utcOffset"])
	conv := w["conversation"].(map[string]any)
	assert.True(t, strings.HasSuffix(conv["createdAt"].(string), "Z"))
	assert.Equal(t, true, conv["shared"])
	assert.Equal(t, meID.String(), conv["ownerId"])
	assert.Equal(t, map[string]any{"clusterId": dev, "clusterName": "dev", "context": "ctx", "namespace": "web", "fingerprint": "fp"}, w["environment"])
	assert.Equal(t, []any{map[string]any{"id": bokID.String(), "name": "Bok"}, map[string]any{"id": meID.String(), "name": "Me"}}, w["people"], "이름 순")

	turns := w["turns"].([]any)
	require.Len(t, turns, 2)
	t0, t1 := turns[0].(map[string]any), turns[1].(map[string]any)
	assert.Equal(t, float64(1), t0["seq"])
	assert.Equal(t, bokID.String(), t0["requestedBy"])
	assert.Equal(t, "hi", t0["request"])
	assert.True(t, strings.HasSuffix(t0["startedAt"].(string), "Z"))
	step := t0["steps"].([]any)[0].(map[string]any)
	assert.Equal(t, "로그 조회", step["label"])
	assert.Equal(t, "read-only", step["access"])
	assert.Equal(t, "kubectl logs deploy/api -n web", step["command"])
	assert.Equal(t, strings.Repeat("x", 4000)+"\n…(1자 생략)", step["output"])
	answer := t0["answer"].(map[string]any)
	assert.Equal(t, "메모리가 부족해요", answer["narration"])
	assert.Equal(t, "OOMKilled", answer["finding"].(map[string]any)["cause"])
	assert.Equal(t, "한도를 올리세요", answer["suggestedNextAction"])
	assert.Nil(t, t0["error"])

	changes := t0["changes"].([]any)
	require.Len(t, changes, 2)
	c0, c1 := changes[0].(map[string]any), changes[1].(map[string]any)
	assert.Equal(t, "APPLIED", c0["status"])
	assert.Equal(t, "REJECTED", c1["status"])
	assert.Equal(t, "scale_resource", c0["tool"])
	assert.Equal(t, "web 디플로이먼트를 3개로 늘린다", c0["intent"])
	assert.Equal(t, "scale", c0["command"].([]any)[1])
	assert.Equal(t, float64(3), c0["args"].(map[string]any)["replicas"])
	assert.Equal(t, "caution", c0["risk"])
	assert.Equal(t, "succeeded", c0["dryRun"].(map[string]any)["status"])
	assert.Equal(t, map[string]any{"approved": true, "by": meID.String(), "at": "2026-12-12T01:02:05Z"}, c0["decision"])
	assert.Equal(t, float64(0), c0["result"].(map[string]any)["exit_code"])
	assert.Equal(t, "2026-12-12T01:02:10Z", c0["appliedAt"])
	assert.NotContains(t, c0, "proposedAt", "제안 시각은 Markdown 에만")
	assert.Len(t, c0, 14)
	assert.Equal(t, false, c1["decision"].(map[string]any)["approved"])
	assert.Nil(t, t1["requestedBy"])
	assert.Nil(t, t1["answer"])
	assert.Equal(t, map[string]any{"code": "RUN_FAILED", "message": "실패"}, t1["error"])

	// 2. Markdown 내려받기
	mine := decode[detailBody](t, a.do("POST", "/conversations", `{"clusterId":"`+dev+`"}`, me...)).Conversation
	run := a.run(t, mine.ID, 1, "completed", answerPayload("```\nOOMKilled"))
	a.setRequester(t, run, &meID)
	_, err := a.pool.Exec(t.Context(), `update tbl_chat_run set input_text = 'api 가 왜 죽어?' where id = $1`, run)
	require.NoError(t, err)
	a.decidedPlan(t, run, "call-1", meID, false)
	_, err = a.pool.Exec(t.Context(), `insert into tbl_chat_run
		(id, session_id, request_id, turn_no, kind, mode, status, started_at, created_at, updated_at)
		values ($1, $2, 'mode', 2, 'mode_change', '학습', 'completed', now(), now(), now())`, uuid.Must(uuid.NewV7()), mine.ID)
	require.NoError(t, err)

	rec = a.do("GET", "/conversations/"+mine.ID+"/worklog/markdown?tz=Asia/Seoul", "", me...)
	require.Equal(t, 200, rec.Code, rec.Body.String())
	assert.Equal(t, "text/markdown;charset=UTF-8", rec.Header().Get("Content-Type"))
	file := "worklog-" + mine.ID + ".md"
	assert.Equal(t, `attachment; filename="`+file+`"; filename*=UTF-8''`+file, rec.Header().Get("Content-Disposition"))
	md := rec.Body.String()
	assert.True(t, strings.HasPrefix(md, "# 작업내역 · 새 대화\n"))
	for _, want := range []string{
		"- 대화: 개인(Private) · 만든 사람 Me",
		"- 클러스터: dev · context `ctx` · namespace `web`",
		"- 턴 2개 · 변경 1개",
		"## 1. api 가 왜 죽어?",
		"요청: Me · 상태 `completed`",
		"- 시작: ", " (Asia/Seoul, UTC+09:00)", "- 소요: 18초",
		"> 시각은 내려받은 브라우저의 시간대(Asia/Seoul, UTC+09:00) 기준입니다.",
		"> api 가 왜 죽어?",
		"**로그 조회** · 읽기 전용\n\n````\n$ kubectl logs deploy/api -n web\n```\nOOMKilled\n````",
		"#### web 디플로이먼트를 3개로 늘린다",
		"- 도구 `scale_resource` · 위험도 `caution` · 상태 `REJECTED`",
		"- 명령: `kubectl scale deployment/web --replicas=3 -n web`",
		"- 예행(dry-run): succeeded",
		"- 결정: 거절 · Me · 2026-12-12 10:02:05 (Asia/Seoul, UTC+09:00) · 제안 후 2분 4초 만에 결정", // 거절한 계획은 1초 늦게 만들었다
		"- 원인: OOMKilled", "- 근거: 로그", "- 권장 조치: 한도 올리기",
		"다음에 할 일: 한도를 올리세요",
		"## 2. 모드 변경 → 학습",
	} {
		assert.Contains(t, md, want)
	}

	// 3. 기록이 없는 대화도 빈 작업내역. 시간대가 없으면 UTC
	empty := decode[detailBody](t, a.do("POST", "/conversations", `{"clusterId":"`+dev+`"}`, bok...)).Conversation
	w = decode[map[string]any](t, a.do("GET", "/conversations/"+empty.ID+"/worklog", "", bok...))
	assert.Equal(t, []any{}, w["turns"])
	assert.Equal(t, "UTC", w["timeZone"])
	assert.Equal(t, "+00:00", w["utcOffset"])
	assert.Equal(t, []any{map[string]any{"id": bokID.String(), "name": "Bok"}}, w["people"])

	md = a.do("GET", "/conversations/"+empty.ID+"/worklog/markdown?tz=Mars/Olympus", "", bok...).Body.String()
	assert.Contains(t, md, " (UTC, UTC+00:00)")
	assert.Contains(t, md, "> 브라우저 시간대를 받지 못해 UTC 기준으로 표시합니다.")

	// 4. 남의 private 대화의 작업내역은 받을 수 없다 (같은 팀 관리자도)
	st, cd := a.errCode("GET", "/conversations/"+empty.ID+"/worklog/markdown", "", me)
	assert.Equal(t, []any{404, "NOT_FOUND"}, []any{st, cd})
}
