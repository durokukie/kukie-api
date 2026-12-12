package serving

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/durokukie/kukie-api/internal/apperr"
	"github.com/durokukie/kukie-api/internal/cluster"
	"github.com/durokukie/kukie-api/internal/store"
)

// EndpointResponse 는 Kotlin ServingEndpointResponse 다.
type EndpointResponse struct {
	BaseURL string   `json:"baseUrl"`
	Models  []string `json:"models"`
}

// Resolver 는 카운터 호스트의 주소를 찾는다 (Kotlin HostResolver).
type Resolver interface {
	Resolve(ctx context.Context, host string) ([]netip.Addr, error)
}

type systemResolver struct{}

// Resolve 는 Kotlin SystemHostResolver 처럼 옛 IPv4 표기를 먼저 읽고, 이름은 5초 안에 찾는다.
func (systemResolver) Resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	if a, ok := cluster.LegacyIPv4(host); ok {
		return []netip.Addr{a}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

var endpointModel = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,199}$`)

// ConfigureEndpoint 는 고객 카운터 주소·서비스 토큰·모델을 저장한다 (Kotlin ConfigureServingEndpointService·SaveServingEndpointService).
func (s *Service) ConfigureEndpoint(ctx context.Context, clusterID, userID uuid.UUID, baseURL, serviceToken string, models []string) error {
	if err := requireAdmin(ctx, store.New(s.db), clusterID, userID); err != nil {
		return err
	}
	if len(models) == 0 || len(models) > 100 || len(serviceToken) < 1 || len(serviceToken) > 4096 {
		return apperr.BadRequest
	}
	for _, m := range models {
		if !endpointModel.MatchString(m) {
			return apperr.BadRequest
		}
	}
	for _, r := range serviceToken {
		if r < 33 || r > 126 {
			return apperr.BadRequest
		}
	}
	validated, err := s.validateDestination(ctx, baseURL)
	if err != nil {
		return err
	}
	return s.tx(ctx, func(q *store.Queries) error {
		if err := lockCluster(ctx, q, clusterID); err != nil {
			return err
		}
		if err := requireAdmin(ctx, q, clusterID, userID); err != nil {
			return err
		}
		token, err := s.cipher.Encrypt(map[string]string{"token": serviceToken})
		if err != nil {
			return err
		}
		raw, _ := json.Marshal(distinct(models))
		now := s.now()
		if _, err := q.GetServingEndpoint(ctx, clusterID); errors.Is(err, pgx.ErrNoRows) {
			return q.InsertServingEndpoint(ctx, store.InsertServingEndpointParams{ID: uuid.Must(uuid.NewV7()), ClusterID: clusterID, BaseUrl: validated,
				EncryptedToken: token, Models: raw, CreatedAt: now})
		} else if err != nil {
			return err
		}
		return q.UpdateServingEndpoint(ctx, store.UpdateServingEndpointParams{ClusterID: clusterID, BaseUrl: validated, EncryptedToken: token, Models: raw, UpdatedAt: now})
	})
}

// Endpoint 는 저장한 카운터 주소다. 없으면 nil (Kotlin 은 200 에 빈 본문).
func (s *Service) Endpoint(ctx context.Context, clusterID, userID uuid.UUID) (*EndpointResponse, error) {
	q := store.New(s.db)
	if err := requireAdmin(ctx, q, clusterID, userID); err != nil {
		return nil, err
	}
	e, err := q.GetServingEndpoint(ctx, clusterID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	return &EndpointResponse{BaseURL: e.BaseUrl, Models: jsonList(e.Models)}, nil
}

// DeleteEndpoint 는 카운터 주소를 지운다 (Kotlin DeleteServingEndpointService). 없어도 204.
func (s *Service) DeleteEndpoint(ctx context.Context, clusterID, userID uuid.UUID) error {
	return s.tx(ctx, func(q *store.Queries) error {
		if err := lockCluster(ctx, q, clusterID); err != nil {
			return err
		}
		if err := requireAdmin(ctx, q, clusterID, userID); err != nil {
			return err
		}
		return q.DeleteServingEndpoint(ctx, clusterID)
	})
}

// validateDestination 은 허용한 공개 HTTPS 호스트의 /v1 만 받는다 (Kotlin ServingDestinationPolicy.validate). 돌려주는 값은 https://<소문자 호스트>/v1.
func (s *Service) validateDestination(ctx context.Context, baseURL string) (string, error) {
	u, err := url.Parse(baseURL)
	// Go 는 scheme 을 소문자로 바꾸므로 원문에서 본다. Java URI 는 빈 쿼리·조각(? #)도 있는 것으로 본다.
	if err != nil || !strings.HasPrefix(baseURL, "https:") || u.Host == "" || u.Hostname() == "" || u.User != nil ||
		u.RawQuery != "" || u.ForceQuery || strings.Contains(baseURL, "#") || (u.Port() != "" && u.Port() != "443") {
		return "", ErrDestinationRejected
	}
	switch u.EscapedPath() {
	case "", "/", "/v1", "/v1/":
	default:
		return "", ErrDestinationRejected
	}
	host := u.Hostname()
	if strings.Contains(u.Host, "[") {
		host = "[" + host + "]"
	}
	if _, err := s.resolve(ctx, host); err != nil {
		return "", err
	}
	return "https://" + strings.ToLower(host) + "/v1", nil
}

// resolve 는 허용한 호스트이고 모든 주소가 공인인지 본다 (Kotlin ServingDestinationPolicy.resolve). 중계도 이 주소로만 붙는다.
func (s *Service) resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	allowed := false
	for _, h := range s.settings.AllowedHosts {
		if strings.EqualFold(h, host) {
			allowed = true
			break
		}
	}
	if !allowed {
		return nil, ErrDestinationRejected
	}
	addrs, err := s.resolver.Resolve(ctx, strings.Trim(host, "[]"))
	if err != nil || len(addrs) == 0 {
		return nil, ErrDestinationRejected
	}
	for _, a := range addrs {
		if blockedDestination(a) {
			return nil, ErrDestinationRejected
		}
	}
	return addrs, nil
}

var (
	cgnat         = netip.MustParsePrefix("100.64.0.0/10")
	siteLocalIPv6 = netip.MustParsePrefix("fec0::/10")
)

// blockedDestination 은 BlockedAddresses 에 Java 의 any·loopback·site·link local·multicast 와 CGNAT 를 더한다.
func blockedDestination(a netip.Addr) bool {
	a = a.WithZone("").Unmap()
	return cluster.Blocked(a) || a.IsUnspecified() || a.IsLoopback() || a.IsPrivate() || a.IsLinkLocalUnicast() || a.IsMulticast() ||
		cgnat.Contains(a) || siteLocalIPv6.Contains(a)
}

func distinct(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, v := range in {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

func jsonList(raw []byte) []string {
	out := []string{}
	_ = json.Unmarshal(raw, &out)
	if out == nil {
		out = []string{}
	}
	return out
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}
