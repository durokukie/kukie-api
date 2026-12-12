package report

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"

	"github.com/durokukie/kukie-api/internal/chat"
)

// 보고서 Markdown (Kotlin ReportMarkdown). 글자 하나까지 Kotlin 과 같게 맞춘다.

const (
	unknownUser = "알 수 없는 사용자"
	none        = "없음"
	blockMarker = "#>-+*=~_`"
)

var (
	markup         = regexp.MustCompile(`[\\\[\]<]`)
	pullRequestURL = regexp.MustCompile(`^https://[^\s()<>|]+$`)
	numbered       = regexp.MustCompile(`^\d{1,9}[.)]`)
	verbs          = map[string]string{"apply_manifest": "apply", "scale_resource": "scale", "rollout_restart": "restart", "delete_resource": "delete", "propose_git_change": "PR"}
	resultLabels   = map[string]string{"APPLIED": "적용", "EFFECT_VERIFIED": "적용", "FAILED": "실패", "REJECTED": "거절", "WAITING_APPROVAL": "승인 대기", "DRAFT": "진행 중", "APPROVED": "진행 중", "EXECUTING": "진행 중", "EXPIRED": "만료", "STALE": "무효", "UNKNOWN": "확인 필요"}
	openStatuses   = map[string]bool{"FAILED": true, "UNKNOWN": true, "WAITING_APPROVAL": true, "DRAFT": true, "APPROVED": true, "EXECUTING": true}
)

// ResultLabel 은 보고서와 AI 자료에 적는 변경의 결과다 (Kotlin PlanStatus.resultLabel).
func ResultLabel(status string) string { return resultLabels[status] }

type entry struct {
	worklog *chat.Worklog
	turn    *chat.WorklogTurn
}

func (e entry) ref() TurnRef { return TurnRef{e.worklog.Conversation.ID, e.turn.Seq} }

type row struct {
	entry  entry
	change chat.WorklogChange
}

type renderCtx struct {
	src        Source
	zone       *time.Location
	names      map[uuid.UUID]string
	weekly     bool
	requesters []uuid.UUID
}

func (c *renderCtx) name(id *uuid.UUID) string {
	if id == nil {
		return "-"
	}
	if n, ok := c.names[*id]; ok {
		return plain(n)
	}
	return unknownUser
}

func (c *renderCtx) day(at time.Time) string   { return at.In(c.zone).Format("2006-01-02") }
func (c *renderCtx) short(at time.Time) string { return at.In(c.zone).Format("01-02 15:04") }
func (c *renderCtx) full(at time.Time) string  { return at.In(c.zone).Format("2006-01-02 15:04") }

// who 는 주간 보고서면 누가 언제 했는지, 대화 보고서는 여럿이 쓴 대화일 때만 누가 했는지다. 없으면 "".
func (c *renderCtx) who(entries []entry) string {
	var people []string
	seen := map[uuid.UUID]bool{}
	for _, e := range entries {
		if id := e.turn.RequestedBy; id != nil && !seen[*id] {
			seen[*id] = true
			people = append(people, c.name(id))
		}
	}
	joined := strings.Join(people, ", ")
	if !c.weekly {
		if len(c.requesters) > 1 && joined != "" {
			return joined
		}
		return ""
	}
	var parts []string
	if joined != "" {
		parts = append(parts, joined)
	}
	if len(entries) > 0 {
		first := entries[0].turn.StartedAt.Time
		for _, e := range entries[1:] {
			if e.turn.StartedAt.Before(first) {
				first = e.turn.StartedAt.Time
			}
		}
		parts = append(parts, first.In(c.zone).Format("01-02"))
	}
	return strings.Join(parts, ", ")
}

