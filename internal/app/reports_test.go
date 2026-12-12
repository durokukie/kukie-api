package app

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/durokukie/kukie-api/internal/report"
	"github.com/durokukie/kukie-api/internal/store"
)

// fakeOutliner 는 Kotlin FakeReportOutlineClient 다.
type fakeOutliner struct {
	mu      sync.Mutex
	answer  func(report.Source) *report.Outline
	failing bool
	sources []report.Source
}

func (f *fakeOutliner) Outline(_ context.Context, src report.Source) (*report.Outline, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sources = append(f.sources, src)
	if f.failing {
		return nil, errors.New("AI 를 부르지 못함")
	}
	if f.answer != nil {
		return f.answer(src), nil
	}
	return nil, nil
}

type noPrometheus struct{}

func (noPrometheus) Read(context.Context, store.TblCluster, time.Time, time.Time) report.MetricsResult {
	return report.MetricsResult{Reason: report.MetricsNoPrometheus}
}

type reportEnv struct {
	testApp
	t        *testing.T
	outliner *fakeOutliner
}

func newReportEnv(t *testing.T) *reportEnv {
	a := newTestApp(t, nil)
	f := &fakeOutliner{}
	a.Reports.Use(f, noPrometheus{})
	return &reportEnv{testApp: a, t: t, outliner: f}
}

func (e *reportEnv) exec(query string, args ...any) {
	e.t.Helper()
	_, err := e.pool.Exec(e.t.Context(), query, args...)
	require.NoError(e.t, err)
}

// conversation 은 대화를 바로 넣는다 (Kotlin ChatFixture.session). 제목은 「새 대화」.
func (e *reportEnv) conversation(user uuid.UUID, cluster string, shared bool) uuid.UUID {
	id := uuid.Must(uuid.NewV7())
	vis := "PRIVATE"
	if shared {
		vis = "SHARED"
	}
	e.exec(`insert into tbl_chat_session (id, user_id, cluster_id, title, context_name, namespace, cluster_fingerprint, visibility, version, created_at, updated_at)
		values ($1, $2, $3, '새 대화', 'prod', 'web', 'fp', $4, 1, now(), now())`, id, user, cluster, vis)
	return id
}

// turnRun 은 끝난 chat run 을 넣는다 (Kotlin ChatFixture.run).
func (e *reportEnv) turnRun(session uuid.UUID, turn int, input string, by *uuid.UUID) uuid.UUID {
	id := uuid.Must(uuid.NewV7())
	e.exec(`insert into tbl_chat_run (id, session_id, request_id, turn_no, kind, mode, status, input_text, requested_by, started_at, created_at, updated_at)
		values ($1, $2, $3, $4, 'chat', 'ask', 'completed', $5, $6, now() - interval '1 minute', now(), now())`, id, session, "req-"+id.String(), turn, input, by)
	return id
}

func (e *reportEnv) createConversationReport(h []string, conv uuid.UUID, tz string) string {
	e.t.Helper()
	path := "/conversations/" + conv.String() + "/reports"
	if tz != "" {
		path += "?tz=" + tz
	}
	rec := e.do("POST", path, "", h...)
	require.Equal(e.t, 201, rec.Code, rec.Body.String())
	r := decode[map[string]any](e.t, rec)
	assert.Equal(e.t, "GENERATING", r["status"])
	assert.Nil(e.t, r["content"])
	e.Reports.Wait()
	return r["id"].(string)
}

func (e *reportEnv) get(h []string, id string) map[string]any {
	e.t.Helper()
	rec := e.do("GET", "/reports/"+id, "", h...)
	require.Equal(e.t, 200, rec.Code, rec.Body.String())
	return decode[map[string]any](e.t, rec)
}

func (e *reportEnv) count() int {
	var n int
	require.NoError(e.t, e.pool.QueryRow(e.t.Context(), `select count(*) from tbl_report`).Scan(&n))
	return n
}

