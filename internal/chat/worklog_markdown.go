package chat

import (
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
)

// 작업 기록을 사람이 읽는 Markdown 으로 그린다 (Kotlin WorklogMarkdown). 글자 하나까지 Kotlin 과 같게 맞춘다.

const headlineLimit = 60 // 요청 첫 줄을 제목으로 쓸 때의 길이 (UTF-16 단위)

// RenderWorklog 는 Markdown 을 만든다. zoneReceived 가 false 면 브라우저 시간대를 받지 못해 UTC 로 그린 것이라
// 맨 위 안내 문구가 다르다.
func RenderWorklog(w Worklog, zone *time.Location, zoneReceived bool) string {
	names := make(map[uuid.UUID]string, len(w.People))
	for _, p := range w.People {
		names[p.ID] = p.Name
	}
	var b strings.Builder
	line := func(s string) { b.WriteString(s); b.WriteByte('\n') }

	c, env := w.Conversation, w.Environment
	changes := 0
	for _, t := range w.Turns {
		changes += len(t.Changes)
	}
	visibility := "개인(Private)"
	if c.Shared {
		visibility = "공유(Shared)"
	}
	line("# 작업내역 · " + strings.Join(lines(c.Title), " "))
	line("")
	line("- 대화: " + visibility + " · 만든 사람 " + name(names, c.OwnerID))
	line("- 클러스터: " + env.ClusterName + " · context " + code(env.Context) + " · namespace " + code(env.Namespace))
	line(fmt.Sprintf("- 턴 %d개 · 변경 %d개", len(w.Turns), changes))
	line("- 대화를 만든 시각: " + stamp(c.CreatedAt.Time, zone))
	line("- 내보낸 시각: " + stamp(w.ExportedAt.Time, zone))
	line("")
	if zoneReceived {
		line("> 시각은 내려받은 브라우저의 시간대(" + zone.String() + ", UTC" + w.UTCOffset + ") 기준입니다. 원본은 UTC 로 저장되며 .json 에는 UTC 그대로 들어 있습니다.")
	} else {
		line("> 브라우저 시간대를 받지 못해 UTC 기준으로 표시합니다. 원본도 UTC 로 저장되며 .json 에는 UTC 그대로 들어 있습니다.")
	}
	for _, t := range w.Turns {
		renderTurn(line, t, names, zone)
	}
	return b.String()
}

func renderTurn(line func(string), t WorklogTurn, names map[uuid.UUID]string, zone *time.Location) {
	line("")
	line("---")
	line("")
	if t.Kind == "mode_change" {
		line(fmt.Sprintf("## %d. 모드 변경 → %s", t.Seq, t.Mode))
		return
	}
	line(fmt.Sprintf("## %d. %s", t.Seq, headline(t.Request)))
	line("")
	by := "보낸 사람 기록 없음"
	if t.RequestedBy != nil {
		by = name(names, *t.RequestedBy)
	}
	line("요청: " + by + " · 상태 " + code(t.Status))
	line("")
	line("- 시작: " + stamp(t.StartedAt.Time, zone))
	if t.FinishedAt == nil {
		line("- 끝: 진행 중")
		line("- 소요: 진행 중")
	} else {
		line("- 끝: " + stamp(t.FinishedAt.Time, zone))
		line("- 소요: " + span(t.StartedAt.Time, t.FinishedAt.Time))
	}
	if t.Request != nil && !blank(*t.Request) {
		line("")
		for _, l := range lines(*t.Request) {
			line("> " + l)
		}
	}
	if len(t.Steps) > 0 {
		line("")
		line("### 실행한 명령")
		for _, s := range t.Steps {
			renderStep(line, s)
		}
	}
	if len(t.Changes) > 0 {
		line("")
		line("### 변경")
		for _, ch := range t.Changes {
			renderChange(line, ch, names, zone)
		}
	}
	if a := t.Answer; a != nil {
		line("")
		line("### 답")
		if a.Narration != nil && !blank(*a.Narration) {
			line("")
			line(*a.Narration)
		}
		if f := a.Finding; f != nil {
			line("")
			if f.Cause != nil {
				line("- 원인: " + *f.Cause)
			}
			if f.Evidence != nil {
				line("- 근거: " + *f.Evidence)
			}
			if f.Recommendation != nil {
				line("- 권장 조치: " + *f.Recommendation)
			}
		}
		if a.SuggestedNextAction != nil && !blank(*a.SuggestedNextAction) {
			line("")
			line("다음에 할 일: " + *a.SuggestedNextAction)
		}
	}
	if e := t.Error; e != nil {
		line("")
		line("### 오류")
		line("")
		var parts []string
		if e.Code != nil {
			parts = append(parts, code(*e.Code))
		}
		if e.Message != nil {
			parts = append(parts, *e.Message)
		}
		line(strings.Join(parts, " "))
	}
}

