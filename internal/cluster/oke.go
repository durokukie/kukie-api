package cluster

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"go.yaml.in/yaml/v3"

	"github.com/durokukie/kukie-api/internal/apperr"
	"github.com/durokukie/kukie-api/internal/store"
)

// OCI 세션 값 (Kotlin HttpOciAccessGateway)
const (
	ociSessionKeyBits = 2048
	ociConnectTimeout = 5 * time.Second
	ociReadTimeout    = 20 * time.Second
	// 세션은 만료까지 이만큼 넘게 남아 있어야 다시 쓴다
	ociSessionMargin = 5 * time.Minute
	// UPST 의 exp 를 읽지 못하면 이만큼만 쓴다
	ociFallbackSession = 10 * time.Minute
	ociMaxSession      = time.Hour
	ociReasonMax       = 200
	ociPageLimit       = 100
	ociMaxPages        = 10
	ociMaxCompartments = 100
	ociActive          = "ACTIVE"
	ociJSON            = "application/json"
)

// OCI 오류 (Kotlin ClusterErrorCode)
var (
	ErrOCIConnectionNotFound = apperr.New(http.StatusNotFound, "OCI_CONNECTION_NOT_FOUND", "Oracle 계정 연결이 없습니다. Oracle 계정을 먼저 연결해 주세요.")
	ErrOCIConnectionMissing  = apperr.New(http.StatusConflict, "OCI_CONNECTION_MISSING",
		"이 클러스터를 연결한 Oracle 계정 연결이 해제되었습니다. 같은 테넌시를 다시 연결해 주세요.")
	ErrOCIAccessDenied = apperr.New(http.StatusForbidden, "OCI_ACCESS_DENIED",
		"Kukie 그룹의 IAM 정책으로 이 작업을 할 수 없습니다. 정책이 지워졌거나 아직 퍼지지 않았습니다. 잠시 뒤 다시 시도하거나 연결 명령을 다시 실행해 주세요.")
	ErrOCIUnreachable     = apperr.New(http.StatusBadGateway, "OCI_UNREACHABLE", "Oracle Cloud API 에 닿지 못했습니다. 잠시 뒤 다시 시도해 주세요.")
	ErrOKEClusterNotFound = apperr.New(http.StatusNotFound, "OKE_CLUSTER_NOT_FOUND",
		"Oracle 계정에서 그 OKE 클러스터를 찾을 수 없습니다. 연결 범위(컴파트먼트) 밖에 있는지 확인해 주세요.")
	ErrOKEClusterNotReady = apperr.New(http.StatusConflict, "OKE_CLUSTER_NOT_READY", "OKE 클러스터가 아직 ACTIVE 가 아닙니다. 잠시 뒤 다시 시도해 주세요.")
)

// ociTokenExchangeFailedMessage 는 Kotlin OCI_TOKEN_EXCHANGE_FAILED 의 기본 문구다.
const ociTokenExchangeFailedMessage = "Oracle 계정이 Kukie 토큰을 받지 않았습니다. 신뢰 설정(Identity Propagation Trust)과 기밀 앱이 살아 있는지 확인하고 연결 명령을 다시 실행해 주세요."

func errOCITokenExchangeFailed(reason string) *apperr.Error {
	message := ociTokenExchangeFailedMessage
	if reason != "" {
		message += " (OCI: " + reason + ")"
	}
	return apperr.New(http.StatusBadGateway, "OCI_TOKEN_EXCHANGE_FAILED", message)
}

// errSessionRejected 는 OCI 가 세션을 거절한 것(401)이다. 한 번만 새로 맞바꿔 다시 부른다 (Kotlin SessionRejected).
var errSessionRejected = errors.New("OCI 가 세션을 거절했습니다")

// OCIIdentity 는 OCI 토큰 교환에 낼 Kukie OIDC 토큰을 만든다 (oidc.Issuer).
type OCIIdentity interface {
	IssueForOCI(teamID uuid.UUID, domainURL string) (string, error)
}

// OCIEndpoints 는 OCI API 주소 틀이다. {region} 을 리전으로 바꾼다 (Kotlin ClusterOciProperties). 시험에서만 바꾼다.
type OCIEndpoints struct {
	ContainerEngine, Identity, Query string
}

