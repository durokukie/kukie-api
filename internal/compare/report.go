package compare

import (
	"fmt"
	"strings"
)

// Report 는 결과를 Markdown 으로 쓴다: 맨 위 요약, 단계 표, 다른 곳 자세히.
func Report(results []Result) string {
	var b strings.Builder
	same, known, failed := 0, 0, 0
	for _, r := range results {
		switch {
		case r.Step.Hook != nil:
		case r.Failed():
			failed++
		case len(r.Differences) > 0:
			known++
		default:
			same++
		}
	}
	fmt.Fprintf(&b, "## Kotlin ↔ Go 응답 비교\n\n같음 %d · 알고 받아들인 차이 %d · **다름 %d**\n\n", same, known, failed)
	b.WriteString("| # | 단계 | Kotlin | Go | 결과 |\n| -- | -- | -- | -- | -- |\n")
	for i, r := range results {
		if r.Step.Hook != nil {
			mark := "준비"
			if r.KotlinErr != nil || r.GoErr != nil {
				mark = "❌ 준비 실패"
			}
			fmt.Fprintf(&b, "| %d | %s | | | %s |\n", i+1, r.Step.Name, mark)
			continue
		}
		mark := "✅"
		switch {
		case r.Failed():
			mark = "❌"
		case len(r.Differences) > 0:
			mark = "⚠️ " + r.Step.Known
		}
		if r.Step.Inspect != nil {
			fmt.Fprintf(&b, "| %d | %s | | | %s |\n", i+1, r.Step.Name, mark)
			continue
		}
		fmt.Fprintf(&b, "| %d | %s `%s %s` | %d | %d | %s |\n", i+1, r.Step.Name, r.Step.Method, r.Step.Path, r.Kotlin.Status, r.Go.Status, mark)
	}
	for i, r := range results {
		if len(r.Differences) == 0 && r.KotlinErr == nil && r.GoErr == nil {
			continue
		}
		fmt.Fprintf(&b, "\n### %d. %s\n\n", i+1, r.Step.Name)
		if r.KotlinErr != nil {
			fmt.Fprintf(&b, "- Kotlin 오류: %v\n", r.KotlinErr)
		}
		if r.GoErr != nil {
			fmt.Fprintf(&b, "- Go 오류: %v\n", r.GoErr)
		}
		for _, d := range r.Differences {
			fmt.Fprintf(&b, "- `%s`\n", strings.ReplaceAll(d, "`", "'"))
		}
	}
	return b.String()
}
