package cluster

import (
	"context"
	"net/netip"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func fakeResolver(m map[string][]string) func(context.Context, string) ([]netip.Addr, error) {
	return func(ctx context.Context, host string) ([]netip.Addr, error) {
		if host == "slow.example.com" {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		var out []netip.Addr
		for _, s := range m[host] {
			out = append(out, netip.MustParseAddr(s))
		}
		return out, nil
	}
}

func TestAddressRejection(t *testing.T) {
	c := NewAddressChecker(false)
	c.timeout = 50 * time.Millisecond
	c.resolve = fakeResolver(map[string][]string{
		"public.example.com":  {"8.8.8.8"},
		"sneaky.example.com":  {"8.8.8.8", "10.1.2.3"},
		"mapped.example.com":  {"::ffff:192.168.0.1"},
		"public6.example.com": {"2600:1f18::1"},
	})

	ok := []string{
		"https://public.example.com:6443",
		"https://public6.example.com",
		"https://unknown.example.com", // 없는 이름은 막지 않는다 (Kotlin 과 같다)
		"https://8.8.8.8",
	}
	for _, s := range ok {
		assert.Empty(t, c.Rejection(t.Context(), s), s)
	}

	bad := map[string]string{
		"http://public.example.com":   "https 여야",
		"https://pub lic.example.com": "공백",
		"https://":                    "호스트가 없습니다",
		"https://10.0.0.1":            "사설·로컬 주소는",
		"https://[::1]:6443":          "사설·로컬 주소는",
		"https://[fe80::1%25eth0]":    "사설·로컬 주소는",
		"https://169.254.169.254":     "사설·로컬 주소는",
		"https://sneaky.example.com":  "풀리는 이름은",
		"https://mapped.example.com":  "풀리는 이름은",
		"https://127.1":               "풀리는 이름은", // 옛 표기
		"https://0177.0.0.1":          "풀리는 이름은",
		"https://0x7f.1":              "풀리는 이름은",
		"https://slow.example.com":    "초 안에 확인하지 못했습니다",
	}
	for s, want := range bad {
		assert.Contains(t, c.Rejection(t.Context(), s), want, s)
	}

	assert.Empty(t, NewAddressChecker(true).Rejection(t.Context(), "https://10.0.0.1"), "allowLocal 이면 범위 검사를 건너뛴다")
	assert.NotEmpty(t, NewAddressChecker(true).Rejection(t.Context(), "http://10.0.0.1"), "https 는 그래도 본다")
}

func TestLegacyIPv4(t *testing.T) {
	for in, want := range map[string]string{
		"127.1": "127.0.0.1", "0177.0.0.1": "127.0.0.1", "0x7f.1": "127.0.0.1", "2130706433": "127.0.0.1", "10.1.258": "10.1.1.2",
	} {
		got, ok := legacyIPv4(in)
		assert.True(t, ok, in)
		assert.Equal(t, want, got.String(), in)
	}
	for _, in := range []string{"example.com", "1.2.3.4.5", "256.1.1.1", "1.2.3.256"} {
		_, ok := legacyIPv4(in)
		assert.False(t, ok, in)
	}
}
