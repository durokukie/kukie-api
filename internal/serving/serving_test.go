package serving

import (
	"context"
	"errors"
	"net/netip"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/durokukie/kukie-api/internal/store"
)

type fakeResolver map[string][]string

func (f fakeResolver) Resolve(_ context.Context, host string) ([]netip.Addr, error) {
	ips, ok := f[host]
	if !ok {
		return nil, errors.New("unknown host")
	}
	var out []netip.Addr
	for _, ip := range ips {
		out = append(out, netip.MustParseAddr(ip))
	}
	return out, nil
}

func policy(hosts ...string) *Service {
	s := &Service{settings: Settings{AllowedHosts: hosts}}
	s.resolver = fakeResolver{"counter.example.com": {"93.184.216.34"}, "COUNTER.example.com": {"93.184.216.34"}, "mixed.example.com": {"93.184.216.34", "10.0.0.1"},
		"meta.example.com": {"169.254.169.254"}, "cgnat.example.com": {"100.64.0.1"}, "multicast.example.com": {"224.0.0.1"},
		"v6.example.com": {"::ffff:127.0.0.1"}, "site6.example.com": {"fec0::1"}, "mc6.example.com": {"ff02::1"}}
	return s
}

// Kotlin ServingDestinationPolicyTest: 허용된 공개 HTTPS 호스트와 고정 경로만 등록한다
func TestDestinationAllowsOnlyListedPublicHTTPS(t *testing.T) {
	s := policy("counter.example.com")
	for _, ok := range []string{"https://counter.example.com", "https://counter.example.com/", "https://counter.example.com/v1",
		"https://COUNTER.example.com:443/v1/"} {
		got, err := s.validateDestination(t.Context(), ok)
		require.NoError(t, err, ok)
		assert.Equal(t, "https://counter.example.com/v1", got)
	}
	for _, bad := range []string{"http://counter.example.com/v1", "HTTPS://counter.example.com/v1", "https://user@counter.example.com/v1",
		"https://counter.example.com/v1?x=1", "https://counter.example.com/v1?", "https://counter.example.com/v1#", "https://counter.example.com:8443/v1",
		"https://counter.example.com/v2", "https://counter.example.com/v1/chat", "https://other.example.com/v1", "counter.example.com", "https:///v1"} {
		_, err := s.validateDestination(t.Context(), bad)
		assert.ErrorIs(t, err, ErrDestinationRejected, bad)
	}
}

// Kotlin: 사설 메타데이터 CGNAT 멀티캐스트 및 IPv6 우회와 혼합 DNS를 차단한다
func TestDestinationBlocksPrivateAddresses(t *testing.T) {
	hosts := []string{"mixed.example.com", "meta.example.com", "cgnat.example.com", "multicast.example.com", "v6.example.com", "site6.example.com", "mc6.example.com"}
	s := policy(hosts...)
	for _, h := range hosts {
		_, err := s.resolve(t.Context(), h)
		assert.ErrorIs(t, err, ErrDestinationRejected, h)
	}
}

// Kotlin: 빈 허용목록은 차단한다
func TestDestinationEmptyAllowListRejects(t *testing.T) {
	_, err := policy().validateDestination(t.Context(), "https://counter.example.com/v1")
	assert.ErrorIs(t, err, ErrDestinationRejected)
}

// Kotlin ServingRelaySlotsTest: 키별 상한과 서버 전체 상한을 각각 적용하고 중복 반환은 무시한다
func TestRelaySlots(t *testing.T) {
	slots := newRelaySlots(3, 2)
	a, b := uuid.New(), uuid.New()
	a1, err := slots.acquire(a)
	require.NoError(t, err)
	_, err = slots.acquire(a)
	require.NoError(t, err)
	_, err = slots.acquire(a)
	assert.ErrorIs(t, err, ErrRelayBusy, "키 하나에 2개까지")
	_, err = slots.acquire(b)
	require.NoError(t, err)
	_, err = slots.acquire(b)
	assert.ErrorIs(t, err, ErrRelayBusy, "서버 전체 3개까지")
	a1()
	a1()
	_, err = slots.acquire(b)
	require.NoError(t, err, "한 번 돌려준 자리만 빈다")
	_, err = slots.acquire(b)
	assert.ErrorIs(t, err, ErrRelayBusy, "두 번 돌려줘도 한 자리만")
}

// Kotlin ServingAccessTest: 만료 시각과 같으면 초대를 받을 수 없고, 거둔 권한은 다시 받을 수 없다
func TestAccessRules(t *testing.T) {
	now := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	a := store.TblServingAccess{Email: "a@example.com", Status: StatusPending, InvitationExpiresAt: now}
	assert.Equal(t, StatusExpired, statusAt(a, now))
	assert.ErrorIs(t, requirePendingOwner(a, "a@example.com", now), ErrInvitationExpired)
	a.InvitationExpiresAt = now.Add(time.Second)
	assert.Equal(t, StatusPending, statusAt(a, now))
	assert.NoError(t, requirePendingOwner(a, "a@example.com", now))
	assert.ErrorIs(t, requirePendingOwner(a, "b@example.com", now), ErrAccessNotFound)
	a.Status = StatusRevoked
	assert.ErrorIs(t, requirePendingOwner(a, "a@example.com", now), ErrAccessNotActive)
	// 받은 권한은 초대 기간이 지나도 ACTIVE 다
	a.Status, a.InvitationExpiresAt = StatusActive, now.Add(-time.Hour)
	assert.Equal(t, StatusActive, statusAt(a, now))
}

