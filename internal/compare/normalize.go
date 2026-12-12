// Package compare 는 Kotlin 서버(kukie-server)와 Go 서버(kukie-api)에 같은 요청을 차례로 보내고 응답을 비교한다.
//
// 두 서버는 각자 빈 DB 를 쓴다. 서버가 만드는 id·시각·토큰은 매번 다르므로, 비교 전에 모양만 남긴다
// (Normalizer). 그 밖의 글자·숫자·칸은 모두 같아야 한다.
package compare

import (
	"regexp"
	"sort"
	"strconv"
	"strings"
)

var (
	uuidPattern = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)
	jwtPattern  = regexp.MustCompile(`eyJ[\w-]+\.[\w-]+\.[\w-]+`)
	// 시각은 모양(종류)만 남긴다. 순서가 중요하다: 긴 모양부터.
	timePatterns = []struct {
		re   *regexp.Regexp
		name string
	}{
		{regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d{1,9})?Z`), "<instant>"},
		{regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d{1,9})?[+-]\d{2}:\d{2}`), "<offset-datetime>"},
		{regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d{1,9})?`), "<datetime>"},
		{regexp.MustCompile(`\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}`), "<local-time>"},
		{regexp.MustCompile(`\d{4}-\d{2}-\d{2} \d{2}:\d{2}`), "<local-minute>"}, // 보고서 기간
		{regexp.MustCompile(`\b\d{2}-\d{2} \d{2}:\d{2}\b`), "<short-time>"},     // 보고서 변경 표
		{regexp.MustCompile(`\d{4}-\d{2}-\d{2}`), "<date>"},                     // 보고서 날짜
	}
	planCode = regexp.MustCompile(`ap-\d{6}-\d{4}`)
	ghToken  = regexp.MustCompile(`gh[su]_[0-9A-Za-z]+`)
	hexNonce = regexp.MustCompile(`\b[0-9a-f]{32}\b`)
	// 앱 넘겨주기 코드: 32바이트 base64url (패딩 없음). 문자열 전체가 그 모양일 때만 바꾼다
	handoffCode = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)
)

// Normalizer 는 한 서버의 응답에서 매번 달라지는 값을 모양으로 바꾼다. 서버마다 하나씩 쓴다.
// 서버가 만든 id 는 처음 나온 순서대로 <id1>, <id2> … 가 된다. 두 서버가 같은 순서로 만들면 같은 이름이 된다.
type Normalizer struct {
	names   map[string]string // 소문자 uuid → 이름
	next    int
	replace map[string]string
}

// NewNormalizer 를 만든다. fixed 는 두 서버에 똑같이 넣은 id(회원 등)와 그 이름이다.
func NewNormalizer(fixed map[string]string) *Normalizer {
	n := &Normalizer{names: map[string]string{}}
	for id, name := range fixed {
		n.names[id] = "<" + name + ">"
	}
	return n
}

func (n *Normalizer) id(u string) string {
	key := lower(u)
	if name, ok := n.names[key]; ok {
		return name
	}
	n.next++
	name := "<id" + strconv.Itoa(n.next) + ">"
	n.names[key] = name
	return name
}

func lower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 32
		}
	}
	return string(b)
}

// String 은 글자 안의 id·시각·토큰을 바꾼다.
func (n *Normalizer) String(s string) string {
	for from, to := range n.replace {
		s = strings.ReplaceAll(s, from, to)
	}
	s = jwtPattern.ReplaceAllString(s, "<jwt>")
	s = uuidPattern.ReplaceAllStringFunc(s, n.id)
	for _, p := range timePatterns {
		s = p.re.ReplaceAllString(s, p.name)
	}
	s = planCode.ReplaceAllString(s, "ap-<minute>")
	s = ghToken.ReplaceAllString(s, "<github-token>")
	s = hexNonce.ReplaceAllString(s, "<nonce>")
	s = handoffCode.ReplaceAllString(s, "<handoff-code>")
	return s
}

// Value 는 JSON 값(any) 전체를 바꾼다. 맵은 키 순서대로 돌아 id 이름이 늘 같은 순서로 붙게 한다.
func (n *Normalizer) Value(v any) any {
	switch t := v.(type) {
	case string:
		return n.String(t)
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		out := make(map[string]any, len(t))
		for _, k := range keys {
			out[k] = n.Value(t[k])
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i := range t {
			out[i] = n.Value(t[i])
		}
		return out
	default:
		return v
	}
}
