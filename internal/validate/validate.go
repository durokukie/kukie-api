// Package validate 는 Kotlin 요청 DTO 의 Bean Validation(@NotBlank, @Size, @Email …)을 같은 규칙·같은 문구로 본다.
//
// Kotlin(GlobalExceptionHandler)은 검증에 걸리면 400 BAD_REQUEST 와 함께 걸린 첫 칸의 Hibernate Validator 기본 문구
// ("must not be blank" 등, 서버 locale 이 영어라 영어)를 message 로 준다. 본문을 읽지 못한 것(깨진 JSON, 없는 enum,
// uuid 모양 틀림, 빠진 칸)은 기본 메시지("잘못된 요청입니다.")다. Huma 의 maxLength·format 태그는 뒤쪽으로 걸러
// 기본 메시지를 주므로, Bean Validation 에 해당하는 칸은 Huma 태그 대신 여기서 본다.
//
//	if err := validate.First(
//		validate.NotBlank(body.Name),
//		validate.Size(body.Name, 0, 50),
//	); err != nil { return nil, err }
package validate

import (
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"unicode/utf16"

	"github.com/durokukie/kukie-api/internal/apperr"
)

// Check 는 검사 하나의 결과다. 통과하면 "".
type Check string

// First 는 처음 걸린 검사를 400 BAD_REQUEST 로 준다. 모두 통과하면 nil.
// Kotlin 은 칸 순서대로 처음 걸린 것을 준다. 한 칸이 둘 이상에 걸리면 Hibernate 순서가 정해져 있지 않으니, 시나리오는 하나만 걸리게 짠다.
func First(checks ...Check) error {
	for _, c := range checks {
		if c != "" {
			return Fail(string(c))
		}
	}
	return nil
}

// Fail 은 그 문구의 400 BAD_REQUEST 다.
func Fail(message string) *apperr.Error {
	return apperr.New(http.StatusBadRequest, apperr.BadRequest.Code, message)
}

// NotBlank 는 @NotBlank 다. Java String.trim() 처럼 U+0020 이하만 공백으로 본다 (NBSP 는 공백이 아니다).
func NotBlank(s string) Check {
	if strings.TrimFunc(s, func(r rune) bool { return r <= ' ' }) == "" {
		return "must not be blank"
	}
	return ""
}

// Size 는 @Size(min, max) 다. 길이는 Kotlin String.length (UTF-16 단위)다.
func Size(s string, min, max int) Check {
	n := len(utf16.Encode([]rune(s)))
	if n < min || n > max {
		return Check(fmt.Sprintf("size must be between %d and %d", min, max))
	}
	return ""
}

// SizePtr 는 null 이면 통과한다 (Bean Validation 은 null 을 보지 않는다).
func SizePtr(s *string, min, max int) Check {
	if s == nil {
		return ""
	}
	return Size(*s, min, max)
}

// Matches 는 @Pattern(regexp, message) 다. 전체가 맞아야 한다 (Java Matcher.matches).
func Matches(s string, re *regexp.Regexp, message string) Check {
	if loc := re.FindStringIndex(s); loc == nil || loc[0] != 0 || loc[1] != len(s) {
		return Check(message)
	}
	return ""
}

// Positive 는 @Positive 다.
func Positive(n int64) Check {
	if n <= 0 {
		return "must be greater than 0"
	}
	return ""
}

// AssertTrue 는 @AssertTrue 다.
func AssertTrue(ok bool) Check {
	if !ok {
		return "must be true"
	}
	return ""
}

// Hibernate EmailValidator 와 같은 규칙. 빈 값은 통과한다 (@NotBlank 가 따로 본다).
var (
	emailLocalAtom   = `[a-z0-9!#$%&'*+/=?^_` + "`" + `{|}~\x{0080}-\x{FFFF}-]`
	emailLocalQuoted = `"(?:[a-z0-9!#$%&'*.(),<>\[\]:;  @+/=?^_` + "`" + `{|}~\x{0080}-\x{FFFF}-]|\\\\|\\")*"`
	emailLocal       = regexp.MustCompile(`(?i)^(?:` + emailLocalAtom + `+|` + emailLocalQuoted + `)(?:\.(?:` + emailLocalAtom + `+|` + emailLocalQuoted + `))*$`)
	// Hibernate DomainNameUtil: 라벨은 (글자 -*)* 글자+, 라벨 63자, 전체 255자
	domainChar  = `[a-z\x{0080}-\x{FFFF}0-9!#$%&'*+/=?^_` + "`" + `{|}~]`
	domainLabel = `(?:` + domainChar + `-*)*` + domainChar + `+`
	emailDomain = regexp.MustCompile(`(?i)^` + domainLabel + `(?:\.` + domainLabel + `)*$`)
	emailIP     = regexp.MustCompile(`(?i)^\[(?:[0-9.]+|IPv6:[0-9a-f:.]+)\]$`)
)

// Email 은 @Email 이다.
func Email(s string) Check {
	if s == "" {
		return ""
	}
	at := strings.LastIndex(s, "@")
	if at <= 0 || at == len(s)-1 {
		return "must be a well-formed email address"
	}
	local, domain := s[:at], s[at+1:]
	if len(local) > 64 || !emailLocal.MatchString(local) || len(domain) > 255 {
		return "must be a well-formed email address"
	}
	if emailIP.MatchString(domain) {
		return ""
	}
	if !emailDomain.MatchString(domain) {
		return "must be a well-formed email address"
	}
	for _, label := range strings.Split(domain, ".") {
		if len(label) > 63 {
			return "must be a well-formed email address"
		}
	}
	return ""
}