// DefaultOCIEndpoints 는 실제 OCI 주소다.
var DefaultOCIEndpoints = OCIEndpoints{
	ContainerEngine: "https://containerengine.{region}.oraclecloud.com",
	Identity:        "https://identity.{region}.oraclecloud.com",
	Query:           "https://query.{region}.oraclecloud.com",
}

func regional(template, region string) string {
	return strings.TrimRight(strings.ReplaceAll(template, "{region}", region), "/")
}

type ociSession struct {
	token     string
	key       *rsa.PrivateKey
	expiresAt time.Time
}

// OCITarget 은 Kukie 가 들어갈 고객 OCI 테넌시다 (Kotlin OciTarget). TeamID 의 OIDC 토큰을 ClientID·secret 으로 DomainURL 에서 맞바꾼다.
// secret 이 로그에 새지 않게 String 을 둔다.
type OCITarget struct {
	TeamID                   uuid.UUID
	TenancyID, HomeRegion    string
	Regions                  []string
	DomainURL, CompartmentID string
	ClientID                 string
	secret                   string
}

func (t OCITarget) String() string {
	return "OciTarget(tenancy=" + t.TenancyID + ", domain=" + t.DomainURL + ")"
}

// cacheKey 는 비밀 대신 그 해시를 담는다.
func (t OCITarget) cacheKey() string {
	sum := sha256.Sum256([]byte(t.secret))
	return strings.Join([]string{t.TeamID.String(), t.DomainURL, t.ClientID, hex.EncodeToString(sum[:])}, "|")
}

// OKEClusterSummary 는 후보 OKE 하나다 (Kotlin OkeClusterSummary).
type OKEClusterSummary struct {
	ID, Name, Region, CompartmentID string
	CompartmentName                 *string
	KubernetesVersion               *string
	PublicEndpoint                  bool
	LifecycleState                  string
}

// OKEEndpoint 는 OKE 의 이름·API 주소(https://…)·CA(base64 PEM)다. 공개 엔드포인트가 있으면 그쪽이다.
type OKEEndpoint struct{ Name, APIServer, CAData string }

// OCIGateway 는 고객 OCI 테넌시에 Kukie 로 들어가는 길이다 (Kotlin HttpOciAccessGateway + OciConnections). OCI SDK 없이 HTTP 로 부른다.
// 팀 OIDC 토큰을 고객 identity domain 에서 짧은 세션 토큰(UPST)으로 맞바꾸고, 그 세션 키로 OCI API 요청과 OKE 쿠버네티스 토큰에 서명한다.
//
// 세션(UPST + 서버 메모리에서 만든 RSA 키)은 연결마다 만료 5분 전까지 다시 쓴다. 세션 키는 어디에도 저장하지 않는다.
// 토큰 교환이 거절되면 OCI_TOKEN_EXCHANGE_FAILED, IAM 정책에 막히면 OCI_ACCESS_DENIED, 닿지 못하면 OCI_UNREACHABLE 이다.
type OCIGateway struct {
	queries   *store.Queries
	cipher    *Cipher
	identity  OCIIdentity
	endpoints OCIEndpoints
	http      *http.Client
	logger    *slog.Logger
	now       func() time.Time

	mu       sync.Mutex
	sessions map[string]ociSession
}

// NewOCIGateway 를 만든다.
func NewOCIGateway(queries *store.Queries, cipher *Cipher, identity OCIIdentity, endpoints OCIEndpoints, logger *slog.Logger) *OCIGateway {
	return &OCIGateway{queries: queries, cipher: cipher, identity: identity, endpoints: endpoints, logger: logger, now: time.Now,
		sessions: map[string]ociSession{}, http: &http.Client{Timeout: ociConnectTimeout + ociReadTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			Transport:     &http.Transport{DialContext: (&net.Dialer{Timeout: ociConnectTimeout}).DialContext, Proxy: http.ProxyFromEnvironment}}}
}

// WithTransport 는 OCI 로 나가는 요청을 다른 곳으로 보낸다 (시험에서 고객 identity domain 주소를 가짜로 돌릴 때).
func (o *OCIGateway) WithTransport(rt http.RoundTripper) *OCIGateway {
	o.http.Transport = rt
	return o
}

