package app

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func (e *reportEnv) nextAt(teamID string) time.Time {
	var at time.Time
	require.NoError(e.t, e.pool.QueryRow(e.t.Context(), `select report_next_at from tbl_team where id = $1`, teamID).Scan(&at))
	return at
}

func (e *reportEnv) sharedRun(user uuid.UUID, cluster string, shared bool) {
	conv := e.conversation(user, cluster, shared)
	e.turnRun(conv, 1, "점검", &user)
}

// Kotlin WeeklyReportSchedulerTest
func TestReportScheduler(t *testing.T) {
	e := newReportEnv(t)
	meID, me := e.user(t, "나", "me@example.com")
	memberID, member := e.user(t, "팀원", "member@example.com")
	newTeam := func() string { return decode[teamBody](t, e.do("POST", "/teams", `{"name":"t"}`, me...)).ID }
	reports := func(teamID string) []map[string]any {
		var out []map[string]any
		rows, err := e.pool.Query(t.Context(), `select r.id::text, r.cluster_id::text, r.owner_id is null, r.shared, r.period_start, r.period_end, r.time_zone, r.status
			from tbl_report r join tbl_cluster c on c.id = r.cluster_id where c.team_id = $1`, teamID)
		require.NoError(t, err)
		for rows.Next() {
			var id, cl, tz, st string
			var auto, shared bool
			var start, end time.Time
			require.NoError(t, rows.Scan(&id, &cl, &auto, &shared, &start, &end, &tz, &st))
			out = append(out, map[string]any{"id": id, "cluster": cl, "auto": auto, "shared": shared, "start": start, "end": end, "tz": tz, "status": st})
		}
		return out
	}

	t.Run("때가 된 팀의 Shared 대화가 있던 클러스터마다 주간 보고서를 만들고 다음 회차로 넘긴다", func(t *testing.T) {
		teamID := newTeam()
		tid := uuid.MustParse(teamID)
		active := e.cluster(t, tid, meID, "dev", "GENERIC", "a")
		privateOnly := e.cluster(t, tid, meID, "stage", "GENERIC", "b")
		e.cluster(t, tid, meID, "prod", "GENERIC", "c")
		slot := e.nextAt(teamID)
		// 회차 직전 일주일 안에 든 run (Kotlin 은 now 로 넣고 slot 을 기다리지 않고 부른다: 여기서는 run 을 slot 하루 전으로 옮긴다)
		e.sharedRun(meID, active, true)
		e.sharedRun(meID, privateOnly, false)
		e.exec(`update tbl_chat_run set started_at = $1::timestamp - interval '1 day'`, slot)
		notYet := newTeam()
		e.sharedRun(meID, e.cluster(t, uuid.MustParse(notYet), meID, "other", "GENERIC", "d"), true)
		e.exec(`update tbl_team set report_next_at = $1::timestamp + interval '1 day' where id = $2`, slot, notYet)

		require.NoError(t, e.ReportScheduler.CreateScheduled(t.Context(), slot.Add(30*time.Second)))
		e.Reports.Wait()

		got := reports(teamID)
		require.Len(t, got, 1)
		r := got[0]
		assert.Equal(t, active, r["cluster"])
		assert.Equal(t, true, r["auto"])
		assert.Equal(t, true, r["shared"])
		assert.True(t, slot.AddDate(0, 0, -7).Equal(r["start"].(time.Time)))
		assert.True(t, slot.Equal(r["end"].(time.Time)))
		assert.Equal(t, "Asia/Seoul", r["tz"])
		assert.Equal(t, "READY", r["status"])
		assert.True(t, slot.AddDate(0, 0, 7).Equal(e.nextAt(teamID)))
		assert.Empty(t, reports(notYet))

		// 같은 회차를 다시 돌려도 보고서는 하나다
		e.exec(`update tbl_team set report_next_at = $1 where id = $2`, slot, teamID)
		require.NoError(t, e.ReportScheduler.CreateScheduled(t.Context(), slot))
		e.Reports.Wait()
		assert.Len(t, reports(teamID), 1)
		assert.True(t, slot.AddDate(0, 0, 7).Equal(e.nextAt(teamID)))
	})

	t.Run("자동으로 만든 주간 보고서가 완성되면 팀 구성원에게 알린다", func(t *testing.T) {
		teamID := newTeam()
		inv := decode[map[string]any](t, e.do("POST", "/teams/"+teamID+"/invitations", `{"email":"member@example.com"}`, me...))
		require.Equal(t, 204, e.do("POST", "/teams/invitations/"+inv["id"].(string)+"/accept", "", member...).Code)
		e.exec(`delete from tbl_notification`)
		cl := e.cluster(t, uuid.MustParse(teamID), meID, "dev", "GENERIC", "e")
		slot := e.nextAt(teamID)
		e.sharedRun(memberID, cl, true)
		e.exec(`update tbl_chat_run set started_at = $1::timestamp - interval '1 day' where session_id in (select id from tbl_chat_session where cluster_id = $2)`, slot, cl)
		require.NoError(t, e.ReportScheduler.CreateScheduled(t.Context(), slot))
		e.Reports.Wait()
		got := reports(teamID)
		require.Len(t, got, 1)
		var title string
		require.NoError(t, e.pool.QueryRow(t.Context(), `select title from tbl_report where id = $1`, got[0]["id"]).Scan(&title))
		for _, h := range [][]string{me, member} {
			inbox := decode[map[string]any](t, e.do("GET", "/inbox", "", h...))
			ns := inbox["notifications"].([]any)
			require.Len(t, ns, 1)
			n := ns[0].(map[string]any)
			assert.Equal(t, "WEEKLY_REPORT_READY", n["kind"])
			p := n["payload"].(map[string]any)
			assert.Equal(t, []any{got[0]["id"], title, teamID}, []any{p["reportId"], p["subject"], p["teamId"]})
		}
	})

	t.Run("관리자가 꺼 둔 팀은 때가 지나도 주간 보고서를 만들지 않는다", func(t *testing.T) {
		teamID := newTeam()
		e.sharedRun(meID, e.cluster(t, uuid.MustParse(teamID), meID, "dev", "GENERIC", "f"), true)
		rec := e.do("PUT", "/teams/"+teamID+"/report-schedule", `{"enabled":false,"day":"MONDAY","time":"09:00","timeZone":"Asia/Seoul"}`, me...)
		require.Equal(t, 200, rec.Code, rec.Body.String())
		s := decode[teamBody](t, rec).ReportSchedule
		assert.Equal(t, []any{false, "MONDAY", nil}, []any{s["enabled"], s["day"], s["nextAt"]})
		require.NoError(t, e.ReportScheduler.CreateScheduled(t.Context(), e.nextAt(teamID).AddDate(0, 0, 1)))
		assert.Empty(t, reports(teamID))
	})

	t.Run("만들다 멈춘 보고서는 10분 뒤 다시 만들고, 만든 지 하루가 지난 것은 그대로 둔다", func(t *testing.T) {
		teamID := newTeam()
		cl := e.cluster(t, uuid.MustParse(teamID), meID, "dev", "GENERIC", "g")
		conv := e.conversation(meID, cl, false)
		ids := map[string]uuid.UUID{}
		for _, name := range []string{"stalled", "fresh", "abandoned"} {
			ids[name] = uuid.Must(uuid.NewV7())
			e.exec(`insert into tbl_report (id, kind, cluster_id, conversation_id, owner_id, shared, title, status, ai_refined, time_zone, version, created_at, updated_at)
				values ($1, 'CONVERSATION', $2, $3, $4, false, '새 대화', 'GENERATING', false, 'UTC', 1, now(), now())`, ids[name], cl, conv, meID)
		}
		e.exec(`update tbl_report set created_at = now() - interval '11 minutes', updated_at = now() - interval '11 minutes' where id = $1`, ids["stalled"])
		e.exec(`update tbl_report set created_at = now() - interval '25 hours', updated_at = now() - interval '11 minutes' where id = $1`, ids["abandoned"])
		require.NoError(t, e.ReportScheduler.ResumeStalled(t.Context(), time.Now().UTC()))
		e.Reports.Wait()
		status := func(id uuid.UUID) string {
			var s string
			require.NoError(t, e.pool.QueryRow(t.Context(), `select status from tbl_report where id = $1`, id).Scan(&s))
			return s
		}
		assert.Equal(t, "READY", status(ids["stalled"]))
		assert.Equal(t, "GENERATING", status(ids["fresh"]))
		assert.Equal(t, "GENERATING", status(ids["abandoned"]))
	})
}
