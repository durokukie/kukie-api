package app

import (
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Kotlin ActionPlanFixture
const (
	fixtureTool    = "scale_resource"
	fixtureArgs    = `{"kind":"deployment","name":"web","replicas":3}`
	fixtureCommand = `["kubectl","scale","deployment/web","--replicas=3","-n","web"]`
	fixtureTarget  = `{"context":"prod","namespace":"web","resources":[{"kind":"deployment","name":"web"}]}`
	decider        = "01900000-0000-7000-8000-0000000000aa"
	gitopsTool     = "propose_git_change"
)

var wireAt = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z$`)

func fixturePayload() string {
	return `{"created_at":"2026-10-14T09:00:00.123456+00:00","args":` + fixtureArgs + `,"skill":"실습","target":` + fixtureTarget +
		`,"command":` + fixtureCommand + `,"intent":"web 디플로이먼트를 3개로 늘린다","expected_effects":["파드가 3개가 된다"],"side_effects":["잠깐 부하가 늘 수 있다"]}`
}

func callBody(tool string) string {
	return `{"tool":"` + tool + `","args":` + fixtureArgs + `,"command":` + fixtureCommand + `,"risk":"caution","target":` + fixtureTarget + `}`
}

// planEnv 는 계획을 붙일 run 을 만드는 도구다.
type planEnv struct {
	testApp
	t       *testing.T
	agent   []string
	owner   []string
	cluster string
}

func newPlanEnv(t *testing.T) *planEnv {
	a := newTestApp(t, map[string]string{"KUKIE_INTERNAL_TOKEN": agentToken})
	ownerID, owner := a.user(t, "Owner", "owner@example.com")
	teamID := uuid.MustParse(decode[teamBody](t, a.do("POST", "/teams", `{"name":"Kukie"}`, owner...)).ID)
	cl := a.cluster(t, teamID, ownerID, "dev", "GENERIC", "web")
	return &planEnv{testApp: a, t: t, agent: []string{"X-Kukie-Internal-Token", agentToken}, owner: owner, cluster: cl}
}

// newRun 은 새 대화에 running run 을 하나 넣는다 (대화 하나에 진행 중 run 은 하나뿐이라 대화마다 하나).
func (e *planEnv) newRun() uuid.UUID {
	conv := decode[detailBody](e.t, e.do("POST", "/conversations", `{"clusterId":"`+e.cluster+`"}`, e.owner...)).Conversation
	return e.run(e.t, conv.ID, 1, "running", "")
}

func (e *planEnv) post(path, body string) *httptest.ResponseRecorder {
	return e.do("POST", path, body, e.agent...)
}

func (e *planEnv) create(runID uuid.UUID, toolCallID, tool string) *httptest.ResponseRecorder {
	return e.post("/internal/runs/"+runID.String()+"/plans", `{"toolCallId":"`+toolCallID+`","toolName":"`+tool+
		`","risk":"caution","requestHash":"`+strings.Repeat("h", 64)+`","payload":`+fixturePayload()+`}`)
}

// plan 은 새 run 에 계획을 만들고 steps 를 차례로 거친다: dry, offer, approve, start
func (e *planEnv) plan(tool string, steps ...string) string {
	rec := e.create(e.newRun(), "call-1", tool)
	require.Equal(e.t, 201, rec.Code, rec.Body.String())
	id := decode[map[string]any](e.t, rec)["id"].(string)
	for _, s := range steps {
		var rec *httptest.ResponseRecorder
		switch s {
		case "dry":
			rec = e.action(id, "dry-run", `{"status":"succeeded","stdout":"deployment.apps/web scaled (server dry run)","stderr":""}`)
		case "offer":
			rec = e.action(id, "offer", `{"decisionGuidance":"되돌리려면 replicas 를 1 로 줄이면 된다"}`)
		case "approve":
			rec = e.action(id, "decision", `{"approved":true,"userId":"`+decider+`","call":`+callBody(tool)+`}`)
		case "start":
			rec = e.action(id, "start", "")
		}
		require.Equal(e.t, 200, rec.Code, s+": "+rec.Body.String())
	}
	return id
}

func (e *planEnv) action(id, name, body string) *httptest.ResponseRecorder {
	return e.post("/internal/plans/"+id+"/"+name, body)
}

func (e *planEnv) ok(rec *httptest.ResponseRecorder) map[string]any {
	e.t.Helper()
	require.Equal(e.t, 200, rec.Code, rec.Body.String())
	return decode[map[string]any](e.t, rec)
}