// ociClientSecret 은 연결의 client_secret 칸(암호문)에 든 이름이다.
const ociClientSecret = "clientSecret"

// TargetOf 는 연결을 들어갈 대상으로 바꾼다 (secret 을 푼다).
func (o *OCIGateway) TargetOf(c store.TblOciConnection) (OCITarget, error) {
	if o.cipher == nil {
		return OCITarget{}, errors.New("KUKIE_CREDENTIAL_KEY 가 없어 자격 정보를 풀 수 없습니다")
	}
	secret, err := o.cipher.Decrypt(c.ClientSecret)
	if err != nil {
		return OCITarget{}, err
	}
	s, ok := secret[ociClientSecret]
	if !ok {
		return OCITarget{}, errors.New("client secret 이 없습니다")
	}
	return OCITarget{TeamID: c.TeamID, TenancyID: c.TenancyID, HomeRegion: c.HomeRegion, Regions: regionList(c.Regions),
		DomainURL: c.DomainUrl, CompartmentID: c.CompartmentID, ClientID: c.ClientID, secret: s}, nil
}

// regionList 는 쉼표로 이은 리전이다 (Kotlin OciConnection.regionList).
func regionList(regions string) []string {
	out := []string{}
	for _, r := range strings.Split(regions, ",") {
		if r != "" {
			out = append(out, r)
		}
	}
	return out
}

// Token 은 TokenSource 다. stored 는 OKE 클러스터가 credential 칸에 둔 값이다 (type=oke, tenancyId, region, clusterId).
// 연결을 해제했으면 OCI_CONNECTION_MISSING 이다 (Kotlin OciConnections.issueToken).
func (o *OCIGateway) Token(ctx context.Context, c store.TblCluster, stored map[string]string) (string, error) {
	if stored["type"] != "oke" {
		return "", errors.New("저장된 자격 정보가 OKE 것이 아닙니다")
	}
	tenancy, region, clusterID := stored["tenancyId"], stored["region"], stored["clusterId"]
	if tenancy == "" || region == "" || clusterID == "" {
		return "", errors.New("OKE 자격 정보가 모자랍니다")
	}
	connection, err := o.queries.GetOciConnectionByTeamAndTenancy(ctx, store.GetOciConnectionByTeamAndTenancyParams{TeamID: c.TeamID, TenancyID: tenancy})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrOCIConnectionMissing
	}
	if err != nil {
		return "", err
	}
	target, err := o.TargetOf(connection)
	if err != nil {
		return "", err
	}
	return o.IssueToken(ctx, target, region, clusterID)
}

// IssueToken 은 `oci ce cluster generate-token` 과 같은 쿠버네티스 토큰이다 (몇 분 동안 쓸 수 있다).
func (o *OCIGateway) IssueToken(ctx context.Context, t OCITarget, region, clusterID string) (string, error) {
	s, err := o.session(ctx, t)
	if err != nil {
		return "", err
	}
	return okeToken(s.token, s.key, region, clusterID, o.now())
}

// Verify 는 저장하기 전에 실제로 들어가 본다: 토큰을 맞바꾸고 홈 리전의 범위 컴파트먼트에서 OKE 목록을 한 번 읽는다. 캐시를 쓰지 않는다.
func (o *OCIGateway) Verify(ctx context.Context, t OCITarget) error {
	s, err := o.exchange(ctx, t)
	if err != nil {
		return err
	}
	if _, err := o.listClustersIn(ctx, s, t.HomeRegion, t.CompartmentID); err != nil {
		if errors.Is(err, errSessionRejected) {
			return ErrOCIAccessDenied
		}
		return err
	}
	o.mu.Lock()
	o.sessions[t.cacheKey()] = s
	o.mu.Unlock()
	return nil
}

// Forget 은 연결을 해제했으면 들고 있던 세션을 버린다.
func (o *OCIGateway) Forget(t OCITarget) {
	o.mu.Lock()
	delete(o.sessions, t.cacheKey())
	o.mu.Unlock()
}

