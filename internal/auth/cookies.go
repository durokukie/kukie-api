package auth

import (
	"net/http"
	"strings"
	"time"
)

// 쿠키 이름. 에이전트(agent 레포 auth.py)도 같은 이름을 읽으므로 바꾸면 함께 바꾼다.
const (
	accessCookieBase  = "kukie_access"
	refreshCookieBase = "kukie_refresh"
	hostPrefix        = "__Host-"
)

// Cookies 는 토큰 쿠키를 굽고·지우고·읽는 유일한 자리다 (Kotlin AuthCookies).
type Cookies struct {
	secure     bool
	accessTTL  time.Duration
	refreshTTL time.Duration
}

// NewCookies 를 만든다. secure 가 false(로컬 http)면 Secure 와 __Host- 접두사를 붙이지 않는다.
// 브라우저는 Secure 가 없는 __Host- 쿠키를 거부하기 때문이다.
func NewCookies(secure bool, accessTTL, refreshTTL time.Duration) *Cookies {
	return &Cookies{secure: secure, accessTTL: accessTTL, refreshTTL: refreshTTL}
}

// AccessName 은 브라우저에 굽고 읽는 액세스 쿠키 이름이다 (https 면 __Host-kukie_access).
func (c *Cookies) AccessName() string { return c.name(accessCookieBase) }

// RefreshName 은 리프레시 쿠키 이름이다.
func (c *Cookies) RefreshName() string { return c.name(refreshCookieBase) }

func (c *Cookies) name(base string) string {
	if c.secure {
		// __Host- 를 붙이면 형제 서브도메인이 Domain= 쿠키로 덮어쓰지 못한다
		return hostPrefix + base
	}
	return base
}

// Issue 는 로그인·재발급 응답에 붙일 Set-Cookie 들이다.
func (c *Cookies) Issue(access, refresh string) []http.Cookie {
	return append([]http.Cookie{
		c.cookie(c.AccessName(), access, c.accessTTL),
		c.cookie(c.RefreshName(), refresh, c.refreshTTL),
	}, c.clearLegacy()...)
}

// Clear 는 브라우저가 쿠키를 지우게 한다. 같은 이름·경로로 Max-Age=0 을 보낸다.
// 속성이 다르면 브라우저는 다른 쿠키로 보고 지우지 않는다.
func (c *Cookies) Clear() []http.Cookie {
	return append([]http.Cookie{
		c.cookie(c.AccessName(), "", 0),
		c.cookie(c.RefreshName(), "", 0),
	}, c.clearLegacy()...)
}

// clearLegacy 는 __Host- 이전에 구운 접두사 없는 쿠키를 지운다. 그 쿠키는 읽지 않으니 남지 않게 한다.
func (c *Cookies) clearLegacy() []http.Cookie {
	if !c.secure {
		return nil
	}
	return []http.Cookie{c.cookie(accessCookieBase, "", 0), c.cookie(refreshCookieBase, "", 0)}
}

// cookie 는 Spring ResponseCookie 와 같은 속성이다: HttpOnly, SameSite=Lax, Path=/, Domain 없음.
// __Host- 쿠키는 Secure·Path=/·Domain 없음이어야 브라우저가 받는다.
func (c *Cookies) cookie(name, value string, maxAge time.Duration) http.Cookie {
	ck := http.Cookie{
		Name:     name,
		Value:    value,
		Path:     "/",
		HttpOnly: true,
		Secure:   c.secure,
		SameSite: http.SameSiteLaxMode,
	}
	if maxAge > 0 {
		ck.MaxAge = int(maxAge.Seconds())
		ck.Expires = time.Now().Add(maxAge).UTC()
	} else {
		ck.MaxAge = -1 // Go 에서 -1 은 "Max-Age=0" 으로 쓰인다 (0 은 "속성 없음")
		ck.Expires = time.Unix(0, 0).UTC()
	}
	return ck
}

// read 는 Cookie 헤더에서 쿠키 값을 꺼낸다. 없으면 "", 있는데 출처가 우리 페이지가 아니면 ErrCrossSiteCookie.
//
// Sec-Fetch-Site 는 브라우저가 붙이는 헤더다. same-origin(우리 페이지) 이나 none(주소창 직접 입력)만 받는다.
// 다른 사이트가 우리 쿠키를 실어 보내는 요청(CSRF)을 막는다.
func (c *Cookies) read(cookieHeader, secFetchSite, name string) (string, error) {
	value := ""
	for _, ck := range parseCookies(cookieHeader) {
		if ck.Name == name {
			value = strings.TrimSpace(ck.Value)
			break
		}
	}
	if value == "" {
		return "", nil
	}
	switch strings.ToLower(strings.TrimSpace(secFetchSite)) {
	case "same-origin", "none":
		return value, nil
	default:
		return "", ErrCrossSiteCookie
	}
}

func parseCookies(header string) []*http.Cookie {
	if header == "" {
		return nil
	}
	cookies, err := http.ParseCookie(header)
	if err != nil {
		// 깨진 조각이 섞여 있으면 브라우저처럼 읽을 수 있는 것만 읽는다
		r := http.Request{Header: http.Header{"Cookie": {header}}}
		return r.Cookies()
	}
	return cookies
}
