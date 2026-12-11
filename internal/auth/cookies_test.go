package auth

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestCookieNames(t *testing.T) {
	https := NewCookies(true, 30*time.Minute, 30*24*time.Hour)
	assert.Equal(t, "__Host-kukie_access", https.AccessName())
	assert.Equal(t, "__Host-kukie_refresh", https.RefreshName())

	local := NewCookies(false, 30*time.Minute, 30*24*time.Hour)
	assert.Equal(t, "kukie_access", local.AccessName())
}

func TestIssueMatchesSpringResponseCookie(t *testing.T) {
	c := NewCookies(true, 30*time.Minute, 30*24*time.Hour)
	set := c.Issue("A", "R")

	// 새 쿠키 둘 + 접두사 없는 옛 쿠키 지우기 둘
	assert.Len(t, set, 4)
	access := set[0].String()
	assert.Contains(t, access, "__Host-kukie_access=A")
	assert.Contains(t, access, "Path=/")
	assert.Contains(t, access, "Max-Age=1800")
	assert.Contains(t, access, "HttpOnly")
	assert.Contains(t, access, "Secure")
	assert.Contains(t, access, "SameSite=Lax")
	assert.NotContains(t, access, "Domain=", "__Host- 쿠키는 Domain 이 없어야 브라우저가 받는다")
	assert.Contains(t, set[1].String(), "Max-Age=2592000")
	assert.Contains(t, set[2].String(), "kukie_access=; Path=/; Expires=")
	assert.Contains(t, set[2].String(), "Max-Age=0")

	assert.Len(t, NewCookies(false, time.Minute, time.Hour).Issue("A", "R"), 2, "로컬 http 는 옛 쿠키를 지울 일이 없다")
}

func TestReadChecksSecFetchSite(t *testing.T) {
	c := NewCookies(true, time.Minute, time.Hour)
	header := "other=1; __Host-kukie_access=TOKEN; kukie_access=LEGACY"

	tests := []struct {
		site    string
		want    string
		wantErr error
	}{
		{"same-origin", "TOKEN", nil},
		{"none", "TOKEN", nil},
		{" Same-Origin ", "TOKEN", nil},
		{"cross-site", "", ErrCrossSiteCookie},
		{"same-site", "", ErrCrossSiteCookie},
		{"", "", ErrCrossSiteCookie},
	}
	for _, tt := range tests {
		got, err := c.read(header, tt.site, c.AccessName())
		if tt.wantErr != nil {
			assert.Equal(t, tt.wantErr, err, tt.site)
			continue
		}
		assert.NoError(t, err)
		assert.Equal(t, tt.want, got, "접두사 없는 옛 쿠키로 물러나 읽지 않는다")
	}

	got, err := c.read("unrelated=1", "cross-site", c.AccessName())
	assert.NoError(t, err, "쿠키가 없으면 출처를 따지지 않는다")
	assert.Empty(t, got)
}