// withSession 은 세션이 OCI 쪽에서 먼저 끊겼으면(401) 한 번만 새로 맞바꿔 다시 부른다.
func (o *OCIGateway) withSession(ctx context.Context, t OCITarget, fn func(ociSession) error) error {
	s, err := o.session(ctx, t)
	if err != nil {
		return err
	}
	err = fn(s)
	if !errors.Is(err, errSessionRejected) {
		return err
	}
	o.Forget(t)
	if s, err = o.session(ctx, t); err != nil {
		return err
	}
	if err = fn(s); errors.Is(err, errSessionRejected) {
		return ErrOCIAccessDenied
	}
	return err
}

func (o *OCIGateway) session(ctx context.Context, t OCITarget) (ociSession, error) {
	key := t.cacheKey()
	o.mu.Lock()
	cached, ok := o.sessions[key]
	o.mu.Unlock()
	if ok && o.now().Add(ociSessionMargin).Before(cached.expiresAt) {
		return cached, nil
	}
	// 동시에 두 번 맞바꿀 수 있지만 둘 다 쓸 수 있는 세션이라 그대로 둔다
	s, err := o.exchange(ctx, t)
	if err != nil {
		return ociSession{}, err
	}
	o.mu.Lock()
	o.sessions[key] = s
	o.mu.Unlock()
	return s, nil
}

// exchange 는 고객 identity domain 에서 UPST(세션 토큰)를 받는다.
func (o *OCIGateway) exchange(ctx context.Context, t OCITarget) (ociSession, error) {
	key, err := rsa.GenerateKey(rand.Reader, ociSessionKeyBits)
	if err != nil {
		return ociSession{}, err
	}
	publicDER, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		return ociSession{}, err
	}
	subject, err := o.identity.IssueForOCI(t.TeamID, t.DomainURL)
	if err != nil {
		return ociSession{}, err
	}
	// Kotlin 과 같은 순서·같은 인코딩(URLEncoder: 공백은 +)
	form := []string{
		"grant_type=" + url.QueryEscape("urn:ietf:params:oauth:grant-type:token-exchange"),
		"requested_token_type=" + url.QueryEscape("urn:oci:token-type:oci-upst"),
		"public_key=" + url.QueryEscape(base64.StdEncoding.EncodeToString(publicDER)),
		"subject_token=" + url.QueryEscape(subject),
		"subject_token_type=" + url.QueryEscape("jwt"),
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(t.DomainURL, "/")+"/oauth2/v1/token", strings.NewReader(strings.Join(form, "&")))
	if err != nil {
		return ociSession{}, err
	}
	req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(t.ClientID+":"+t.secret)))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", ociJSON)
	res, raw, err := o.send(req)
	if err != nil {
		return ociSession{}, err
	}
	if res.StatusCode >= 500 {
		return ociSession{}, ErrOCIUnreachable
	}
	body := parseJSON(raw)
	token := str(body, "token")
	if res.StatusCode/100 != 2 || token == "" {
		reason := ""
		if body != nil {
			reason = strings.Join(nonEmpty(str(body, "error"), str(body, "error_description")), ": ")
			reason = takeUTF16(reason, ociReasonMax)
		}
		o.logger.WarnContext(ctx, "OCI 토큰 교환이 거절되었습니다", "status", res.StatusCode, "reason", reason)
		return ociSession{}, errOCITokenExchangeFailed(reason)
	}
	return ociSession{token: token, key: key, expiresAt: o.expiryOf(token)}, nil
}

// expiryOf 는 UPST(JWT)의 exp 다. 서명은 OCI 가 확인하므로 여기서는 exp 만 읽는다. 읽지 못하면 짧게 쓴다.
func (o *OCIGateway) expiryOf(token string) time.Time {
	now := o.now()
	parts := strings.Split(token, ".")
	var claims struct {
		Exp int64 `json:"exp"`
	}
	if len(parts) >= 2 {
		if raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "=")); err == nil {
			_ = json.Unmarshal(raw, &claims)
		}
	}
	if claims.Exp <= 0 {
		return now.Add(ociFallbackSession)
	}
	exp := time.Unix(claims.Exp, 0)
	if limit := now.Add(ociMaxSession); exp.After(limit) {
		return limit
	}
	return exp
}

