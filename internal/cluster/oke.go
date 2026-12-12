package cluster

import (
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
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/durokukie/kukie-api/internal/store"
)

// OKE 세션 값 (Kotlin HttpOciAccessGateway)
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
)

// OCIIdentity 는 OCI 토큰 교환에 낼 Kukie OIDC 토큰을 만든다 (oidc.Issuer).
type OCIIdentity interface {
	IssueForOCI(teamID uuid.UUID, domainURL string) (string, error)
}

type ociSession struct {
	token     string
	key       *rsa.PrivateKey
	expiresAt time.Time
}

// OKETokens 는 `oci ce cluster generate-token` 과 같은 OKE 쿠버네티스 토큰을 만든다
// (Kotlin OciConnections.issueToken + HttpOciAccessGateway 의 세션 + OkeTokenSigner).
//
// 세션: 서버 메모리에서 만든 RSA 키의 공개 키와 그 팀의 Kukie OIDC 토큰을 고객 identity domain 에 내고 UPST 를 받는다(토큰 교환).
// 세션 키는 어디에도 저장하지 않고, 연결마다 만료 5분 전까지 다시 쓴다.
type OKETokens struct {
	queries  *store.Queries
	cipher   *Cipher
	identity OCIIdentity
	http     *http.Client
	now      func() time.Time

	mu       sync.Mutex
	sessions map[string]ociSession
}

// NewOKETokens 를 만든다.
func NewOKETokens(queries *store.Queries, cipher *Cipher, identity OCIIdentity) *OKETokens {
	return &OKETokens{queries: queries, cipher: cipher, identity: identity, now: time.Now, sessions: map[string]ociSession{},
		http: &http.Client{Timeout: ociConnectTimeout + ociReadTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			Transport: &http.Transport{DialContext: (&net.Dialer{Timeout: ociConnectTimeout}).DialContext, Proxy: http.ProxyFromEnvironment}}}
}

type ociTarget struct {
	teamID                      uuid.UUID
	domainURL, clientID, secret string
}

// cacheKey 는 비밀 대신 그 해시를 담는다.
func (t ociTarget) cacheKey() string {
	sum := sha256.Sum256([]byte(t.secret))
	return strings.Join([]string{t.teamID.String(), t.domainURL, t.clientID, hex.EncodeToString(sum[:])}, "|")
}

// Token 은 TokenSource 다. stored 는 OKE 클러스터가 credential 칸에 둔 값이다 (type=oke, tenancyId, region, clusterId).
func (o *OKETokens) Token(ctx context.Context, c store.TblCluster, stored map[string]string) (string, error) {
	if stored["type"] != "oke" {
		return "", errors.New("저장된 자격 정보가 OKE 것이 아닙니다")
	}
	tenancy, region, clusterID := stored["tenancyId"], stored["region"], stored["clusterId"]
	if tenancy == "" || region == "" || clusterID == "" {
		return "", errors.New("OKE 자격 정보가 모자랍니다")
	}
	connection, err := o.queries.GetOciConnectionByTeamAndTenancy(ctx, store.GetOciConnectionByTeamAndTenancyParams{TeamID: c.TeamID, TenancyID: tenancy})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", errors.New("오라클 계정 연결이 없습니다")
	}
	if err != nil {
		return "", err
	}
	secret, err := o.cipher.Decrypt(connection.ClientSecret)
	if err != nil {
		return "", err
	}
	s, err := o.session(ctx, ociTarget{teamID: connection.TeamID, domainURL: connection.DomainUrl, clientID: connection.ClientID, secret: secret["clientSecret"]})
	if err != nil {
		return "", err
	}
	return okeToken(s.token, s.key, region, clusterID, o.now())
}

func (o *OKETokens) session(ctx context.Context, t ociTarget) (ociSession, error) {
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
func (o *OKETokens) exchange(ctx context.Context, t ociTarget) (ociSession, error) {
	key, err := rsa.GenerateKey(rand.Reader, ociSessionKeyBits)
	if err != nil {
		return ociSession{}, err
	}
	publicDER, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		return ociSession{}, err
	}
	subject, err := o.identity.IssueForOCI(t.teamID, t.domainURL)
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
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(t.domainURL, "/")+"/oauth2/v1/token", strings.NewReader(strings.Join(form, "&")))
	if err != nil {
		return ociSession{}, err
	}
	req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(t.clientID+":"+t.secret)))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	res, err := o.http.Do(req)
	if err != nil {
		return ociSession{}, fmt.Errorf("OCI 에 닿지 못했습니다: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode >= 500 {
		return ociSession{}, fmt.Errorf("OCI 에 닿지 못했습니다: %d", res.StatusCode)
	}
	var body struct {
		Token       string `json:"token"`
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	_ = json.Unmarshal(raw, &body)
	if res.StatusCode/100 != 2 || body.Token == "" {
		reason := strings.Join(nonEmpty(body.Error, body.Description), ": ")
		if len(reason) > ociReasonMax {
			reason = reason[:ociReasonMax]
		}
		return ociSession{}, fmt.Errorf("OCI 토큰 교환이 거절되었습니다: %d %s", res.StatusCode, reason)
	}
	return ociSession{token: body.Token, key: key, expiresAt: o.expiryOf(body.Token)}, nil
}

// expiryOf 는 UPST(JWT)의 exp 다. 서명은 OCI 가 확인하므로 여기서는 exp 만 읽는다. 읽지 못하면 짧게 쓴다.
func (o *OKETokens) expiryOf(token string) time.Time {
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

// ociSign 은 본문 없는 요청의 OCI API 서명(HTTP Signatures, rsa-sha256)이다 (Kotlin OciRequestSigner, OCI SDK 의 SecurityTokenSigner).
// keyId 는 `ST$<세션 토큰>`, 서명하는 헤더는 `date (request-target) host`.
func ociSign(sessionToken string, key *rsa.PrivateKey, method string, u *url.URL, now time.Time) (date, authorization string, err error) {
	date = now.UTC().Format(http.TimeFormat) // EEE, dd MMM yyyy HH:mm:ss GMT
	target := u.EscapedPath()
	if target == "" {
		target = "/"
	}
	if u.RawQuery != "" {
		target += "?" + u.RawQuery
	}
	names := []string{"date", "(request-target)", "host"}
	values := map[string]string{"date": date, "(request-target)": strings.ToLower(method) + " " + target, "host": u.Host}
	lines := make([]string, len(names))
	for i, n := range names {
		lines[i] = n + ": " + values[n]
	}
	digest := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		return "", "", err
	}
	authorization = `Signature algorithm="rsa-sha256",headers="` + strings.Join(names, " ") + `",keyId="ST$` + sessionToken + `",` +
		`signature="` + base64.StdEncoding.EncodeToString(signature) + `",version="1"`
	return date, authorization, nil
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