func renderStep(line func(string), s WorklogStep) {
	line("")
	access := "구분 없음"
	if s.Access != nil {
		switch *s.Access {
		case "read-only":
			access = "읽기 전용"
		case "mutating":
			access = "변경"
		}
	}
	label := "명령"
	if s.Label != nil {
		label = *s.Label
	}
	line("**" + label + "** · " + access)
	var body []string
	if s.Command != nil {
		body = append(body, "$ "+*s.Command)
	}
	if s.Output != nil {
		body = append(body, *s.Output)
	}
	if text := strings.Join(body, "\n"); text != "" {
		line("")
		fenced(line, text)
	}
}

func renderChange(line func(string), ch WorklogChange, names map[uuid.UUID]string, zone *time.Location) {
	line("")
	title := ch.Tool
	if ch.Intent != nil && !blank(*ch.Intent) {
		parts := lines(*ch.Intent)
		for i := range parts {
			parts[i] = trim(parts[i])
		}
		title = strings.Join(parts, " ")
	}
	line("#### " + title)
	line("")
	line("- 도구 " + code(ch.Tool) + " · 위험도 " + code(ch.Risk) + " · 상태 " + code(ch.Status))
	words := make([]string, len(ch.Command))
	for i, w := range ch.Command {
		words[i] = shellWord(display(w))
	}
	command := strings.Join(words, " ")
	if command != "" && !strings.Contains(command, "\n") {
		line("- 명령: " + code(command))
	}
	if st, ok := ch.DryRun["status"]; ok && st != nil {
		line("- 예행(dry-run): " + display(st))
	}
	if d := ch.Decision; d != nil {
		who := "알 수 없음"
		if d.By != nil {
			who = name(names, *d.By)
		}
		verdict := "거절"
		if d.Approved {
			verdict = "승인"
		}
		extra := ""
		if d.At != nil {
			extra = " · " + stamp(d.At.Time, zone) + " · 제안 후 " + span(ch.proposedAt, d.At.Time) + " 만에 결정"
		}
		line("- 결정: " + verdict + " · " + who + extra)
	}
	if r := ch.Result; r != nil {
		exit := "exit 없음"
		if v, ok := r["exit_code"]; ok && v != nil {
			exit = "exit " + display(v)
		}
		merge := ""
		if m, ok := r["merge_commit"].(string); ok {
			merge = " · merge " + code(m)
		}
		result := "실패"
		if r["success"] == true {
			result = "성공"
		}
		line("- 결과: " + result + " · " + exit + merge)
	}
	if ch.AppliedAt != nil {
		line("- 적용 시각: " + stamp(ch.AppliedAt.Time, zone))
	}
	if pr, ok := ch.PullRequest.(map[string]any); ok {
		if url, ok := pr["url"].(string); ok {
			line("- PR: " + url)
		}
	}
	if ch.FailureReason != nil {
		line("- 실패 이유: " + code(*ch.FailureReason))
	}
	if strings.Contains(command, "\n") {
		line("")
		fenced(line, command)
	}
	var output []string
	for _, k := range []string{"stdout", "stderr"} {
		if s, ok := ch.Result[k].(string); ok && !blank(s) {
			output = append(output, s)
		}
	}
	if len(output) > 0 {
		line("")
		fenced(line, strings.Join(output, "\n"))
	}
}