// ListClusters 는 구독한 모든 리전에서 범위 안의 ACTIVE OKE 를 찾는다. 리소스 검색으로 클러스터가 있는 컴파트먼트를 고르고,
// 안 되면 범위 아래 컴파트먼트를 100개까지 본다. 닿지 못하거나 막힌 리전은 건너뛰고, 모든 리전이 실패하면 첫 오류를 준다.
func (o *OCIGateway) ListClusters(ctx context.Context, t OCITarget) ([]OKEClusterSummary, error) {
	var out []OKEClusterSummary
	err := o.withSession(ctx, t, func(s ociSession) error {
		names, order, err := o.compartmentsOf(ctx, s, t)
		if err != nil {
			return err
		}
		type found struct {
			region string
			node   map[string]any
		}
		var all []found
		var failure error
		succeeded := 0
		for _, region := range t.Regions {
			err := func() error {
				inRegion, err := o.searchedCompartments(ctx, s, region)
				if err != nil {
					return err
				}
				if inRegion == nil {
					inRegion = order
				}
				ids := distinct(append(append([]string{}, inRegion...), t.CompartmentID))
				if len(ids) > ociMaxCompartments {
					ids = ids[:ociMaxCompartments]
				}
				for _, id := range ids {
					nodes, err := o.listClustersIn(ctx, s, region, id)
					if err != nil {
						return err
					}
					for _, n := range nodes {
						all = append(all, found{region, n})
					}
				}
				return nil
			}()
			switch {
			case err == nil:
				succeeded++
			case errors.Is(err, ErrOCIAccessDenied):
				if failure == nil {
					failure = err
				}
			case errors.Is(err, ErrOCIUnreachable):
				// 구독했지만 Kukie 가 닿지 못하는 리전(정부·전용 리전 등)은 건너뛴다
				o.logger.WarnContext(ctx, "OCI 리전에서 OKE 를 찾지 못했습니다", "region", region)
				if failure == nil {
					failure = err
				}
			default:
				return err
			}
		}
		if succeeded == 0 && failure != nil {
			return failure
		}
		seen := map[string]bool{}
		out = []OKEClusterSummary{}
		for _, f := range all {
			id := str(f.node, "id")
			if seen[id] {
				continue
			}
			seen[id] = true
			compartment := str(f.node, "compartmentId")
			summary := OKEClusterSummary{ID: id, Name: str(f.node, "name"), Region: f.region, CompartmentID: compartment,
				CompartmentName: names[compartment], KubernetesVersion: nilIfEmpty(str(f.node, "kubernetesVersion")),
				PublicEndpoint: str(obj(f.node, "endpoints"), "publicEndpoint") != "", LifecycleState: str(f.node, "lifecycleState")}
			out = append(out, summary)
		}
		sort.SliceStable(out, func(i, j int) bool {
			if out[i].Region != out[j].Region {
				return out[i].Region < out[j].Region
			}
			return out[i].Name < out[j].Name
		})
		return nil
	})
	return out, err
}

// DescribeCluster 는 그 OKE 의 이름·API 주소·CA 다. 없거나 범위 밖이면 OKE_CLUSTER_NOT_FOUND, ACTIVE 가 아니면 OKE_CLUSTER_NOT_READY.
func (o *OCIGateway) DescribeCluster(ctx context.Context, t OCITarget, region, clusterID string) (OKEEndpoint, error) {
	var out OKEEndpoint
	err := o.withSession(ctx, t, func(s ociSession) error {
		base := regional(o.endpoints.ContainerEngine, region) + "/20180222/clusters/" + url.QueryEscape(clusterID)
		_, raw, err := o.call(ctx, s, http.MethodGet, base, nil, ociJSON)
		if errors.Is(err, ErrOCIAccessDenied) {
			// OCI 는 권한이 없어도 없는 것과 같게 404(NotAuthorizedOrNotFound)를 준다
			return ErrOKEClusterNotFound
		}
		if err != nil {
			return err
		}
		cluster := parseJSON(raw)
		if str(cluster, "lifecycleState") != ociActive {
			return ErrOKEClusterNotReady
		}
		kind := "PRIVATE_ENDPOINT"
		if str(obj(cluster, "endpoints"), "publicEndpoint") != "" {
			kind = "PUBLIC_ENDPOINT"
		}
		body := []byte(`{"tokenVersion":"2.0.0","endpoint":"` + kind + `"}`)
		// kubeconfig 는 JSON 이 아니라 YAML 로 온다. Accept 를 application/json 으로 두면 OCI 가 406 을 준다
		_, kubeconfig, err := o.call(ctx, s, http.MethodPost, base+"/kubeconfig/content", body, "*/*")
		if err != nil {
			return err
		}
		server, ca, err := o.serverAndCA(ctx, kubeconfig)
		if err != nil {
			return err
		}
		out = OKEEndpoint{Name: str(cluster, "name"), APIServer: server, CAData: ca}
		return nil
	})
	return out, err
}