// Render 는 보고서 본문이다. outline 이 없으면 한 일에는 변경만 적는다. metrics 는 주간 보고서에만 준다.
func Render(title string, zone *time.Location, src Source, outline *Outline, metrics *MetricsResult) string {
	var entries []entry
	names := map[uuid.UUID]string{}
	for i := range src.Conversations {
		w := &src.Conversations[i]
		for j := range w.Turns {
			if w.Turns[j].Kind == "chat" {
				entries = append(entries, entry{w, &w.Turns[j]})
			}
		}
		for _, p := range w.People {
			names[p.ID] = p.Name
		}
	}
	c := &renderCtx{src: src, zone: zone, names: names, weekly: src.Kind == KindWeekly}
	seen := map[uuid.UUID]bool{}
	for _, e := range entries {
		if id := e.turn.RequestedBy; id != nil && !seen[*id] {
			seen[*id] = true
			c.requesters = append(c.requesters, *id)
		}
	}
	var rows []row
	for _, e := range entries {
		for _, ch := range e.turn.Changes {
			rows = append(rows, row{e, ch})
		}
	}
	work := c.work(outline, entries)

	var b strings.Builder
	line := func(s string) { b.WriteString(s); b.WriteByte('\n') }
	line("# " + plain(title))
	line("")
	line(c.lead(entries, rows))
	if outline != nil && outline.Summary != nil {
		if s := paragraph(*outline.Summary); s != "" {
			line("")
			line("## 요약")
			line("")
			line(s)
		}
	}
	if metrics != nil {
		renderMetrics(line, *metrics)
	}
	if len(work) == 0 && len(rows) == 0 {
		line("")
		line("변경이나 기록할 작업 없음.")
		return b.String()
	}
	heading := "한 일"
	if c.weekly {
		heading = "주요 작업"
	}
	section(line, heading, work)
	c.changes(line, rows)
	section(line, "남은 일", c.followUps(rows, outline))
	return b.String()
}

func (c *renderCtx) lead(entries []entry, rows []row) string {
	parts := []string{paragraph(c.src.ClusterName)}
	if c.weekly {
		start, end := "-", "-"
		if c.src.PeriodStart != nil {
			start = c.full(*c.src.PeriodStart)
		}
		if c.src.PeriodEnd != nil {
			end = c.full(*c.src.PeriodEnd)
		}
		parts = append(parts, start+" ~ "+end+" ("+c.zone.String()+")", fmt.Sprintf("대화 %d개", len(c.src.Conversations)))
	} else {
		if len(c.src.Conversations) > 0 {
			parts = append(parts, "namespace "+chat.Code(c.src.Conversations[0].Environment.Namespace))
		}
		if d := c.days(entries); d != "" {
			parts = append(parts, d+" ("+c.zone.String()+")")
		}
		names := make([]string, len(c.requesters))
		for i := range c.requesters {
			names[i] = c.name(&c.requesters[i])
		}
		if j := strings.Join(names, ", "); j != "" {
			parts = append(parts, j)
		}
	}
	parts = append(parts, count(rows))
	return strings.Join(parts, " · ")
}

func (c *renderCtx) days(entries []entry) string {
	if len(entries) == 0 {
		return ""
	}
	first, last := entries[0].turn.StartedAt.Time, time.Time{}
	for _, e := range entries {
		if e.turn.StartedAt.Before(first) {
			first = e.turn.StartedAt.Time
		}
		end := e.turn.StartedAt.Time
		if e.turn.FinishedAt != nil {
			end = e.turn.FinishedAt.Time
		}
		if end.After(last) {
			last = end
		}
	}
	f, l := c.day(first), c.day(last)
	if f == l {
		return f
	}
	return f + " ~ " + l
}

func count(rows []row) string {
	if len(rows) == 0 {
		return "변경 " + none
	}
	var order []string
	counts := map[string]int{}
	for _, r := range rows {
		label := ResultLabel(r.change.Status)
		if counts[label] == 0 {
			order = append(order, label)
		}
		counts[label]++
	}
	parts := make([]string, len(order))
	for i, label := range order {
		parts[i] = fmt.Sprintf("%s %d", label, counts[label])
	}
	return fmt.Sprintf("변경 %d건 (%s)", len(rows), strings.Join(parts, " · "))
}