// Kotlin ReportIntegrationTest
func TestReports(t *testing.T) {
	e := newReportEnv(t)
	meID, me := e.user(t, "나", "me@example.com")
	memberID, member := e.user(t, "팀원", "member@example.com")
	teamID := decode[teamBody](t, e.do("POST", "/teams", `{"name":"Kukie"}`, me...)).ID
	inv := decode[map[string]any](t, e.do("POST", "/teams/"+teamID+"/invitations", `{"email":"member@example.com"}`, me...))
	require.Equal(t, 204, e.do("POST", "/teams/invitations/"+inv["id"].(string)+"/accept", "", member...).Code)
	n := 0
	newCluster := func() string {
		n++
		return e.cluster(t, uuid.MustParse(teamID), meID, "dev"+strings.Repeat("x", n), "GENERIC", "ns"+strings.Repeat("x", n))
	}

	t.Run("대화 보고서를 만들면 AI 가 고른 턴과 변경을 담아 저장한다", func(t *testing.T) {
		cl := newCluster()
		conv := e.conversation(meID, cl, true)
		e.turnRun(conv, 1, "파드 목록 보여줘", nil)
		scaled := e.turnRun(conv, 2, "3개로 늘려줘", &meID)
		e.decidedPlan(t, scaled, "call-1", meID, true)
		e.outliner.answer = func(report.Source) *report.Outline {
			return &report.Outline{Summary: ptr("배포 수를 늘렸다."), Tasks: []report.Task{{Title: "배포 수 조정", Summary: ptr("3개로 늘렸다."), Turns: []report.TurnRef{{ConversationID: conv, Seq: 2}}}}}
		}
		defer func() { e.outliner.answer = nil }()
		id := e.createConversationReport(me, conv, "Asia/Seoul")

		r := e.get(me, id)
		assert.Equal(t, "CONVERSATION", r["kind"])
		assert.Equal(t, "READY", r["status"])
		assert.Equal(t, cl, r["clusterId"])
		assert.Equal(t, conv.String(), r["conversationId"])
		assert.Equal(t, meID.String(), r["ownerId"])
		assert.Equal(t, true, r["shared"])
		assert.Equal(t, "새 대화", r["title"])
		assert.Equal(t, true, r["aiRefined"])
		assert.Equal(t, float64(2), r["throughTurn"])
		assert.Equal(t, "Asia/Seoul", r["timeZone"])
		assert.Equal(t, float64(1), r["version"])
		assert.Len(t, r, 19, "Kotlin ReportResponse 필드 19개")
		content := r["content"].(string)
		assert.True(t, strings.HasPrefix(content, "# 새 대화\n"), content)
		assert.Contains(t, content, "(Asia/Seoul) · 나 · 변경 1건 (적용 1)\n\n## 요약\n\n배포 수를 늘렸다.\n")
		assert.Contains(t, content, "## 한 일\n\n- **배포 수 조정**: 3개로 늘렸다.\n")
		assert.Contains(t, content, "| 나 | scale `deployment/web` | caution | 나 승인 | 적용 | - |")

		list := decode[[]map[string]any](t, e.do("GET", "/reports?clusterId="+cl, "", me...))
		require.Len(t, list, 1)
		assert.Equal(t, id, list[0]["id"])
		assert.NotContains(t, list[0], "content")
		assert.Len(t, list[0], 14, "Kotlin ReportSummaryResponse 필드 14개")
	})

	t.Run("AI 를 부르지 못해도 변경이 있는 턴만 담아 보고서를 만든다", func(t *testing.T) {
		conv := e.conversation(meID, newCluster(), false)
		e.turnRun(conv, 1, "파드 목록 보여줘", nil)
		run := e.turnRun(conv, 2, "3개로 늘려줘", nil)
		e.exec(`insert into tbl_action_plan (id, code, run_id, tool_call_id, tool_name, status, risk, payload, request_hash, decision, created_at, updated_at)
			values ($1, $2, $3, 'call-1', 'scale_resource', 'APPROVED', 'caution', $4::jsonb, 'h', '{"approved":true}', now(), now())`,
			uuid.Must(uuid.NewV7()), "ap-"+uuid.NewString(), run, planPayload)
		e.outliner.failing = true
		defer func() { e.outliner.failing = false }()
		r := e.get(me, e.createConversationReport(me, conv, ""))
		assert.Equal(t, "READY", r["status"])
		assert.Equal(t, false, r["aiRefined"])
		assert.Equal(t, false, r["shared"])
		assert.Equal(t, "Asia/Seoul", r["timeZone"], "tz 가 없으면 팀의 보고서 시간대")
		content := r["content"].(string)
		assert.Contains(t, content, "## 한 일\n\n- web 디플로이먼트를 3개로 늘린다 (진행 중)\n")
		assert.Contains(t, content, "## 남은 일\n\n- 진행 중: web 디플로이먼트를 3개로 늘린다\n")
		assert.NotContains(t, content, "파드 목록 보여줘")
	})

	t.Run("끝난 턴이 그대로면 앞의 것을, 턴이 늘거나 진행 중 턴이 끝나면 새로 만든다", func(t *testing.T) {
		before := e.count()
		conv := e.conversation(meID, newCluster(), false)
		e.turnRun(conv, 1, "파드 목록 보여줘", nil)
		first := e.createConversationReport(me, conv, "")
		rec := e.do("POST", "/conversations/"+conv.String()+"/reports", "", me...)
		require.Equal(t, 200, rec.Code)
		assert.Equal(t, first, decode[map[string]any](t, rec)["id"])
		assert.Equal(t, "READY", decode[map[string]any](t, rec)["status"])
		assert.Equal(t, before+1, e.count())

		e.turnRun(conv, 2, "3개로 늘려줘", nil)
		second := e.createConversationReport(me, conv, "")
		assert.NotEqual(t, first, second)

		run3 := e.turnRun(conv, 3, "더", nil)
		e.exec(`update tbl_chat_run set status = 'awaiting_approval' where id = $1`, run3)
		third := e.createConversationReport(me, conv, "")
		assert.Equal(t, float64(2), e.get(me, third)["throughTurn"], "진행 중 턴은 세지 않는다")
		e.exec(`update tbl_chat_run set status = 'completed' where id = $1`, run3)
		assert.NotEqual(t, third, e.createConversationReport(me, conv, ""))
	})

	t.Run("만드는 사이 대화가 지워진 보고서는 남기지 않는다", func(t *testing.T) {
		cl := newCluster()
		conv := e.conversation(meID, cl, false)
		id := uuid.Must(uuid.NewV7())
		e.exec(`insert into tbl_report (id, kind, cluster_id, conversation_id, owner_id, shared, title, status, ai_refined, time_zone, version, created_at, updated_at)
			values ($1, 'CONVERSATION', $2, $3, $4, false, '새 대화', 'GENERATING', false, 'UTC', 1, now(), now())`, id, cl, conv, meID)
		e.exec(`delete from tbl_chat_session where id = $1`, conv)
		require.NoError(t, e.Reports.Generate(t.Context(), id))
		var exists bool
		require.NoError(t, e.pool.QueryRow(t.Context(), `select exists(select 1 from tbl_report where id = $1)`, id).Scan(&exists))
		assert.False(t, exists)
	})

	t.Run("클러스터의 최근 7일 Shared 대화로 주간 보고서를 직접 만든다", func(t *testing.T) {
		cl := newCluster()
		shared := e.conversation(meID, cl, true)
		old := e.turnRun(shared, 1, "지난달 점검", nil)
		e.exec(`update tbl_chat_run set started_at = now() - interval '8 days' where id = $1`, old)
		e.turnRun(shared, 2, "api 가 왜 죽어?", nil)
		e.turnRun(e.conversation(meID, cl, false), 1, "혼자 본 것", nil)
		e.outliner.sources = nil
		rec := e.do("POST", "/clusters/"+cl+"/weekly-reports", "", me...)
		require.Equal(t, 201, rec.Code, rec.Body.String())
		r := decode[map[string]any](t, rec)
		assert.Equal(t, []any{"WEEKLY", "GENERATING", true, meID.String()}, []any{r["kind"], r["status"], r["shared"], r["ownerId"]})
		assert.Regexp(t, `^devx+ 주간 보고서 \(\d{4}-\d{2}-\d{2} ~ \d{4}-\d{2}-\d{2}\)$`, r["title"])
		e.Reports.Wait()
		require.Len(t, e.outliner.sources, 1)
		src := e.outliner.sources[0]
		require.Len(t, src.Conversations, 1)
		assert.Equal(t, shared, src.Conversations[0].Conversation.ID)
		require.Len(t, src.Conversations[0].Turns, 1)
		assert.Equal(t, int32(2), src.Conversations[0].Turns[0].Seq)
		content := e.get(me, r["id"].(string))["content"].(string)
		assert.Contains(t, content, "· 대화 1개 · 변경 없음\n\n## 운영 지표\n\n클러스터에서 Prometheus 를 찾지 못해 지표를 싣지 못함.\n\n변경이나 기록할 작업 없음.\n")
	})

	t.Run("자동 주간 보고서가 있으면 그 뒤부터, 일주일보다 오래됐으면 최근 일주일만 담는다", func(t *testing.T) {
		for _, c := range []struct {
			daysAgo   int
			wantStart func(lastEnd, periodEnd time.Time) time.Time
		}{
			{3, func(lastEnd, _ time.Time) time.Time { return lastEnd }},
			{10, func(_, periodEnd time.Time) time.Time {
				seoul, _ := time.LoadLocation("Asia/Seoul")
				return periodEnd.In(seoul).AddDate(0, 0, -7).UTC()
			}},
		} {
			cl := newCluster()
			lastEnd := time.Now().UTC().AddDate(0, 0, -c.daysAgo).Truncate(time.Second)
			e.exec(`insert into tbl_report (id, kind, cluster_id, shared, title, status, period_start, period_end, ai_refined, time_zone, version, created_at, updated_at)
				values ($1, 'WEEKLY', $2, true, 'auto', 'READY', $3::timestamp - interval '7 days', $3, false, 'Asia/Seoul', 1, now(), now())`,
				uuid.Must(uuid.NewV7()), cl, lastEnd)
			rec := e.do("POST", "/clusters/"+cl+"/weekly-reports", "", me...)
			require.Equal(t, 201, rec.Code, rec.Body.String())
			var start, end time.Time
			require.NoError(t, e.pool.QueryRow(t.Context(), `select period_start, period_end from tbl_report where id = $1`, decode[map[string]any](t, rec)["id"]).Scan(&start, &end))
			assert.True(t, c.wantStart(lastEnd, end).Equal(start), "daysAgo=%d start=%s", c.daysAgo, start)
			e.Reports.Wait()
		}
	})

	t.Run("보고서를 고치면 version 이 오르고 낡은 version 으로는 저장할 수 없다", func(t *testing.T) {
		conv := e.conversation(meID, newCluster(), true)
		id := e.createConversationReport(me, conv, "")
		rec := e.do("PUT", "/reports/"+id, `{"title":"고친 제목","content":"# 고친 본문","version":1}`, member...)
		require.Equal(t, 200, rec.Code, rec.Body.String())
		r := decode[map[string]any](t, rec)
		assert.Equal(t, []any{"고친 제목", "# 고친 본문", float64(2), memberID.String()}, []any{r["title"], r["content"], r["version"], r["editedBy"]})
		st, cd := e.errCode("PUT", "/reports/"+id, `{"title":"늦은 제목","content":"# 늦은 본문","version":1}`, me)
		assert.Equal(t, []any{409, "REPORT_CHANGED"}, []any{st, cd})
		assert.Equal(t, "고친 제목", e.get(me, id)["title"])
		st, cd = e.errCode("PUT", "/reports/"+id, `{"title":" ","content":"x","version":2}`, me)
		assert.Equal(t, []any{400, "BAD_REQUEST"}, []any{st, cd})
	})

	t.Run("만드는 중인 보고서는 고칠 수 없다", func(t *testing.T) {
		cl := newCluster()
		conv := e.conversation(meID, cl, false)
		id := uuid.Must(uuid.NewV7())
		e.exec(`insert into tbl_report (id, kind, cluster_id, conversation_id, owner_id, shared, title, status, ai_refined, time_zone, version, created_at, updated_at)
			values ($1, 'CONVERSATION', $2, $3, $4, false, '새 대화', 'GENERATING', false, 'UTC', 1, now(), now())`, id, cl, conv, meID)
		st, cd := e.errCode("PUT", "/reports/"+id.String(), `{"title":"제목","content":"본문","version":1}`, me)
		assert.Equal(t, []any{409, "REPORT_NOT_READY"}, []any{st, cd})
	})

	t.Run("Private 대화의 보고서는 만든 사람만 본다", func(t *testing.T) {
		conv := e.conversation(memberID, newCluster(), false)
		id := e.createConversationReport(member, conv, "")
		st, cd := e.errCode("GET", "/reports/"+id, "", me)
		assert.Equal(t, []any{404, "REPORT_NOT_FOUND"}, []any{st, cd})
		st, _ = e.errCode("PUT", "/reports/"+id, `{"title":"제목","content":"본문","version":1}`, me)
		assert.Equal(t, 404, st)
		for _, r := range decode[[]map[string]any](t, e.do("GET", "/reports", "", me...)) {
			assert.NotEqual(t, id, r["id"])
		}
		assert.Equal(t, 200, e.do("GET", "/reports/"+id, "", member...).Code)
	})

	t.Run("대화를 지워도 보고서는 남는다", func(t *testing.T) {
		conv := e.conversation(meID, newCluster(), false)
		id := e.createConversationReport(me, conv, "")
		require.Equal(t, 204, e.do("DELETE", "/conversations/"+conv.String(), "", me...).Code)
		r := e.get(me, id)
		assert.Equal(t, []any{"READY", conv.String()}, []any{r["status"], r["conversationId"]})
	})

	t.Run("Shared 보고서는 만든 사람이나 팀 관리자가 지운다", func(t *testing.T) {
		cl := newCluster()
		mine := e.createConversationReport(member, e.conversation(memberID, cl, true), "")
		others := e.createConversationReport(member, e.conversation(memberID, cl, true), "")
		_, outsider := e.user(t, "남", "out-"+uuid.NewString()[:6]+"@example.com")
		st, cd := e.errCode("DELETE", "/reports/"+mine, "", outsider)
		assert.Equal(t, []any{404, "REPORT_NOT_FOUND"}, []any{st, cd})
		// 관리자 아닌 팀원(다른 사람의 공유 보고서)은 못 지운다
		_, third := e.user(t, "셋째", "third@example.com")
		inv := decode[map[string]any](t, e.do("POST", "/teams/"+teamID+"/invitations", `{"email":"third@example.com"}`, me...))
		require.Equal(t, 204, e.do("POST", "/teams/invitations/"+inv["id"].(string)+"/accept", "", third...).Code)
		st, cd = e.errCode("DELETE", "/reports/"+mine, "", third)
		assert.Equal(t, []any{403, "NOT_TEAM_ADMIN"}, []any{st, cd})
		assert.Equal(t, "보고서는 만든 사람이나 팀 관리자만 지울 수 있습니다.", decode[map[string]string](t, e.do("DELETE", "/reports/"+mine, "", third...))["message"])
		assert.Equal(t, 204, e.do("DELETE", "/reports/"+mine, "", member...).Code)
		assert.Equal(t, 204, e.do("DELETE", "/reports/"+others, "", me...).Code)
	})

	t.Run("한 사람이 한 시간에 만들 수 있는 보고서 수를 넘으면 거절한다", func(t *testing.T) {
		_, quota := e.user(t, "많이", "quota@example.com")
		qTeam := decode[teamBody](t, e.do("POST", "/teams", `{"name":"Q"}`, quota...)).ID
		var quotaID uuid.UUID
		require.NoError(t, e.pool.QueryRow(t.Context(), `select id from tbl_user where email = 'quota@example.com'`).Scan(&quotaID))
		cl := e.cluster(t, uuid.MustParse(qTeam), quotaID, "q", "GENERIC", "q")
		for range 30 {
			e.createConversationReport(quota, e.conversation(quotaID, cl, false), "")
		}
		conv := e.conversation(quotaID, cl, false)
		before := e.count()
		st, cd := e.errCode("POST", "/conversations/"+conv.String()+"/reports", "", quota)
		assert.Equal(t, []any{429, "REPORT_TOO_MANY"}, []any{st, cd})
		assert.Equal(t, before, e.count())
	})

	t.Run("클러스터나 팀을 지우면 그 보고서도 지워진다", func(t *testing.T) {
		kTeam := decode[teamBody](t, e.do("POST", "/teams", `{"name":"K"}`, me...)).ID
		deleted := e.cluster(t, uuid.MustParse(kTeam), meID, "dev", "GENERIC", "a")
		kept := e.cluster(t, uuid.MustParse(kTeam), meID, "prod", "GENERIC", "b")
		e.createConversationReport(me, e.conversation(meID, deleted, false), "")
		e.createConversationReport(me, e.conversation(meID, kept, false), "")
		require.Equal(t, 204, e.do("DELETE", "/clusters/"+deleted+"?deleteConversations=true", "", me...).Code)
		var left []string
		rows, err := e.pool.Query(t.Context(), `select cluster_id::text from tbl_report r join tbl_cluster c on c.id = r.cluster_id where c.team_id = $1`, kTeam)
		require.NoError(t, err)
		for rows.Next() {
			var s string
			require.NoError(t, rows.Scan(&s))
			left = append(left, s)
		}
		assert.Equal(t, []string{kept}, left)
		require.Equal(t, 204, e.do("DELETE", "/teams/"+kTeam, "", me...).Code)
		var n int
		require.NoError(t, e.pool.QueryRow(t.Context(), `select count(*) from tbl_report where cluster_id = $1`, kept).Scan(&n))
		assert.Zero(t, n)
	})
}

func ptr[T any](v T) *T { return &v }
