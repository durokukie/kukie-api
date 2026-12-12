// Package secretmask 는 글을 밖(AI 등)으로 보내기 전에 비밀처럼 보이는 값을 *** 로 바꾼다 (Kotlin HostingSecretMask).
// 모두 잡지는 못한다. 그래서 명령 출력 같은 본문은 아예 보내지 않는다.
package secretmask

import "regexp"

const mask = "***"

var (
	privateKey = regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?(?:-----END [A-Z ]*PRIVATE KEY-----|$)`)
	// 이름이 이 낱말로 끝나는 값만 가린다. KeyError: 'DATABASE_URL' 처럼 원인을 알려 주는 줄은 남긴다
	assignment = regexp.MustCompile(`(?i)(\b[A-Za-z0-9_.-]*(?:key|token|secret|password|passwd|pwd|credentials?|auth)["']?\s*[=:]\s*)("[^"]*"|'[^']*'|\S+)`)
	authHeader = regexp.MustCompile(`(?i)(\b(?:proxy-)?authorization["']?\s*[=:]\s*["']?(?:[A-Za-z-]+\s+)?)[^\s"']+`)
	bearer     = regexp.MustCompile(`(?i)(bearer\s+)\S+`)
	// Kotlin 은 앞보기(?=…)로 "숫자나 +/= 가 섞인 값만"을 고른다. Go(RE2)에는 앞보기가 없어 찾은 뒤 따로 본다.
	basic        = regexp.MustCompile(`(?i)(\bbasic\s+)([A-Za-z0-9+/]{8,}={0,2})`)
	base64Hint   = regexp.MustCompile(`[0-9+/=]`)
	urlUserinfo  = regexp.MustCompile(`(://)[^/\s:@]+:[^/\s@]+@`)
	tokenFormats = []*regexp.Regexp{
		regexp.MustCompile(`sk-[A-Za-z0-9_-]{16,}`),
		regexp.MustCompile(`gh[pousr]_[A-Za-z0-9]{20,}`),
		regexp.MustCompile(`github_pat_[A-Za-z0-9_]{20,}`),
		regexp.MustCompile(`AKIA[0-9A-Z]{16}`),
		regexp.MustCompile(`xox[abprs]-[A-Za-z0-9-]{10,}`),
		regexp.MustCompile(`eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`),
	}
)

// Mask 는 키·토큰처럼 보이는 값과 주소의 비밀번호를 가린다.
func Mask(text string) string {
	s := privateKey.ReplaceAllLiteralString(text, mask)
	s = assignment.ReplaceAllString(s, "${1}"+mask)
	s = authHeader.ReplaceAllString(s, "${1}"+mask)
	s = bearer.ReplaceAllString(s, "${1}"+mask)
	// "basic setup" 같은 문장은 남기도록 숫자나 +/= 가 섞인 base64 만 가린다
	s = basic.ReplaceAllStringFunc(s, func(m string) string {
		g := basic.FindStringSubmatch(m)
		if !base64Hint.MatchString(g[2]) {
			return m
		}
		return g[1] + mask
	})
	s = urlUserinfo.ReplaceAllString(s, "${1}"+mask+":"+mask+"@")
	for _, t := range tokenFormats {
		s = t.ReplaceAllLiteralString(s, mask)
	}
	return s
}
