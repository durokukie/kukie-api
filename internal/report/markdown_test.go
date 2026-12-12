package report

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"

	"github.com/durokukie/kukie-api/internal/chat"
	"github.com/durokukie/kukie-api/internal/jsontime"
)

// Kotlin ReportMarkdownTest 를 옮겼다 (ReportFixture 포함).

var fixtureStarted = time.Date(2026, 11, 4, 12, 49, 0, 0, time.UTC)

func ptr[T any](v T) *T { return &v }

func src(kind string, worklogs ...chat.Worklog) Source {
	s := Source{Kind: kind, ClusterName: "운영", Conversations: worklogs}
	if kind == KindWeekly {
		s.PeriodStart = ptr(time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC))
		s.PeriodEnd = ptr(time.Date(2026, 11, 9, 0, 0, 0, 0, time.UTC))
	}
	return s
}

type wl struct {
	id     uuid.UUID
	title  string
	people map[uuid.UUID]string
}

func worklog(o wl, turns ...chat.WorklogTurn) chat.Worklog {
	if o.id == uuid.Nil {
		o.id = uuid.New()
	}
	if o.title == "" {
		o.title = "api 점검"
	}
	w := chat.Worklog{
		Conversation: chat.WorklogConversation{ID: o.id, Title: o.title, Shared: true, OwnerID: uuid.New(), CreatedAt: jsontime.InstantAt(fixtureStarted)},
		Environment:  chat.WorklogEnvironment{ClusterName: "운영", Context: "prod", Namespace: "web", Fingerprint: "fp"},
		Turns:        turns,
	}
	for id, n := range o.people {
		w.People = append(w.People, chat.WorklogPerson{ID: id, Name: n})
	}
	return w
}

type tu struct {
	request     string
	requestedBy *uuid.UUID
	changes     []chat.WorklogChange
	answer      *chat.WorklogAnswer
	kind        string
}

func turn(seq int32, o tu) chat.WorklogTurn {
	if o.request == "" {
		o.request = "파드 목록 보여줘"
	}
	if o.kind == "" {
		o.kind = "chat"
	}
	start := fixtureStarted.Add(time.Duration(seq) * time.Minute)
	return chat.WorklogTurn{Seq: seq, Kind: o.kind, Mode: "학습", Status: "completed", RequestedBy: o.requestedBy, Request: &o.request,
		StartedAt: jsontime.InstantAt(start), FinishedAt: jsontime.InstantPtr(ptr(start.Add(10 * time.Second))),
		Steps: []chat.WorklogStep{}, Changes: o.changes, Answer: o.answer}
}

type ch struct {
	intent    string
	status    string
	rejected  bool
	decidedBy *uuid.UUID
	target    any
}

func change(o ch) chat.WorklogChange {
	if o.intent == "" {
		o.intent = "web 디플로이먼트를 3개로 늘린다"
	}
	if o.status == "" {
		o.status = "APPLIED"
	}
	if o.target == nil {
		o.target = map[string]any{"namespace": "web", "resources": []any{map[string]any{"kind": "deployment", "name": "web"}}}
	}
	c := chat.WorklogChange{Code: "ap-1", Tool: "scale_resource", Intent: &o.intent, Command: []any{}, Target: o.target, Risk: "caution", Status: o.status}
	if o.decidedBy != nil {
		c.Decision = &chat.WorklogDecision{Approved: !o.rejected, By: o.decidedBy, At: jsontime.InstantPtr(ptr(fixtureStarted.Add(30 * time.Second)))}
	}
	return c.WithProposedAt(fixtureStarted)
}

func finding(next *string) *chat.WorklogAnswer {
	return &chat.WorklogAnswer{Narration: ptr("메모리가 부족해요"),
		Finding:             &chat.WorklogFinding{Cause: ptr("OOMKilled"), Evidence: ptr("exit 137"), Recommendation: ptr("한도를 올리세요")},
		SuggestedNextAction: next}
}