// serverAndCA 는 CreateKubeconfig 가 준 kubeconfig 에서 API 주소와 CA 만 읽는다 (사용자 칸의 exec 는 쓰지 않는다).
func (o *OCIGateway) serverAndCA(ctx context.Context, kubeconfig []byte) (string, string, error) {
	var doc struct {
		Clusters []struct {
			Cluster map[string]any `yaml:"cluster"`
		} `yaml:"clusters"`
	}
	_ = yaml.Unmarshal(kubeconfig, &doc)
	var server, ca string
	if len(doc.Clusters) > 0 {
		server, _ = doc.Clusters[0].Cluster["server"].(string)
		ca, _ = doc.Clusters[0].Cluster["certificate-authority-data"].(string)
	}
	if strings.TrimSpace(server) == "" || strings.TrimSpace(ca) == "" {
		o.logger.WarnContext(ctx, "OKE kubeconfig 에서 주소나 CA 를 읽지 못했습니다")
		return "", "", ErrOCIUnreachable
	}
	return server, ca, nil
}

// compartmentsOf 는 범위 안 컴파트먼트(id → 이름)와 그 순서다. 테넌시 전체면 한 번에, 컴파트먼트 하나면 아래로 차례로 연다.
// 못 읽으면 그때까지 읽은 것(적어도 범위 하나)만 본다. 세션 거절은 그대로 올린다.
func (o *OCIGateway) compartmentsOf(ctx context.Context, s ociSession, t OCITarget) (map[string]*string, []string, error) {
	names := map[string]*string{t.CompartmentID: nil}
	order := []string{t.CompartmentID}
	base := regional(o.endpoints.Identity, t.HomeRegion) + "/20160918/compartments"
	err := func() error {
		_, raw, err := o.call(ctx, s, http.MethodGet, base+"/"+url.QueryEscape(t.CompartmentID), nil, ociJSON)
		if err != nil {
			return err
		}
		names[t.CompartmentID] = nilIfEmpty(str(parseJSON(raw), "name"))
		queue := []string{t.CompartmentID}
		for len(queue) > 0 && len(names) < ociMaxCompartments {
			parent := queue[0]
			queue = queue[1:]
			subtree := parent == t.TenancyID
			query := "compartmentId=" + url.QueryEscape(parent) + "&accessLevel=ACCESSIBLE&lifecycleState=ACTIVE&limit=" + strconv.Itoa(ociPageLimit)
			if subtree {
				query += "&compartmentIdInSubtree=true"
			}
			children, err := o.pages(ctx, s, base, query)
			if err != nil {
				return err
			}
			for _, child := range children {
				id := str(child, "id")
				if _, ok := names[id]; id == "" || ok {
					continue
				}
				names[id] = nilIfEmpty(str(child, "name"))
				order = append(order, id)
				if !subtree {
					queue = append(queue, id)
				}
			}
		}
		return nil
	}()
	if errors.Is(err, errSessionRejected) {
		return nil, nil, err
	}
	var appErr *apperr.Error
	if errors.As(err, &appErr) {
		o.logger.WarnContext(ctx, "OCI 컴파트먼트 목록을 읽지 못했습니다", "reason", appErr.Code)
	} else if err != nil {
		return nil, nil, err
	}
	return names, order, nil
}