// fenced 는 코드 블록이다. 안에 ``` 가 있어도 깨지지 않게 가장 긴 백틱 줄보다 하나 더 길게 감싼다.
func fenced(line func(string), text string) {
	fence := strings.Repeat("`", max(3, longestBacktickRun(text)+1))
	line(fence)
	line(text)
	line(fence)
}

// Code 는 인라인 코드다. 같은 방법으로 백틱을 피한다 (Kotlin WorklogMarkdown.code). 보고서도 쓴다.
func Code(text string) string { return code(text) }

func code(text string) string {
	ticks := strings.Repeat("`", longestBacktickRun(text)+1)
	pad := ""
	if strings.HasPrefix(text, "`") || strings.HasSuffix(text, "`") {
		pad = " "
	}
	return ticks + pad + text + pad + ticks
}

var backticks = regexp.MustCompile("`+")

func longestBacktickRun(text string) int {
	n := 0
	for _, m := range backticks.FindAllString(text, -1) {
		n = max(n, len(m))
	}
	return n
}

// shellWord 는 셸에 그대로 붙여 넣을 수 있게 필요할 때만 작은따옴표로 감싼다.
func shellWord(word string) string {
	safe := word != ""
	for _, r := range word {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("-_./=:,@%+", r) {
			safe = false
			break
		}
	}
	if safe {
		return word
	}
	return "'" + strings.ReplaceAll(word, "'", `'\''`) + "'"
}

// headline 은 요청의 첫 줄(비지 않은)을 60자까지 자른 제목이다.
func headline(request *string) string {
	if request != nil {
		for _, l := range lines(*request) {
			if !blank(l) {
				l = trim(l)
				if utf16Len(l) <= headlineLimit {
					return l
				}
				return takeUTF16(l, headlineLimit) + "…"
			}
		}
	}
	return "(요청 없음)"
}

func takeUTF16(s string, n int) string {
	units := 0
	for i, r := range s {
		w := 1
		if r >= 0x10000 {
			w = 2
		}
		if units+w > n {
			return s[:i]
		}
		units += w
	}
	return s
}

func name(names map[uuid.UUID]string, id uuid.UUID) string {
	if n, ok := names[id]; ok {
		return n
	}
	return "알 수 없는 사용자"
}

// stamp 는 시각에 시간대와 오프셋을 붙인다. 서머타임이 있는 시간대는 시각마다 오프셋이 다르다.
func stamp(at time.Time, zone *time.Location) string {
	return at.In(zone).Format("2006-01-02 15:04:05") + " (" + zone.String() + ", UTC" + utcOffset(zone, at) + ")"
}

// span 은 걸린 시간이다. 시작이 끝보다 늦게 기록된 값은 0 으로 본다.
func span(from, to time.Time) string {
	seconds := int64(to.Sub(from) / time.Second)
	if to.Before(from) {
		seconds = 0
	}
	switch {
	case seconds < 1:
		return "1초 미만"
	case seconds < 60:
		return fmt.Sprintf("%d초", seconds)
	case seconds < 3600:
		return fmt.Sprintf("%d분 %d초", seconds/60, seconds%60)
	default:
		return fmt.Sprintf("%d시간 %d분", seconds/3600, seconds%3600/60)
	}
}

// lines 는 Kotlin String.lines() 다: \r\n, \n, \r 어느 것으로도 나눈다.
func lines(s string) []string {
	return strings.Split(strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n"), "\n")
}

func blank(s string) bool { return trim(s) == "" }

// trim 은 Kotlin trim() 처럼 앞뒤 공백 문자를 지운다.
func trim(s string) string { return strings.TrimFunc(s, unicode.IsSpace) }

// display 는 JSON 값을 Kotlin toString() 처럼 글자로 쓴다 (문자열은 따옴표 없이, 숫자는 받은 그대로).
func display(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case nil:
		return "null"
	default:
		return fmt.Sprint(t)
	}
}