// work 는 한 일이다. AI 가 뺀 변경도 한 줄씩 넣고, 한 턴은 처음 고른 작업 하나에만 둔다.
func (c *renderCtx) work(outline *Outline, entries []entry) []string {
	byRef := map[TurnRef]entry{}
	for _, e := range entries {
		byRef[e.ref()] = e
	}
	covered := map[TurnRef]bool{}
	var out []string
	if outline != nil {
		for _, task := range outline.Tasks {
			var picked []entry
			for _, ref := range task.Turns {
				if covered[ref] {
					continue
				}
				covered[ref] = true
				if e, ok := byRef[ref]; ok {
					picked = append(picked, e)
				}
			}
			if len(picked) == 0 {
				continue
			}
			summary := ""
			if task.Summary != nil {
				if s := plain(*task.Summary); s != "" {
					summary = ": " + s
				}
			}
			out = append(out, "**"+plain(task.Title)+"**"+summary+tail(c.who(picked)))
		}
	}
	for _, e := range entries {
		if covered[e.ref()] {
			continue
		}
		for _, ch := range e.turn.Changes {
			out = append(out, label(ch)+tail(ResultLabel(ch.Status), c.who([]entry{e})))
		}
	}
	return out
}

func renderMetrics(line func(string), m MetricsResult) {
	line("")
	line("## 운영 지표")
	line("")
	switch {
	case m.Available != nil:
		rows := metricRows(*m.Available)
		if len(rows) == 0 {
			line("Prometheus 에 노드·파드 지표가 없음. kube-state-metrics 와 node-exporter 가 있어야 함.")
			return
		}
		line("| 항목 | 기간 중 값 |")
		line("|---|---|")
		for _, r := range rows {
			line("| " + r[0] + " | " + cell(r[1]) + " |")
		}
	case m.Reason == MetricsNoPrometheus:
		line("클러스터에서 Prometheus 를 찾지 못해 지표를 싣지 못함.")
	default:
		line("Prometheus 를 읽지 못함. 권한(services/proxy)이나 연결을 확인해야 함.")
	}
}

func metricRows(m Metrics) [][2]string {
	var out [][2]string
	var nodes []string
	if m.Nodes != nil {
		nodes = append(nodes, fmt.Sprintf("%d개", *m.Nodes))
	}
	if m.NodeReady != nil {
		nodes = append(nodes, "Ready "+uptime(*m.NodeReady))
	}
	if len(nodes) > 0 {
		out = append(out, [2]string{"노드", strings.Join(nodes, " · ")})
	}
	if m.APIServerUp != nil {
		out = append(out, [2]string{"API 서버 가동률", uptime(*m.APIServerUp)})
	}
	if m.WorkloadsAvailable != nil {
		out = append(out, [2]string{"디플로이먼트 가용률", uptime(*m.WorkloadsAvailable)})
	}
	if u := usage(m.CPUAverage, m.CPUPeak); u != "" {
		out = append(out, [2]string{"CPU 사용률", u})
	}
	if u := usage(m.MemoryAverage, m.MemoryPeak); u != "" {
		out = append(out, [2]string{"메모리 사용률", u})
	}
	if m.Restarts != nil {
		total := *m.Restarts
		tops := make([]string, len(m.TopRestarts))
		for i, t := range m.TopRestarts {
			tops[i] = fmt.Sprintf("%s %d회", chat.Code(oneLine(t.Namespace)+"/"+oneLine(t.Pod)), t.Count)
		}
		value := fmt.Sprintf("%d회", total)
		if top := strings.Join(tops, ", "); total > 0 && top != "" {
			value = fmt.Sprintf("%d회 (%s)", total, top)
		}
		out = append(out, [2]string{"파드 재시작", value})
	}
	return out
}

// uptime 은 99.99% 가 100% 로 보이지 않게 소수 둘째 자리에서 버린다 (Kotlin BigDecimal.valueOf(ratio) … RoundingMode.DOWN).
func uptime(ratio float64) string {
	s := strconv.FormatFloat(ratio, 'f', -1, 64) // Java Double.toString 과 같은 가장 짧은 표기
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	intPart, frac, _ := strings.Cut(s, ".")
	frac += "0000"
	intPart = strings.TrimLeft(intPart+frac[:2], "0") // 소수점을 두 칸 옮긴다
	if intPart == "" {
		intPart = "0"
	}
	dec := strings.TrimRight(frac[2:4], "0") // 둘째 자리까지 남기고 버린다
	out := intPart
	if dec != "" {
		out += "." + dec
	}
	if neg && out != "0" {
		out = "-" + out
	}
	return out + "%"
}