// searchedCompartments 는 리소스 검색으로 이 리전에서 OKE 가 있는 컴파트먼트만 고른다. 검색이 안 되면 nil(모든 컴파트먼트를 본다).
func (o *OCIGateway) searchedCompartments(ctx context.Context, s ociSession, region string) ([]string, error) {
	body := []byte(`{"type":"Structured","query":"query ClustersCluster resources","matchingContextType":"NONE"}`)
	_, raw, err := o.call(ctx, s, http.MethodPost, regional(o.endpoints.Query, region)+"/20180409/resources?limit="+strconv.Itoa(ociPageLimit), body, ociJSON)
	if errors.Is(err, errSessionRejected) {
		return nil, err
	}
	var appErr *apperr.Error
	if errors.As(err, &appErr) {
		o.logger.WarnContext(ctx, "OCI 리소스 검색을 쓰지 못했습니다", "region", region, "reason", appErr.Code)
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	node := parseJSON(raw)
	if node == nil {
		return nil, nil
	}
	ids := []string{}
	items, _ := node["items"].([]any)
	for _, item := range items {
		m, _ := item.(map[string]any)
		if id := str(m, "compartmentId"); id != "" {
			ids = append(ids, id)
		}
	}
	return distinct(ids), nil
}

func (o *OCIGateway) listClustersIn(ctx context.Context, s ociSession, region, compartmentID string) ([]map[string]any, error) {
	return o.pages(ctx, s, regional(o.endpoints.ContainerEngine, region)+"/20180222/clusters",
		"compartmentId="+url.QueryEscape(compartmentID)+"&lifecycleState="+ociActive+"&limit="+strconv.Itoa(ociPageLimit))
}

// pages 는 opc-next-page 를 따라 10쪽까지 읽는다.
func (o *OCIGateway) pages(ctx context.Context, s ociSession, base, query string) ([]map[string]any, error) {
	items := []map[string]any{}
	page := ""
	for range ociMaxPages {
		u := base + "?" + query
		if page != "" {
			u += "&page=" + url.QueryEscape(page)
		}
		header, raw, err := o.call(ctx, s, http.MethodGet, u, nil, ociJSON)
		if err != nil {
			return nil, err
		}
		var list []any
		if json.Unmarshal(raw, &list) == nil {
			for _, v := range list {
				if m, ok := v.(map[string]any); ok {
					items = append(items, m)
				}
			}
		}
		if page = header.Get("opc-next-page"); page == "" {
			return items, nil
		}
	}
	return items, nil
}

// call 은 세션 키로 서명해 부른다. 2xx 만 받고, 401 은 세션 거절, 403·404 는 접근 거부, 그 밖은 닿지 못함이다.
func (o *OCIGateway) call(ctx context.Context, s ociSession, method, rawURL string, body []byte, accept string) (http.Header, []byte, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, nil, err
	}
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, reader)
	if err != nil {
		return nil, nil, err
	}
	headers, err := ociSignedHeaders(s.token, s.key, method, u, o.now(), body)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Accept", accept)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, raw, err := o.send(req)
	if err != nil {
		return nil, nil, err
	}
	switch {
	case res.StatusCode/100 == 2:
		return res.Header, raw, nil
	case res.StatusCode == http.StatusUnauthorized:
		return nil, nil, errSessionRejected
	case res.StatusCode == http.StatusForbidden || res.StatusCode == http.StatusNotFound:
		return nil, nil, ErrOCIAccessDenied
	default:
		o.logger.WarnContext(ctx, "OCI API 가 실패했습니다", "status", res.StatusCode, "path", u.EscapedPath())
		return nil, nil, ErrOCIUnreachable
	}
}

// ociResponse 는 다 읽은 답이다.
type ociResponse struct {
	StatusCode int
	Header     http.Header
}

func (o *OCIGateway) send(req *http.Request) (ociResponse, []byte, error) {
	res, err := o.http.Do(req)
	if err != nil {
		o.logger.WarnContext(req.Context(), "OCI 에 닿지 못했습니다", "host", req.URL.Hostname(), "err", err)
		return ociResponse{}, nil, ErrOCIUnreachable
	}
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil {
		return ociResponse{}, nil, ErrOCIUnreachable
	}
	return ociResponse{StatusCode: res.StatusCode, Header: res.Header}, raw, nil
}