func (e *planEnv) conflict(rec *httptest.ResponseRecorder, code string) {
	e.t.Helper()
	require.Equal(e.t, 409, rec.Code, rec.Body.String())
	assert.Equal(e.t, code, decode[map[string]string](e.t, rec)["code"])
}

func merged(sync string) string {
	return `{"success":true,"stdout":"merged","stderr":"","exitCode":0,"mergeCommit":"abc123","syncResult":{"status":"` + sync + `"}}`
}

// Kotlin InternalActionPlanIntegrationTest 를 옮겼다.
func TestAgentPlans(t *testing.T) {
	e := newPlanEnv(t)

	t.Run("계획을 만들면 초안 상태로 표시용 코드를 붙인다", func(t *testing.T) {
		runID := e.newRun()
		rec := e.create(runID, "call-1", fixtureTool)
		require.Equal(t, 201, rec.Code, rec.Body.String())
		p := decode[map[string]any](t, rec)
		assert.Regexp(t, `^ap-\d{6}-\d{4}-scale_resource$`, p["code"])
		assert.Equal(t, runID.String(), p["runId"])
		assert.Equal(t, "call-1", p["toolCallId"])
		assert.Equal(t, "DRAFT", p["status"])
		assert.Equal(t, "caution", p["risk"])
		assert.Equal(t, strings.Repeat("h", 64), p["requestHash"])
		for _, k := range []string{"decision", "executionResult", "failureReason", "appliedAt"} {
			assert.Nil(t, p[k], k)
		}
		payload := p["payload"].(map[string]any)
		assert.Equal(t, "2026-10-14T09:00:00.123456+00:00", payload["created_at"])
		assert.Equal(t, float64(3), payload["args"].(map[string]any)["replicas"])
		assert.Equal(t, "파드가 3개가 된다", payload["expected_effects"].([]any)[0])
		assert.Contains(t, payload, "dry_run_result")
		assert.Nil(t, payload["dry_run_result"])
		assert.Contains(t, payload, "decision_guidance")
		assert.Len(t, payload, 10, "받은 8칸 + 비운 두 칸")

		// 같은 분에 같은 도구면 -2 가 붙는다
		second := decode[map[string]any](t, e.create(runID, "call-2", fixtureTool))
		assert.Equal(t, p["code"].(string)+"-2", second["code"])
	})

	t.Run("같은 도구 호출로 다시 만들면 기존 계획을 돌려준다", func(t *testing.T) {
		runID := e.newRun()
		first := decode[map[string]any](t, e.create(runID, "call-1", fixtureTool))["id"]
		rec := e.create(runID, "call-1", fixtureTool)
		require.Equal(t, 200, rec.Code)
		assert.Equal(t, first, decode[map[string]any](t, rec)["id"])
		list := decode[[]map[string]any](t, e.do("GET", "/internal/runs/"+runID.String()+"/plans", "", e.agent...))
		assert.Len(t, list, 1)
		assert.Len(t, decode[[]any](t, e.do("GET", "/internal/runs/"+runID.String()+"/plans?toolCallId=nope", "", e.agent...)), 0)
		st, cd := e.errCode("GET", "/internal/runs/"+uuid.NewString()+"/plans", "", e.agent)
		assert.Equal(t, []any{404, "NOT_FOUND"}, []any{st, cd})
		st, cd = e.errCode("POST", "/internal/runs/"+uuid.NewString()+"/plans", `{"toolCallId":"c","toolName":"t","risk":"caution","requestHash":"h","payload":{}}`, e.agent)
		assert.Equal(t, []any{404, "NOT_FOUND"}, []any{st, cd})
		for _, body := range []string{
			`{"toolCallId":" ","toolName":"t","risk":"caution","requestHash":"h","payload":{}}`,
			`{"toolCallId":"c","toolName":"t","risk":"low","requestHash":"h","payload":{}}`,
			`{"toolCallId":"c","toolName":"t","risk":"caution","requestHash":"h","payload":[]}`,
			`{"toolCallId":"c","toolName":"t","risk":"caution","requestHash":"h"}`,
		} {
			st, cd = e.errCode("POST", "/internal/runs/"+runID.String()+"/plans", body, e.agent)
			assert.Equal(t, []any{400, "BAD_REQUEST"}, []any{st, cd}, body)
		}
	})

	t.Run("예행에 실패하면 계획을 실패로 닫는다", func(t *testing.T) {
		p := e.ok(e.action(e.plan(fixtureTool), "dry-run", `{"status":"failed","stdout":"","stderr":"forbidden"}`))
		assert.Equal(t, "FAILED", p["status"])
		assert.Equal(t, "DRY_RUN_FAILED", p["failureReason"])
		dry := p["payload"].(map[string]any)["dry_run_result"].(map[string]any)
		assert.Equal(t, "failed", dry["status"])
		assert.Regexp(t, wireAt, dry["at"])
	})

	t.Run("예행을 통과한 계획을 승인 카드로 내놓는다", func(t *testing.T) {
		id := e.plan(fixtureTool)
		e.ok(e.action(id, "dry-run", `{"status":"unsupported","stdout":"","stderr":""}`))
		p := e.ok(e.action(id, "offer", `{"decisionGuidance":"  되돌리려면 replicas 를 1 로  "}`))
		assert.Equal(t, "WAITING_APPROVAL", p["status"])
		assert.Equal(t, "되돌리려면 replicas 를 1 로", p["payload"].(map[string]any)["decision_guidance"])
	})

	t.Run("승인 전에 연 PR 을 승인 카드와 함께 남긴다", func(t *testing.T) {
		id := e.plan(fixtureTool, "dry")
		p := e.ok(e.action(id, "offer", `{"decisionGuidance":"PR 을 닫으면 되돌린다","pullRequest":{"number":12,"url":"https://github.com/acme/manifests/pull/12"}}`))
		assert.Equal(t, "WAITING_APPROVAL", p["status"])
		assert.Equal(t, map[string]any{"number": float64(12), "url": "https://github.com/acme/manifests/pull/12"}, p["payload"].(map[string]any)["pull_request"])
	})

	t.Run("승인하면 결정한 사람과 시각을 남긴다", func(t *testing.T) {
		id := e.plan(fixtureTool, "dry", "offer")
		p := e.ok(e.action(id, "decision", `{"approved":true,"userId":"`+decider+`","call":`+callBody(fixtureTool)+`}`))
		assert.Equal(t, "APPROVED", p["status"])
		d := p["decision"].(map[string]any)
		assert.Equal(t, true, d["approved"])
		assert.Equal(t, decider, d["user_id"])
		assert.Regexp(t, wireAt, d["at"])
	})

	t.Run("표기만 다른 같은 호출이면 승인한다", func(t *testing.T) {
		id := e.plan(fixtureTool, "dry", "offer")
		call := `{"tool":"` + fixtureTool + `","args":{"replicas":3.0,"name":"web","kind":"deployment"},"command":` + fixtureCommand +
			`,"risk":"caution","target":{"resources":[{"name":"web","kind":"deployment"}],"namespace":"web","context":"prod"}}`
		assert.Equal(t, "APPROVED", e.ok(e.action(id, "decision", `{"approved":true,"userId":"`+decider+`","call":`+call+`}`))["status"])
	})

	t.Run("거절한 계획은 다시 거절해도 그대로다", func(t *testing.T) {
		id := e.plan(fixtureTool, "dry", "offer")
		body := `{"approved":false,"userId":"` + decider + `"}`
		first := e.ok(e.action(id, "decision", body))
		assert.Equal(t, "REJECTED", first["status"])
		assert.Equal(t, false, first["decision"].(map[string]any)["approved"])
		again := e.ok(e.action(id, "decision", body))
		assert.Equal(t, "REJECTED", again["status"])
		assert.Equal(t, first["decision"], again["decision"])
		assert.Equal(t, first["updatedAt"], again["updatedAt"], "바뀐 게 없으면 쓰지 않는다")
	})

	t.Run("계획과 다른 호출은 승인할 수 없다", func(t *testing.T) {
		id := e.plan(fixtureTool, "dry", "offer")
		call := `{"tool":"` + fixtureTool + `","args":{"kind":"deployment","name":"web","replicas":30},"command":["web","-n","--replicas=3","deployment/web","scale","kubectl"],"risk":"caution","target":` + fixtureTarget + `}`
		rec := e.action(id, "decision", `{"approved":true,"userId":"`+decider+`","call":`+call+`}`)
		e.conflict(rec, "PLAN_CALL_MISMATCH")
		assert.Equal(t, "승인하려는 호출이 계획과 다릅니다: args, command", decode[map[string]string](t, rec)["message"])
		assert.Equal(t, "WAITING_APPROVAL", e.ok(e.do("GET", "/internal/plans/"+id, "", e.agent...))["status"])
		st, _ := e.errCode("POST", "/internal/plans/"+id+"/decision", `{"approved":true,"userId":"`+decider+`"}`, e.agent)
		assert.Equal(t, 400, st, "승인에는 호출이 있어야 한다")
	})

	t.Run("실행에 성공하면 적용 시각을 남긴다", func(t *testing.T) {
		p := e.ok(e.action(e.plan(fixtureTool, "dry", "offer", "approve", "start"), "result", `{"success":true,"stdout":"scaled","stderr":"","exitCode":0}`))
		assert.Equal(t, "APPLIED", p["status"])
		assert.Nil(t, p["failureReason"])
		assert.NotNil(t, p["appliedAt"])
		r := p["executionResult"].(map[string]any)
		assert.Equal(t, true, r["success"])
		assert.Equal(t, "scaled", r["stdout"])
		assert.Equal(t, float64(0), r["exit_code"])
		assert.Regexp(t, wireAt, r["at"])
	})

	t.Run("PR 을 머지했으면 머지 커밋과 sync 결과를 실행 결과에 남긴다", func(t *testing.T) {
		p := e.ok(e.action(e.plan(fixtureTool, "dry", "offer", "approve", "start"), "result",
			`{"success":true,"stdout":"merged","stderr":"","exitCode":0,"mergeCommit":" abc123 ","syncResult":{"status":"Synced","health":"Healthy"}}`))
		assert.Equal(t, "APPLIED", p["status"])
		r := p["executionResult"].(map[string]any)
		assert.Equal(t, "abc123", r["merge_commit"])
		assert.Equal(t, "Synced", r["sync_result"].(map[string]any)["status"])
	})

	t.Run("머지를 먼저 기록한 계획에 지켜본 sync 결과를 나중에 얹는다", func(t *testing.T) {
		id := e.plan(gitopsTool, "dry", "offer", "approve", "start")
		e.ok(e.action(id, "result", merged("syncing")))
		healthy := `{"syncResult":{"status":"healthy","message":"정상"}}`
		p := e.ok(e.action(id, "sync-result", healthy))
		r := p["executionResult"].(map[string]any)
		assert.Equal(t, "APPLIED", p["status"])
		assert.Equal(t, "abc123", r["merge_commit"])
		assert.Equal(t, "merged", r["stdout"])
		assert.Equal(t, "healthy", r["sync_result"].(map[string]any)["status"])
		// 응답을 잃어 같은 값을 다시 보내도 성공한다
		assert.Equal(t, "healthy", e.ok(e.action(id, "sync-result", healthy))["executionResult"].(map[string]any)["sync_result"].(map[string]any)["status"])
		// 끝난 결과는 다른 값으로 덮지 않는다
		e.conflict(e.action(id, "sync-result", `{"syncResult":{"status":"interrupted"}}`), "PLAN_STATE_CONFLICT")
	})

	t.Run("머지가 기록되지 않았거나 지켜보는 중이 아니면 sync 결과를 받지 않는다", func(t *testing.T) {
		executing := e.plan(fixtureTool, "dry", "offer", "approve", "start")
		noMerge := e.plan(fixtureTool, "dry", "offer", "approve", "start")
		e.ok(e.action(noMerge, "result", `{"success":true,"stdout":"","stderr":"","exitCode":0}`))
		settled := e.plan(gitopsTool, "dry", "offer", "approve", "start")
		e.ok(e.action(settled, "result", merged("healthy")))
		for _, id := range []string{executing, noMerge, settled} {
			e.conflict(e.action(id, "sync-result", `{"syncResult":{"status":"degraded"}}`), "PLAN_STATE_CONFLICT")
		}
	})

	t.Run("실행에 실패하면 계획을 실패로 닫는다", func(t *testing.T) {
		p := e.ok(e.action(e.plan(fixtureTool, "dry", "offer", "approve", "start"), "result", `{"success":false,"stdout":"","stderr":"forbidden","exitCode":1}`))
		assert.Equal(t, "FAILED", p["status"])
		assert.Equal(t, "EXECUTION_FAILED", p["failureReason"])
		assert.Nil(t, p["appliedAt"])
		p = e.ok(e.action(e.plan(fixtureTool, "dry", "offer", "approve"), "result", `{"success":true,"stdout":"","stderr":"","exitCode":null}`))
		assert.Equal(t, "FAILED", p["status"])
		assert.Contains(t, p["executionResult"], "exit_code")
		assert.Nil(t, p["executionResult"].(map[string]any)["exit_code"])
	})

	t.Run("결과를 모르는 채 끝난 실행은 알 수 없음으로 닫는다", func(t *testing.T) {
		assert.Equal(t, "UNKNOWN", e.ok(e.action(e.plan(fixtureTool, "dry", "offer", "approve", "start"), "unknown", ""))["status"])
	})

	t.Run("승인 순간 전제가 깨진 결정 전 계획은 STALE 로 닫고 다시 불러도 그대로다", func(t *testing.T) {
		id := e.plan(fixtureTool, "dry", "offer")
		for range 2 {
			p := e.ok(e.action(id, "stale", ""))
			assert.Equal(t, "STALE", p["status"])
			assert.Nil(t, p["decision"])
		}
	})

	t.Run("이미 결정한 계획은 STALE 로 닫지 않는다", func(t *testing.T) {
		e.conflict(e.action(e.plan(fixtureTool, "dry", "offer", "approve"), "stale", ""), "PLAN_STATE_CONFLICT")
	})

	t.Run("지금 상태에서 할 수 없는 동작은 거부한다", func(t *testing.T) {
		rec := e.action(e.plan(fixtureTool), "start", "")
		e.conflict(rec, "PLAN_STATE_CONFLICT")
		assert.Equal(t, "지금 상태(DRAFT)에서는 할 수 없는 동작입니다.", decode[map[string]string](t, rec)["message"])
		p := e.ok(e.action(e.plan(fixtureTool), "fail", `{"reason":"PERMISSION_DENIED"}`))
		assert.Equal(t, []any{"FAILED", "PERMISSION_DENIED"}, []any{p["status"], p["failureReason"]})
		st, cd := e.errCode("POST", "/internal/plans/"+uuid.NewString()+"/start", "", e.agent)
		assert.Equal(t, []any{404, "NOT_FOUND"}, []any{st, cd})
		assert.Equal(t, "존재하지 않는 Action Plan 입니다.", decode[map[string]string](t, e.action(uuid.NewString(), "start", ""))["message"])
	})

	t.Run("run 이 끝나면 열린 계획을 닫는다 (내부 run API 와 함께)", func(t *testing.T) {
		id := e.plan(fixtureTool, "dry", "offer", "approve")
		runID := e.ok(e.do("GET", "/internal/plans/"+id, "", e.agent...))["runId"].(string)
		done := e.ok(e.do("PATCH", "/internal/runs/"+runID, `{"status":"completed"}`, e.agent...))
		assert.Equal(t, "UNKNOWN", done["closedPlans"].([]any)[0].(map[string]any)["status"])
	})
}