func usage(average, peak *float64) string {
	var parts []string
	if average != nil {
		parts = append(parts, fmt.Sprintf("평균 %d%%", roundToInt(*average*100)))
	}
	if peak != nil {
		parts = append(parts, fmt.Sprintf("최대 %d%%", roundToInt(*peak*100)))
	}
	return strings.Join(parts, " · ")
}

// roundToInt 는 Kotlin roundToInt (Math.round: .5 는 위로) 다.
func roundToInt(x float64) int { return int(math.Floor(x + 0.5)) }

func tail(parts ...string) string {
	var kept []string
	for _, p := range parts {
		if p != "" {
			kept = append(kept, p)
		}
	}
	if len(kept) == 0 {
		return ""
	}
	return " (" + strings.Join(kept, " · ") + ")"
}

func section(line func(string), title string, lines []string) {
	line("")
	line("## " + title)
	line("")
	if len(lines) == 0 {
		line(none)
		return
	}
	for _, l := range lines {
		line("- " + l)
	}
}

func (c *renderCtx) changes(line func(string), rows []row) {
	if !c.weekly {
		line("")
		line("## 변경")
		line("")
		if len(rows) == 0 {
			line(none)
		} else {
			c.table(line, rows)
		}
		return
	}
	line("")
	line("## 팀원별 변경")
	if len(rows) == 0 {
		line("")
		line(none)
		return
	}
	// 요청한 사람별로 묶는다 (처음 나온 순서), 이름 순, 요청자 기록 없는 것은 맨 뒤
	type group struct {
		requester *uuid.UUID
		rows      []row
	}
	var groups []*group
	index := map[string]*group{}
	for _, r := range rows {
		key := ""
		if r.entry.turn.RequestedBy != nil {
			key = r.entry.turn.RequestedBy.String()
		}
		g, ok := index[key]
		if !ok {
			g = &group{requester: r.entry.turn.RequestedBy}
			index[key] = g
			groups = append(groups, g)
		}
		g.rows = append(g.rows, r)
	}
	sort.SliceStable(groups, func(i, j int) bool {
		ni, nj := groups[i].requester == nil, groups[j].requester == nil
		if ni != nj {
			return !ni
		}
		return c.name(groups[i].requester) < c.name(groups[j].requester)
	})
	for _, g := range groups {
		who := "요청자 기록 없음"
		if g.requester != nil {
			who = c.name(g.requester)
		}
		line("")
		line(fmt.Sprintf("### %s · %d건", who, len(g.rows)))
		line("")
		c.table(line, g.rows)
	}
}

// table 은 변경 표다. 주간 보고서는 사람별로 묶으므로 요청 칸 대신 대화 칸을 둔다.
func (c *renderCtx) table(line func(string), rows []row) {
	extra := "요청"
	if c.weekly {
		extra = "대화"
	}
	line("| 시각 | " + extra + " | 대상 | 위험도 | 결정 | 결과 | PR |")
	line("|---|---|---|---|---|---|---|")
	for _, r := range rows {
		ch := r.change
		at := ch.ProposedAt()
		switch {
		case ch.AppliedAt != nil:
			at = ch.AppliedAt.Time
		case ch.Decision != nil && ch.Decision.At != nil:
			at = ch.Decision.At.Time
		case at.IsZero():
			at = r.entry.turn.StartedAt.Time
		}
		where := c.name(r.entry.turn.RequestedBy)
		if c.weekly {
			where = plain(r.entry.worklog.Conversation.Title)
		}
		decision := "-"
		if ch.Decision != nil {
			verdict := "거절"
			if ch.Decision.Approved {
				verdict = "승인"
			}
			decision = c.name(ch.Decision.By) + " " + verdict
		}
		cells := []string{c.short(at), where, subject(ch), plain(ch.Risk), decision, ResultLabel(ch.Status), pullRequest(ch)}
		for i := range cells {
			cells[i] = cell(cells[i])
		}
		line("| " + strings.Join(cells, " | ") + " |")
	}
}

