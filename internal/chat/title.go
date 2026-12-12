package chat

import (
	"strings"
	"unicode/utf8"
)

// 첫 메시지로 대화 제목 짓기 (Kotlin FirstMessageTitle).

const titleLimit = 30 // 글자(code point) 수

// titleQuotes 는 모델이 제목을 감싸 보내는 따옴표들이다.
const titleQuotes = "\"'“”‘’`"

// normalize 는 공백 덩어리를 빈칸 하나로 줄이고 앞뒤 공백을 없앤다.
func normalize(text string) string { return strings.Join(strings.Fields(text), " ") }

// titleable 은 제목이 될 만한 메시지인지 본다. 비었거나 /mode 명령이면 안 된다.
func titleable(text string) bool {
	n := normalize(text)
	return n != "" && !strings.HasPrefix(n, "/mode")
}

// firstMessageTitle 은 첫 메시지의 앞 30글자다.
func firstMessageTitle(text string) string {
	return strings.TrimSpace(takeRunes(normalize(text), titleLimit))
}

// suggestedTitle 은 모델이 지은 제목을 한 줄로 다듬는다. 따옴표만 감싼 것은 벗긴다.
// 비거나 기본 제목이면 "" (첫 메시지로 짓는다).
func suggestedTitle(title *string) string {
	if title == nil {
		return ""
	}
	n := strings.TrimSpace(strings.Trim(normalize(*title), titleQuotes))
	if n == "" || n == DefaultTitle {
		return ""
	}
	return strings.TrimSpace(takeRunes(n, titleLimit))
}

func takeRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	i := 0
	for pos := range s {
		if i == n {
			return s[:pos]
		}
		i++
	}
	return s
}