// Kotlin 「끝나지 않은 PR 길 계획과 그 클러스터를 돌려준다」. 다른 시험의 계획이 섞이지 않게 따로 띄운다.
func TestUnsettledPlans(t *testing.T) {
	e := newPlanEnv(t)
	watching := e.plan(gitopsTool, "dry", "offer", "approve", "start")
	e.ok(e.action(watching, "result", merged("syncing")))
	executing := e.plan(gitopsTool, "dry", "offer", "approve", "start")
	approved := e.plan(gitopsTool, "dry", "offer", "approve")
	healthy := e.plan(gitopsTool, "dry", "offer", "approve", "start")
	e.ok(e.action(healthy, "result", merged("healthy")))
	e.plan(gitopsTool, "dry", "offer")
	e.plan(fixtureTool, "dry", "offer", "approve", "start") // 다른 도구
	closed := e.plan(gitopsTool, "dry", "offer", "approve", "start")
	e.ok(e.action(closed, "result", merged("syncing")))
	closedRun := e.ok(e.do("GET", "/internal/plans/"+closed, "", e.agent...))["runId"].(string)
	_, err := e.pool.Exec(t.Context(), `update tbl_chat_run set status = 'completed' where id = $1`, closedRun)
	require.NoError(t, err)

	rec := e.do("GET", "/internal/plans/unsettled?toolName="+gitopsTool, "", e.agent...)
	require.Equal(t, 200, rec.Code, rec.Body.String())
	list := decode[[]map[string]any](t, rec)
	require.Len(t, list, 4)
	ids := func(i int) any { return list[i]["plan"].(map[string]any)["id"] }
	assert.Equal(t, []any{watching, executing, approved, closed}, []any{ids(0), ids(1), ids(2), ids(3)})
	assert.Equal(t, "syncing", list[0]["plan"].(map[string]any)["executionResult"].(map[string]any)["sync_result"].(map[string]any)["status"])
	assert.Equal(t, e.cluster, list[0]["clusterId"])
	assert.Equal(t, true, list[0]["runActive"])
	assert.Equal(t, "EXECUTING", list[1]["plan"].(map[string]any)["status"])
	assert.Equal(t, false, list[3]["runActive"])
	st, _ := e.errCode("GET", "/internal/plans/unsettled", "", e.agent)
	assert.Equal(t, 400, st, "toolName 은 꼭 있어야 한다")
}
