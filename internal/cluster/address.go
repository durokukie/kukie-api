package cluster

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// AddressChecker 는 kubeconfig 의 API 서버 주소를 받아도 되는지 본다 (Kotlin BlockedApiServerAddressChecker).
//
// 서버가 그 주소로 요청을 보내게 되므로, 사설·로컬 주소를 받으면 우리 내부망을 찌르는 통로(SSRF)가 된다.
// 이름(DNS)도 풀어서, 사설 주소로 풀리는 이름을 막는다.
type AddressChecker struct {
	allowLocal bool
	resolve    func(ctx context.Context, host string) ([]netip.Addr, error)
	timeout    time.Duration
}

// NewAddressChecker 를 만든다. allowLocal 이면 주소 범위 검사를 건너뛴다 (dev·로컬).
func NewAddressChecker(allowLocal bool) *AddressChecker {
	return &AddressChecker{allowLocal: allowLocal, resolve: systemResolve, timeout: 5 * time.Second}
}

// Rejection 은 받을 수 없는 주소면 사용자에게 보여 줄 까닭을, 괜찮으면 "" 를 준다.
func (c *AddressChecker) Rejection(ctx context.Context, apiServer string) string {
	if strings.IndexFunc(apiServer, unicode.IsSpace) >= 0 {
		return "클러스터 주소에 공백이 들어 있습니다: " + apiServer
	}
	if !strings.HasPrefix(apiServer, "https://") {
		return "클러스터 주소는 https 여야 합니다: " + apiServer
	}
	u, err := url.Parse(apiServer)
	host := ""
	if err == nil {
		host = u.Hostname() // [::1] 의 대괄호를 뗀다
	}
	if host == "" {
		return "클러스터 주소에 호스트가 없습니다: " + apiServer
	}
	if c.allowLocal {
		return ""
	}

	if ip, ok := ipLiteral(host); ok && blocked(ip) {
		return "사설·로컬 주소는 등록할 수 없습니다: " + host
	}
	addrs, err := c.lookup(ctx, host)
	if err != nil {
		return err.Error()
	}
	for _, a := range addrs {
		if blocked(a) {
			return fmt.Sprintf("사설·로컬 주소로 풀리는 이름은 등록할 수 없습니다: %s → %s", host, a)
		}
	}
	return ""
}

var ipv4Literal = regexp.MustCompile(`^(?:25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)(?:\.(?:25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)){3}$`)

func ipLiteral(host string) (netip.Addr, bool) {
	if !ipv4Literal.MatchString(host) && !strings.Contains(host, ":") {
		return netip.Addr{}, false
	}
	// 범위 표기(%eth0)를 떼고 본다
	a, err := netip.ParseAddr(strings.SplitN(host, "%", 2)[0])
	return a, err == nil
}

// lookup 은 이름을 주소들로 푼다. 5초 안에 못 풀면 거절한다. 없는 이름은 빈 목록이다(Kotlin 과 같이 막지 않는다).
func (c *AddressChecker) lookup(ctx context.Context, host string) ([]netip.Addr, error) {
	if a, ok := legacyIPv4(host); ok {
		return []netip.Addr{a}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	addrs, err := c.resolve(ctx, host)
	if errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
		return nil, fmt.Errorf("클러스터 주소의 이름을 %d초 안에 확인하지 못했습니다: %s", int(c.timeout.Seconds()), host)
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) && dnsErr.IsNotFound {
		return nil, nil
	}
	return addrs, err
}

func systemResolve(ctx context.Context, host string) ([]netip.Addr, error) {
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

var legacyPart = regexp.MustCompile(`^(?:0[xX][0-9a-fA-F]*|[0-9]+)$`)

// legacyIPv4 는 옛 IPv4 표기(127.1, 0177.0.0.1, 0x7f.1 등)를 직접 읽는다.
// 시스템 resolver(glibc)는 이것을 주소로 받는데 우리 검사가 이름으로 보면 막지 못한다.
func legacyIPv4(host string) (netip.Addr, bool) {
	parts := strings.Split(host, ".")
	if len(parts) > 4 {
		return netip.Addr{}, false
	}
	values := make([]uint64, len(parts))
	for i, p := range parts {
		if !legacyPart.MatchString(p) {
			return netip.Addr{}, false
		}
		var (
			v   uint64
			err error
		)
		switch {
		case strings.HasPrefix(strings.ToLower(p), "0x"):
			digits := p[2:]
			if digits == "" {
				digits = "0"
			}
			v, err = strconv.ParseUint(digits, 16, 64)
		case len(p) > 1 && p[0] == '0':
			v, err = strconv.ParseUint(p, 8, 64)
		default:
			v, err = strconv.ParseUint(p, 10, 64)
		}
		if err != nil {
			return netip.Addr{}, false
		}
		values[i] = v
	}
	last := values[len(values)-1]
	lastMax := uint64(1)<<(8*(5-len(parts))) - 1
	if last > lastMax {
		return netip.Addr{}, false
	}
	addr := last
	for i, v := range values[:len(values)-1] {
		if v > 255 {
			return netip.Addr{}, false
		}
		addr |= v << (8 * (3 - i))
	}
	return netip.AddrFrom4([4]byte{byte(addr >> 24), byte(addr >> 16), byte(addr >> 8), byte(addr)}), true
}

// 막는 주소 범위 (Kotlin BlockedAddresses 와 같은 목록). IPv6 는 공인 유니캐스트(2000::/3 의 일부)만 남기고 다 막는다.
var blockedPrefixes = func() []netip.Prefix {
	var out []netip.Prefix
	for _, s := range []string{
		"0.0.0.0/8", "10.0.0.0/8", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12", "192.0.0.0/24",
		"192.0.2.0/24", "192.168.0.0/16", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4",
		"255.255.255.255/32",
		"::/8", "100::/8", "200::/7", "400::/6", "800::/5", "1000::/4", "2001::/23", "2001:db8::/32", "2002::/16",
		"3fff::/20", "4000::/3", "6000::/3", "8000::/3", "a000::/3", "c000::/3", "e000::/4", "f000::/5", "f800::/6",
		"fc00::/7", "fe00::/9", "fe80::/10",
	} {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}()

func blocked(a netip.Addr) bool {
	a = a.WithZone("").Unmap() // ::ffff:10.0.0.1 처럼 IPv6 에 싼 IPv4 는 IPv4 로 본다
	for _, p := range blockedPrefixes {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// Blocked 는 Kotlin BlockedAddresses.contains 다 (서빙 카운터 주소도 이 목록으로 막는다).
func Blocked(a netip.Addr) bool { return blocked(a) }

// LegacyIPv4 는 JDK 가 glibc 와 다르게 읽는 옛 IPv4 표기(127.1, 0177.0.0.1 등)를 직접 읽는다 (Kotlin SystemHostResolver.legacyIpv4).
func LegacyIPv4(host string) (netip.Addr, bool) { return legacyIPv4(host) }
