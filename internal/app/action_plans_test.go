package app

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// conversationRun 은 그 클러스터에 대화와 run 을 하나 만든다 (shared 면 팀 공유).
func (a testApp) conversationRun(t *testing.T, cluster string, h []string, shared bool) uuid.UUID {
	t.Helper()
	body := `{"clusterId":"` + cluster + `"}`
	if shared {
		body = `{"clusterId":"` + cluster + `","shared":true}`
	}
	rec := a.do("POST", "/conversations", body, h...)
	require.Equal(t, 201, rec.Code, rec.Body.String())
	return a.run(t, decode[detailBody](t, rec).Conversation.ID, 1, "completed", "")
}

// draftPlan 은 run 에 DRAFT 계획을 바로 넣는다 (payload 는 Kotlin ActionPlanFixture + extra).
func (a testApp) draftPlan(t *testing.T, runID uuid.UUID, toolCallID, extra string) string {
	t.Helper()
	payload := strings.TrimSuffix(fixturePayload(), "}") + `,"dry_run_result":null,"decision_guidance":null` + extra + `}`
	id := uuid.Must(uuid.NewV7())
	_, err := a.pool.Exec(t.Context(), `insert into tbl_action_plan
		(id, code, run_id, tool_call_id, tool_name, status, risk, payload, request_hash, created_at, updated_at)
		values ($1, $2, $3, $4, 'scale_resource', 'DRAFT', 'caution', $5::jsonb, 'h', now(), clock_timestamp())`,
		id, "ap-"+id.String(), runID, toolCallID, payload)
	require.NoError(t, err)
	return id.String()
}