func TestKeyTokens(t *testing.T) {
	k := newKeyToken()
	assert.Regexp(t, `^kk_[A-Za-z0-9_-]{43}$`, k)
	assert.True(t, keyFormat.MatchString(k))
	assert.False(t, keyFormat.MatchString(k+"x"))
	// Kotlin ServingKeyTokens.hash 와 같은 SHA-256 16진수
	assert.Equal(t, "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad", hashToken("abc"))
	assert.Regexp(t, `^[0-9a-f]{64}$`, newConnectorToken())
}

func TestChatFields(t *testing.T) {
	m, stream, ok := chatFields([]byte(`{"model":"m","stream":true,"messages":[{"a":1,"b":2}]}`))
	assert.True(t, ok)
	assert.Equal(t, "m", m)
	assert.True(t, stream)
	for _, bad := range []string{``, `[]`, `"m"`, `{"model":1}`, `{"model":null}`, `{"model":"m","stream":null}`, `{"model":"m","stream":"true"}`,
		`{"model":"m","model":"n"}`, `{"model":"m","x":{"a":1,"a":2}}`, `{"model":"m"} {}`, `{"model":"m"`} {
		_, _, ok := chatFields([]byte(bad))
		assert.False(t, ok, bad)
	}
}

func TestFilterModels(t *testing.T) {
	out, err := filterModels([]byte(`{"object":"list","data":[{"id":"a","owned_by":"x"},{"id":"b"},{"no":"id"},5,{"id":"c"}]}`), []string{"a", "c", "z"})
	require.NoError(t, err)
	assert.JSONEq(t, `{"object":"list","data":[{"id":"a","object":"model","owned_by":"provider"},{"id":"c","object":"model","owned_by":"provider"}]}`, string(out))
	_, err = filterModels([]byte(`{"data":{}}`), nil)
	assert.Error(t, err)
}

// Kotlin ServingUsageReader: 정수 토큰만, data: 줄의 마지막 usage, [DONE] 이 있어야 끝난 것
func TestUsageReader(t *testing.T) {
	u := &usageReader{}
	u.sse([]byte("data: {\"choices\":[]}\r\n\ndata: {\"usage\":{\"prompt_tokens\":3,"))
	u.sse([]byte("\"completion_tokens\":4}}\n\n"))
	assert.False(t, u.finished)
	require.NotNil(t, u.inputTokens)
	assert.Equal(t, int64(3), *u.inputTokens)
	assert.Equal(t, int64(4), *u.outputTokens)
	u.sse([]byte("data:[DONE]\n"))
	assert.True(t, u.finished)

	j := &usageReader{}
	j.json([]byte(`{"usage":{"prompt_tokens":5.0,"completion_tokens":-1}}`))
	assert.Nil(t, j.inputTokens)
	assert.Nil(t, j.outputTokens)
	j.json([]byte(`{"usage":{"prompt_tokens":5,"completion_tokens":6}}`))
	assert.Equal(t, int64(5), *j.inputTokens)
	j.json([]byte(`{"no":"usage"}`))
	assert.Equal(t, int64(5), *j.inputTokens, "usage 가 없으면 그대로")
}

func TestUsageWindow(t *testing.T) {
	now := time.Date(2026, 12, 12, 23, 59, 0, 0, time.UTC)
	day := func(s string) *time.Time { d, _ := time.Parse(time.DateOnly, s); return &d }
	from, to, err := usageWindow(now, nil, nil)
	require.NoError(t, err)
	assert.Equal(t, "2026-12-06", from.Format(time.DateOnly))
	assert.Equal(t, "2026-12-12", to.Format(time.DateOnly))
	_, _, err = usageWindow(now, day("2026-09-14"), nil)
	assert.NoError(t, err, "89일 전까지")
	_, _, err = usageWindow(now, day("2026-09-13"), nil)
	assert.Error(t, err)
	_, _, err = usageWindow(now, nil, day("2026-12-13"))
	assert.Error(t, err, "내일")
	_, _, err = usageWindow(now, day("2026-12-10"), day("2026-12-09"))
	assert.Error(t, err)
}

func TestTrimAndBlank(t *testing.T) {
	assert.Equal(t, "a b", trim("  a b\t　"))
	assert.True(t, blank("   "))
	assert.Equal(t, "COMPLETED", normalizeOutcome("completed"))
	assert.Equal(t, "FAILED", normalizeOutcome("weird"))
}