func parseJSON(raw []byte) map[string]any {
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return nil
	}
	return m
}

// str 은 Kotlin JsonNode.path(name).str() 이다: 글자가 아니면 "".
func str(m map[string]any, name string) string {
	s, _ := m[name].(string)
	return s
}

func obj(m map[string]any, name string) map[string]any {
	o, _ := m[name].(map[string]any)
	return o
}

func nilIfEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func distinct(values []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, v := range values {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

// okeToken 은 `GET https://containerengine.<리전>.oraclecloud.com/cluster_request/<클러스터 OCID>` 에 세션 키로 서명하고,
// 그 authorization·date 를 질의 문자열로 붙인 주소를 base64url(패딩 있음)로 적는다 (Kotlin OkeTokenSigner). OKE 는 date 에서 몇 분 동안만 받는다.
func okeToken(sessionToken string, key *rsa.PrivateKey, region, clusterID string, now time.Time) (string, error) {
	u := "https://containerengine." + region + ".oraclecloud.com/cluster_request/" + clusterID
	parsed, err := url.Parse(u)
	if err != nil {
		return "", err
	}
	date, authorization, err := ociSign(sessionToken, key, http.MethodGet, parsed, now)
	if err != nil {
		return "", err
	}
	// requests 의 urlencode(quote_plus) 와 같다: 공백은 +, 나머지는 %XX
	full := u + "?authorization=" + url.QueryEscape(authorization) + "&date=" + url.QueryEscape(date)
	return base64.URLEncoding.EncodeToString([]byte(full)), nil
}

// ociSign 은 본문 없는 요청의 OCI API 서명이다.
func ociSign(sessionToken string, key *rsa.PrivateKey, method string, u *url.URL, now time.Time) (date, authorization string, err error) {
	h, err := ociSignedHeaders(sessionToken, key, method, u, now, nil)
	return h["date"], h["authorization"], err
}

// ociSignedHeaders 는 요청에 붙일 헤더다 (Kotlin OciRequestSigner, OCI SDK 의 SecurityTokenSigner). keyId 는 `ST$<세션 토큰>`,
// 본문 없는 요청은 `date (request-target) host`, 본문 있는 요청은 거기에 `content-length content-type x-content-sha256` 을 더한다.
// host·content-length 는 HTTP 클라이언트가 같은 값으로 붙인다.
func ociSignedHeaders(sessionToken string, key *rsa.PrivateKey, method string, u *url.URL, now time.Time, body []byte) (map[string]string, error) {
	date := now.UTC().Format(http.TimeFormat) // EEE, dd MMM yyyy HH:mm:ss GMT
	target := u.EscapedPath()
	if target == "" {
		target = "/"
	}
	if u.RawQuery != "" {
		target += "?" + u.RawQuery
	}
	names := []string{"date", "(request-target)", "host"}
	values := map[string]string{"date": date, "(request-target)": strings.ToLower(method) + " " + target, "host": u.Host}
	if body != nil {
		sum := sha256.Sum256(body)
		values["content-length"] = strconv.Itoa(len(body))
		values["content-type"] = ociJSON
		values["x-content-sha256"] = base64.StdEncoding.EncodeToString(sum[:])
		names = append(names, "content-length", "content-type", "x-content-sha256")
	}
	lines := make([]string, len(names))
	for i, n := range names {
		lines[i] = n + ": " + values[n]
	}
	digest := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		return nil, err
	}
	out := map[string]string{"date": date, "authorization": `Signature algorithm="rsa-sha256",headers="` + strings.Join(names, " ") +
		`",keyId="ST$` + sessionToken + `",` + `signature="` + base64.StdEncoding.EncodeToString(signature) + `",version="1"`}
	if body != nil {
		out["content-type"] = values["content-type"]
		out["x-content-sha256"] = values["x-content-sha256"]
	}
	return out, nil
}

func nonEmpty(values ...string) []string {
	var out []string
	for _, v := range values {
		if v != "" {
			out = append(out, v)
		}
	}
	return out
}