func (c *renderCtx) followUps(rows []row, outline *Outline) []string {
	var out []string
	for _, r := range rows {
		if !openStatuses[r.change.Status] {
			continue
		}
		reason := ""
		if r.change.FailureReason != nil {
			reason = " " + chat.Code(*r.change.FailureReason)
		}
		where := ""
		if c.weekly {
			where = tail(plain(r.entry.worklog.Conversation.Title))
		}
		out = append(out, ResultLabel(r.change.Status)+": "+label(r.change)+reason+where)
	}
	if outline != nil {
		for _, task := range outline.Tasks {
			for _, f := range task.FollowUps {
				if p := paragraph(f); p != "" {
					out = append(out, p)
				}
			}
		}
	}
	return out
}

func label(ch chat.WorklogChange) string {
	if ch.Intent != nil {
		if p := paragraph(*ch.Intent); p != "" {
			return p
		}
	}
	return subject(ch)
}

// subject 는 무엇을 건드렸는지다. 계획에 리소스가 없으면 도구 이름만 적는다.
func subject(ch chat.WorklogChange) string {
	target, _ := ch.Target.(map[string]any)
	var resources []map[string]any
	if list, ok := target["resources"].([]any); ok {
		for _, item := range list {
			if m, ok := item.(map[string]any); ok {
				resources = append(resources, m)
			}
		}
	}
	if len(resources) == 0 && target != nil {
		resources = []map[string]any{target}
	}
	var named []string
	for _, res := range resources {
		name, _ := res["name"].(string)
		name = oneLine(name)
		if name == "" {
			continue
		}
		if kind, ok := res["kind"].(string); ok {
			named = append(named, oneLine(kind)+"/"+name)
		} else {
			named = append(named, name)
		}
	}
	verb := ch.Tool
	if v, ok := verbs[ch.Tool]; ok {
		verb = v
	}
	verb = plain(verb)
	if len(named) == 0 {
		return verb
	}
	out := verb + " " + chat.Code(named[0])
	if len(named) > 1 {
		out += fmt.Sprintf(" 외 %d개", len(named)-1)
	}
	return out
}

func pullRequest(ch chat.WorklogChange) string {
	pr, ok := ch.PullRequest.(map[string]any)
	if !ok {
		return "-"
	}
	url, _ := pr["url"].(string)
	if !pullRequestURL.MatchString(url) {
		return "-"
	}
	number := "PR"
	switch n := pr["number"].(type) {
	case json.Number:
		if i, err := n.Int64(); err == nil {
			number = strconv.FormatInt(i, 10)
		} else if f, err := n.Float64(); err == nil {
			number = strconv.FormatInt(int64(f), 10)
		}
	case float64:
		number = strconv.FormatInt(int64(n), 10)
	}
	return "[#" + number + "](" + url + ")"
}

// kotlinTrim 은 Kotlin String.trim() (Char.isWhitespace) 이다.
func kotlinTrim(s string) string {
	return strings.TrimFunc(s, func(r rune) bool { return unicode.IsSpace(r) || (r >= 0x1C && r <= 0x1F) })
}

// oneLine 은 줄마다 앞뒤 공백을 지우고 빈칸으로 잇는다 (Kotlin lines().joinToString(" ") { it.trim() }.trim()).
func oneLine(text string) string {
	parts := strings.Split(strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n"), "\n")
	for i := range parts {
		parts[i] = kotlinTrim(parts[i])
	}
	return kotlinTrim(strings.Join(parts, " "))
}

// plain 은 사람·AI 가 쓴 글이 링크·이미지·HTML 로 읽히지 않게 한다.
func plain(text string) string {
	return markup.ReplaceAllStringFunc(oneLine(text), func(m string) string { return `\` + m })
}

// paragraph 는 줄 머리에 오는 글이 제목·목록·코드 블록으로 읽히지 않게 한다.
func paragraph(text string) string {
	line := plain(text)
	if loc := numbered.FindStringIndex(line); loc != nil {
		last := loc[1] - 1
		return line[:last] + `\` + line[last:]
	}
	if line != "" && strings.ContainsRune(blockMarker, []rune(line)[0]) {
		return `\` + line
	}
	return line
}

func cell(text string) string { return strings.ReplaceAll(text, "|", `\|`) }