func task(conv uuid.UUID, title string, seq int32, summary *string, followUps ...string) Task {
	return Task{Title: title, Summary: summary, Turns: []TurnRef{{conv, seq}}, FollowUps: followUps}
}

func outline(tasks ...Task) *Outline {
	return &Outline{Summary: ptr("전체 요약입니다."), Tasks: tasks}
}

func render(s Source, o *Outline) string { return Render("보고서", time.UTC, s, o, nil) }

func TestReportMarkdown(t *testing.T) {
	conv := uuid.New()
	kim, lee := uuid.New(), uuid.New()

	t.Run("AI 가 고른 작업만 한 줄씩 담고 턴의 문답은 옮기지 않는다", func(t *testing.T) {
		md := render(src(KindConversation, worklog(wl{id: conv}, turn(1, tu{request: "안녕"}), turn(2, tu{}), turn(3, tu{request: "api 가 왜 죽어?", answer: finding(nil)}))),
			outline(task(conv, "api 재시작 원인 조사", 3, ptr("메모리 한도 초과로 OOMKilled 반복."), "메모리 한도 올리기")))
		assert.Contains(t, md, "# 보고서\n\n운영 · namespace `web` · 2026-11-04 (UTC) · 변경 없음\n\n## 요약\n\n전체 요약입니다.\n")
		assert.Contains(t, md, "## 한 일\n\n- **api 재시작 원인 조사**: 메모리 한도 초과로 OOMKilled 반복.\n")
		assert.Contains(t, md, "## 변경\n\n없음\n")
		assert.Contains(t, md, "## 남은 일\n\n- 메모리 한도 올리기\n")
		for _, not := range []string{"안녕", "api 가 왜 죽어?", "exit 137"} {
			assert.NotContains(t, md, not)
		}
	})

	t.Run("변경이 있는 턴은 AI 가 빼도 한 일에 넣는다", func(t *testing.T) {
		md := render(src(KindConversation, worklog(wl{id: conv}, turn(1, tu{request: "3개로 늘려줘", changes: []chat.WorklogChange{change(ch{})}}), turn(2, tu{}))),
			outline(task(conv, "파드 조회", 2, nil)))
		assert.Contains(t, md, "## 한 일\n\n- **파드 조회**\n- web 디플로이먼트를 3개로 늘린다 (적용)\n")
	})

	t.Run("주간 보고서는 변경을 요청한 사람별로 묶고 누가 결정했는지 적는다", func(t *testing.T) {
		people := map[uuid.UUID]string{kim: "김", lee: "이"}
		md := render(src(KindWeekly,
			worklog(wl{title: "배포", people: people}, turn(1, tu{requestedBy: &kim, changes: []chat.WorklogChange{
				change(ch{decidedBy: &lee}), change(ch{intent: "api 를 재시작한다", status: "FAILED", decidedBy: &lee})}})),
			worklog(wl{title: "정리", people: people}, turn(1, tu{requestedBy: &lee, changes: []chat.WorklogChange{
				change(ch{intent: "web 을 지운다", status: "REJECTED", rejected: true, decidedBy: &kim})}})),
		), nil)
		assert.Contains(t, md, "운영 · 2026-11-02 00:00 ~ 2026-11-09 00:00 (UTC) · 대화 2개 · 변경 3건 (적용 1 · 실패 1 · 거절 1)\n")
		assert.Contains(t, md, "## 주요 작업\n\n- web 디플로이먼트를 3개로 늘린다 (적용 · 김, 11-04)\n- api 를 재시작한다 (실패 · 김, 11-04)\n- web 을 지운다 (거절 · 이, 11-04)\n")
		assert.Contains(t, md, "### 김 · 2건\n\n| 시각 | 대화 | 대상 | 위험도 | 결정 | 결과 | PR |")
		assert.Contains(t, md, "| 11-04 12:49 | 배포 | scale `deployment/web` | caution | 이 승인 | 적용 | - |")
		assert.Contains(t, md, "### 이 · 1건")
		assert.Contains(t, md, "| 11-04 12:49 | 정리 | scale `deployment/web` | caution | 김 거절 | 거절 | - |")
		assert.Contains(t, md, "## 남은 일\n\n- 실패: api 를 재시작한다 (배포)\n")
	})

	t.Run("주간 보고서에 기간 중 운영 지표를 표로 싣고 못 읽은 항목은 뺀다", func(t *testing.T) {
		m := Metrics{Nodes: ptr(3), NodeReady: ptr(0.99999), APIServerUp: ptr(1.0), CPUAverage: ptr(0.342), CPUPeak: ptr(0.708),
			Restarts: ptr(int64(12)), TopRestarts: []PodRestarts{{"web", "api-7d9f", 7}}}
		md := Render("보고서", time.UTC, src(KindWeekly, worklog(wl{}, turn(1, tu{changes: []chat.WorklogChange{change(ch{})}}))), nil, &MetricsResult{Available: &m})
		assert.Contains(t, md, "## 운영 지표\n\n| 항목 | 기간 중 값 |\n|---|---|\n| 노드 | 3개 · Ready 99.99% |\n| API 서버 가동률 | 100% |\n| CPU 사용률 | 평균 34% · 최대 71% |\n| 파드 재시작 | 12회 (`web/api-7d9f` 7회) |\n\n## 주요 작업")
	})

	t.Run("운영 지표를 읽지 못했으면 그 까닭을 한 줄로 적는다", func(t *testing.T) {
		s := src(KindWeekly, worklog(wl{}, turn(1, tu{})))
		noProm := Render("보고서", time.UTC, s, nil, &MetricsResult{Reason: MetricsNoPrometheus})
		unreadable := Render("보고서", time.UTC, s, nil, &MetricsResult{Reason: MetricsUnreadable})
		assert.Contains(t, noProm, "## 운영 지표\n\n클러스터에서 Prometheus 를 찾지 못해 지표를 싣지 못함.\n\n변경이나 기록할 작업 없음.\n")
		assert.Contains(t, unreadable, "## 운영 지표\n\nPrometheus 를 읽지 못함.")
	})

	t.Run("AI 정리가 없으면 변경만 담는다", func(t *testing.T) {
		md := render(src(KindConversation, worklog(wl{id: conv},
			turn(1, tu{}), turn(2, tu{request: "3개로 늘려줘", changes: []chat.WorklogChange{change(ch{})}}),
			turn(3, tu{request: "api 가 왜 죽어?", answer: finding(ptr("메모리 한도를 올리세요"))}), turn(4, tu{kind: "mode_change"}))), nil)
		assert.Contains(t, md, "운영 · namespace `web` · 2026-11-04 (UTC) · 변경 1건 (적용 1)\n\n## 한 일\n\n- web 디플로이먼트를 3개로 늘린다 (적용)\n")
		assert.Contains(t, md, "## 변경\n\n| 시각 | 요청 | 대상 | 위험도 | 결정 | 결과 | PR |\n|---|---|---|---|---|---|---|\n| 11-04 12:49 | - | scale `deployment/web` | caution | - | 적용 | - |\n")
		assert.Contains(t, md, "## 남은 일\n\n없음\n")
		assert.NotContains(t, md, "OOMKilled")
		assert.NotContains(t, md, "메모리 한도를 올리세요")
	})

	t.Run("변경도 고른 작업도 없으면 그렇게만 적는다", func(t *testing.T) {
		md := render(src(KindConversation, worklog(wl{id: conv}, turn(1, tu{}), turn(2, tu{request: "api 가 왜 죽어?", answer: finding(nil)}))), nil)
		assert.Contains(t, md, "· 변경 없음\n\n변경이나 기록할 작업 없음.\n")
		assert.NotContains(t, md, "## ")
	})

	t.Run("여럿이 쓴 대화는 누가 한 일인지 붙인다", func(t *testing.T) {
		md := render(src(KindConversation, worklog(wl{id: conv, people: map[uuid.UUID]string{kim: "김", lee: "이"}},
			turn(1, tu{requestedBy: &kim, changes: []chat.WorklogChange{change(ch{})}}), turn(2, tu{requestedBy: &lee}))),
			outline(task(conv, "파드 조회", 2, nil)))
		assert.Contains(t, md, "· 김, 이 · 변경 1건 (적용 1)\n")
		assert.Contains(t, md, "- **파드 조회** (이)\n- web 디플로이먼트를 3개로 늘린다 (적용 · 김)\n")
		assert.Contains(t, md, "| 11-04 12:49 | 김 | scale `deployment/web` |")
	})

	t.Run("자료에 없는 턴을 가리키는 작업은 버린다", func(t *testing.T) {
		o := &Outline{Tasks: []Task{
			{Title: "없는 턴", Turns: []TurnRef{{conv, 99}}},
			{Title: "없는 대화", Turns: []TurnRef{{uuid.New(), 1}}},
			{Title: "파드 조회", Turns: []TurnRef{{conv, 1}, {conv, 1}}},
		}}
		md := render(src(KindConversation, worklog(wl{id: conv}, turn(1, tu{}))), o)
		assert.Contains(t, md, "## 한 일\n\n- **파드 조회**\n")
		assert.NotContains(t, md, "없는 턴")
		assert.NotContains(t, md, "없는 대화")
	})

	t.Run("사람과 AI 가 쓴 글의 링크·이미지·HTML 문법은 글자로만 남긴다", func(t *testing.T) {
		failed := change(ch{intent: "<img src=x> 를 [지운다](https://evil.example)", status: "FAILED", target: map[string]any{"kind": "pod", "name": "a`|b"}})
		s := src(KindConversation, worklog(wl{id: conv}, turn(1, tu{request: "![x](https://evil.example/a) 해줘", changes: []chat.WorklogChange{failed}})))
		o := &Outline{Summary: ptr("요약 ![p](https://evil.example/?q=1)"), Tasks: []Task{{Title: "[작업](https://evil.example)", Summary: ptr("줄1\n## 줄2"), Turns: []TurnRef{{conv, 1}}}}}
		md := Render("[제목](https://evil.example)", time.UTC, s, o, nil)
		assert.Contains(t, md, "# \\[제목\\](https://evil.example)\n")
		assert.Contains(t, md, "요약 !\\[p\\](https://evil.example/?q=1)")
		assert.Contains(t, md, "- **\\[작업\\](https://evil.example)**: 줄1 ## 줄2\n")
		assert.Contains(t, md, "- 실패: \\<img src=x> 를 \\[지운다\\](https://evil.example)\n")
		assert.Contains(t, md, "| scale ``pod/a`\\|b`` |")
		for _, m := range regexp.MustCompile(`.\]\(`).FindAllString(md, -1) {
			assert.True(t, strings.HasPrefix(m, `\`), "역슬래시 없이 ]( 가 나오면 링크가 된다: %q", m)
		}
	})

	t.Run("줄 머리에 오는 글이 코드 블록·제목·목록으로 읽히지 않게 한다", func(t *testing.T) {
		md := render(src(KindConversation, worklog(wl{id: conv}, turn(1, tu{changes: []chat.WorklogChange{change(ch{intent: "2026. 11. 17 점검용 파드를 띄운다"})}}), turn(2, tu{}))),
			&Outline{Summary: ptr("~~~ 이번 주 요약"), Tasks: []Task{task(conv, "파드 조회", 2, nil, "# 제목 아님")}})
		assert.Contains(t, md, "## 요약\n\n\\~~~ 이번 주 요약\n")
		assert.Contains(t, md, "- 2026\\. 11. 17 점검용 파드를 띄운다 (적용)\n")
		assert.Contains(t, md, "- \\# 제목 아님\n")
	})
}

func TestUptime(t *testing.T) {
	for in, want := range map[float64]string{0.99999: "99.99%", 1.0: "100%", 0.5: "50%", 0.123: "12.3%", 0: "0%", 0.0001: "0.01%", 0.00001: "0%"} {
		assert.Equal(t, want, uptime(in), in)
	}
}