// Kotlin ActionPlanIntegrationTest 를 옮겼다.
func TestActionPlans(t *testing.T) {
	a := newTestApp(t, map[string]string{"KUKIE_INTERNAL_TOKEN": agentToken})
	agent := []string{"X-Kukie-Internal-Token", agentToken}
	meID, me := a.user(t, "Me", "me@example.com")
	otherID, other := a.user(t, "배재현", "other@example.com")
	myTeam := uuid.MustParse(decode[teamBody](t, a.do("POST", "/teams", `{"name":"Mine"}`, me...)).ID)
	team := uuid.MustParse(decode[teamBody](t, a.do("POST", "/teams", `{"name":"Team"}`, other...)).ID)
	left := uuid.MustParse(decode[teamBody](t, a.do("POST", "/teams", `{"name":"Left"}`, other...)).ID)
	inv := decode[map[string]any](t, a.do("POST", "/teams/"+team.String()+"/invitations", `{"email":"me@example.com"}`, other...))
	require.Equal(t, 204, a.do("POST", "/teams/invitations/"+inv["id"].(string)+"/accept", "", me...).Code)
	myCluster := a.cluster(t, myTeam, meID, "내 것", "GENERIC", "web")
	teamCluster := a.cluster(t, team, otherID, "팀", "GENERIC", "web")
	leftCluster := a.cluster(t, left, otherID, "나간 팀", "GENERIC", "web")

	t.Run("볼 수 있는 대화의 계획만 최근에 바뀐 순으로 조회한다", func(t *testing.T) {
		mine := a.draftPlan(t, a.conversationRun(t, myCluster, me, false), "call-1", "")
		sharedRun := a.conversationRun(t, teamCluster, other, true)
		teamShared := a.draftPlan(t, sharedRun, "call-2", "")
		a.draftPlan(t, a.conversationRun(t, teamCluster, other, false), "call-3", "")
		// 팀에서 나간 사람의 shared 대화: 대화는 만들 수 없으니 DB 에 바로 (Kotlin 도 저장소로 넣는다)
		_, err := a.pool.Exec(t.Context(), `insert into tbl_team_membership (id, team_id, user_id, role, created_at, updated_at)
			values ($1, $2, $3, 'MEMBER', now(), now())`, uuid.Must(uuid.NewV7()), left, meID)
		require.NoError(t, err)
		leftRun := a.conversationRun(t, leftCluster, me, true)
		_, err = a.pool.Exec(t.Context(), `delete from tbl_team_membership where team_id = $1 and user_id = $2`, left, meID)
		require.NoError(t, err)
		a.draftPlan(t, leftRun, "call-4", "")

		rec := a.do("GET", "/action-plans", "", me...)
		require.Equal(t, 200, rec.Code, rec.Body.String())
		list := decode[[]map[string]any](t, rec)
		require.Len(t, list, 2)
		assert.Equal(t, []any{teamShared, mine}, []any{list[0]["id"], list[1]["id"]})
		p := list[0]
		assert.Equal(t, "ap-"+teamShared, p["code"])
		assert.Equal(t, teamCluster, p["clusterId"])
		assert.Equal(t, "web 디플로이먼트를 3개로 늘린다", p["title"])
		assert.Equal(t, "DRAFT", p["status"])
		assert.Equal(t, false, p["running"])
		assert.Equal(t, "caution", p["risk"])
		assert.Equal(t, otherID.String(), p["requestedBy"])
		assert.Equal(t, "배재현", p["requestedByName"])
		assert.Equal(t, float64(1), p["approvals"])
		assert.NotEmpty(t, p["updatedAt"])
		assert.Len(t, p, 11, "Kotlin ActionPlanSummaryResponse 필드 11개")

		// 필터: 클러스터, 상태. approvals 는 상태 필터로 빠진 같은 run 의 계획도 센다
		assert.Len(t, decode[[]any](t, a.do("GET", "/action-plans?clusterId="+myCluster, "", me...)), 1)
		a.draftPlan(t, sharedRun, "call-5", "")
		_, err = a.pool.Exec(t.Context(), `update tbl_action_plan set status = 'STALE' where tool_call_id = 'call-5'`)
		require.NoError(t, err)
		drafts := decode[[]map[string]any](t, a.do("GET", "/action-plans?status=DRAFT&clusterId="+teamCluster, "", me...))
		require.Len(t, drafts, 1)
		assert.Equal(t, float64(2), drafts[0]["approvals"])
		st, _ := a.errCode("GET", "/action-plans?status=DONE", "", me)
		assert.Equal(t, 400, st)
	})

	t.Run("계획 상세를 마크다운과 함께 조회한다", func(t *testing.T) {
		runID := a.conversationRun(t, myCluster, me, true)
		_, err := a.pool.Exec(t.Context(), `update tbl_chat_run set status = 'running' where id = $1`, runID)
		require.NoError(t, err)
		rec := a.do("POST", "/internal/runs/"+runID.String()+"/plans", `{"toolCallId":"call-1","toolName":"scale_resource","risk":"caution","requestHash":"h","payload":`+fixturePayload()+`}`, agent...)
		require.Equal(t, 201, rec.Code, rec.Body.String())
		id := decode[map[string]any](t, rec)["id"].(string)
		for _, step := range []struct{ name, body string }{
			{"dry-run", `{"status":"succeeded","stdout":"ok","stderr":""}`},
			{"offer", `{"decisionGuidance":"되돌리기"}`},
			{"decision", `{"approved":true,"userId":"` + meID.String() + `","call":` + callBody("scale_resource") + `}`},
			{"start", ""},
			{"result", `{"success":true,"stdout":"scaled","stderr":"","exitCode":0}`},
		} {
			require.Equal(t, 200, a.do("POST", "/internal/plans/"+id+"/"+step.name, step.body, agent...).Code, step.name)
		}

		rec = a.do("GET", "/action-plans/"+id, "", me...)
		require.Equal(t, 200, rec.Code, rec.Body.String())
		d := decode[map[string]any](t, rec)
		assert.Equal(t, runID.String(), d["runId"])
		assert.Equal(t, "APPLIED", d["status"])
		assert.Nil(t, d["failureReason"])
		assert.Equal(t, true, d["decision"].(map[string]any)["approved"])
		assert.Equal(t, meID.String(), d["decision"].(map[string]any)["user_id"])
		assert.Equal(t, float64(0), d["executionResult"].(map[string]any)["exit_code"])
		for _, k := range []string{"appliedAt", "createdAt", "updatedAt"} {
			assert.NotEmpty(t, d[k], k)
		}
		md := d["markdown"].(string)
		assert.True(t, strings.HasPrefix(md, "# Action Plan\n\n```yaml\nid: "+d["code"].(string)+"\n"), md)
		assert.Contains(t, md, "status: APPLIED\n")
		assert.Contains(t, md, "# Intent\n\nweb 디플로이먼트를 3개로 늘린다\n")
		assert.Equal(t, "web 디플로이먼트를 3개로 늘린다", d["title"])
		assert.Equal(t, "scale_resource", d["toolName"])
		assert.Len(t, d["command"], 6)
		assert.Equal(t, []any{"파드가 3개가 된다"}, d["expectedEffects"])
		assert.Equal(t, []any{"잠깐 부하가 늘 수 있다"}, d["sideEffects"])
		assert.Equal(t, "실습", d["skill"])
		assert.Equal(t, "succeeded", d["dryRunResult"].(map[string]any)["status"])
		assert.Equal(t, "되돌리기", d["decisionGuidance"])
		assert.Nil(t, d["argocd"])
		assert.NotContains(t, d, "gitops")
		assert.Nil(t, d["pullRequestNumber"])
		assert.Nil(t, d["mergeCommit"])
		assert.Len(t, d, 27, "Kotlin ActionPlanDetailResponse 필드 28개 중 gitops 는 없을 때 빠진다")
	})

	t.Run("GitOps 길 계획 상세에 ArgoCD 경고와 PR·머지 커밋·sync 결과를 꺼내 준다", func(t *testing.T) {
		runID := a.conversationRun(t, myCluster, me, true)
		id := a.draftPlan(t, runID, "call-1", `,"argocd":{"summary":"ArgoCD 앱 api 가 관리합니다","level":"self_heal","applications":["api"]},
			"pull_request":{"number":12,"url":"https://github.com/acme/manifests/pull/12"}`)
		_, err := a.pool.Exec(t.Context(), `update tbl_action_plan set status = 'APPLIED', decision = '{"approved":true}',
			execution_result = '{"success":true,"stdout":"merged","stderr":"","exit_code":0,"at":"2026-12-12T00:00:00Z","merge_commit":"abc123","sync_result":{"status":"Synced","health":"Healthy"}}',
			applied_at = now() where id = $1`, id)
		require.NoError(t, err)
		d := decode[map[string]any](t, a.do("GET", "/action-plans/"+id, "", me...))
		assert.Equal(t, "self_heal", d["argocd"].(map[string]any)["level"])
		assert.Equal(t, []any{"api"}, d["argocd"].(map[string]any)["applications"])
		assert.Equal(t, float64(12), d["pullRequestNumber"])
		assert.Equal(t, "https://github.com/acme/manifests/pull/12", d["pullRequestUrl"])
		assert.Equal(t, "abc123", d["mergeCommit"])
		assert.Equal(t, map[string]any{"status": "Synced", "health": "Healthy"}, d["syncResult"])
	})

	t.Run("새 리소스 계획 상세에는 새 리소스와 경고만 내주고 payload 의 다른 칸은 내주지 않는다", func(t *testing.T) {
		runID := a.conversationRun(t, myCluster, me, true)
		id := a.draftPlan(t, runID, "call-1", `,"gitops":{"repository":"acme/manifests","file_diff":"+password: file-diff-secret",
			"render_diff":"+password: render-diff-secret","warnings":["warnings-secret"],"notice":"notice-secret",
			"new_resources":[{"api_version":"apps/v1","kind":"Deployment","name":"caddy","namespace":"shop","file":"apps/plain/caddy.yaml","manifest_yaml":"manifest-secret"}],
			"risk_warnings":[
				{"code":"latest_image","location":{"file":"apps/plain/caddy.yaml","resource":"Deployment shop/caddy","field":"spec.template.spec.containers[caddy].image","value":"caddy:latest","raw":"location-secret"},
				 "risk":"다른 버전이 뜰 수 있어요","suggestion":"버전을 정해 주세요","text":"한 줄","raw":"warning-secret"},
				{"code":"plaintext_env","location":{"file":"apps/plain/caddy.yaml","resource":"Deployment shop/caddy","field":"env","value":null},
				 "risk":"값이 평문으로 남아요","suggestion":"Secret 을 쓰세요","text":"다른 한 줄"},
				{"code":"no_location","risk":"x"}]}`)
		rec := a.do("GET", "/action-plans/"+id, "", me...)
		require.Equal(t, 200, rec.Code, rec.Body.String())
		assert.NotContains(t, rec.Body.String(), "secret")
		g := decode[map[string]any](t, rec)["gitops"].(map[string]any)
		assert.Len(t, g, 2)
		assert.Equal(t, map[string]any{"api_version": "apps/v1", "kind": "Deployment", "name": "caddy", "namespace": "shop", "file": "apps/plain/caddy.yaml"},
			g["new_resources"].([]any)[0])
		w := g["risk_warnings"].([]any)
		w0 := w[0].(map[string]any)
		assert.Equal(t, "latest_image", w0["code"])
		assert.Equal(t, "Deployment shop/caddy", w0["location"].(map[string]any)["resource"])
		assert.Equal(t, "caddy:latest", w0["location"].(map[string]any)["value"])
		assert.Equal(t, []any{"다른 버전이 뜰 수 있어요", "버전을 정해 주세요", "한 줄"}, []any{w0["risk"], w0["suggestion"], w0["text"]})
		assert.Contains(t, w[1].(map[string]any)["location"], "value")
		assert.Nil(t, w[1].(map[string]any)["location"].(map[string]any)["value"])
		assert.Contains(t, w[2], "location")
		assert.Nil(t, w[2].(map[string]any)["location"], "location 이 없으면 null 로 둔다")
	})

	t.Run("새 리소스 칸이 없는 GitOps 계획 상세에는 gitops 칸이 없다", func(t *testing.T) {
		id := a.draftPlan(t, a.conversationRun(t, myCluster, me, true), "call-1", `,"gitops":{"repository":"acme/manifests","file_diff":"+replicas: 3","warnings":[]}`)
		assert.NotContains(t, decode[map[string]any](t, a.do("GET", "/action-plans/"+id, "", me...)), "gitops")
	})

	t.Run("남의 Private 방 계획은 볼 수 없다", func(t *testing.T) {
		id := a.draftPlan(t, a.conversationRun(t, teamCluster, other, false), "call-1", `,"gitops":{"risk_warnings":[{"code":"x","risk":"위험"}]}`)
		st, cd := a.errCode("GET", "/action-plans/"+id, "", me)
		assert.Equal(t, []any{404, "NOT_FOUND"}, []any{st, cd})
		assert.Equal(t, 200, a.do("GET", "/action-plans/"+id, "", other...).Code)
		st, cd = a.errCode("GET", "/action-plans/"+uuid.NewString(), "", me)
		assert.Equal(t, []any{404, "NOT_FOUND"}, []any{st, cd})
	})
}
