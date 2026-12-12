package oidc

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

// 고객 역할의 신뢰 조건에 들어가는 값 (kukie-infra 고객 템플릿 v7 과 맞춘다).
const (
	Audience      = "sts.amazonaws.com" // aud
	SubjectPrefix = "kukie:team:"       // sub = kukie:team:<팀 ID>
	jwksPath      = "jwks.json"
)

// 한 값만 있는 aud 를 배열 대신 문자열로 쓴다 (jjwt audience().single 과 같다).
// golang-jwt 의 패키지 전역 값이라 요청 중에 바꾸지 않고 여기서 한 번만 정한다. 이 서버의 다른 토큰에는 aud 가 없다.
func init() { jwt.MarshalSingleStringAsArray = false }

// Issuer 는 팀별 발급자다 (Kotlin KukieOidcIssuer).
type Issuer struct {
	base string // 예: https://durokukie.com/oidc
	keys *Keys
	// ociKeys 는 OCI 에 낼 토큰만 따로 서명하는 키다 (CLUSTER_OCI_SIGNINGKEY). nil 이면 keys 로 서명한다.
	ociKeys *Keys
	// ociCertificate 는 고객 신뢰 설정에 올릴 인증서(base64 DER)다. CERTIFICATE 방식이 아니면 "".
	ociCertificate string
	lifetime       time.Duration
	now            func() time.Time
}

// NewIssuer 를 만든다. base 는 발급자 주소의 앞부분이다 (끝의 / 는 뗀다).
func NewIssuer(base string, keys *Keys, lifetime time.Duration) *Issuer {
	return &Issuer{base: strings.TrimRight(base, "/"), keys: keys, lifetime: lifetime, now: time.Now}
}

// URL 은 그 팀의 발급자 주소다. 고객 계정의 OIDC 공급자는 주소마다 하나라, 한 계정에 두 팀을 연결해도 겹치지 않는다.
func (i *Issuer) URL(teamID uuid.UUID) string { return i.base + "/" + teamID.String() }

// Subject 는 그 팀 토큰의 sub 다.
func Subject(teamID uuid.UUID) string { return SubjectPrefix + teamID.String() }

// WithOCIKeys 는 OCI 토큰 교환에 낼 토큰을 따로 서명할 키를 둔다 (Kotlin cluster.oci.signing-key).
// OCI 가 ES256 을 받지 않으면 RSA 키를 넣는다. 그 공개 키도 JWKS·discovery 에 실린다.
func (i *Issuer) WithOCIKeys(k *Keys) *Issuer {
	i.ociKeys = k
	return i
}

// WithOCICertificate 는 고객 테넌시의 신뢰 설정이 공개 키를 JWKS 주소 대신 인증서로 받게 한다 (Kotlin cluster.oci.trust-key-mode=CERTIFICATE).
// 인증서가 OCI 토큰 서명 키와 짝이 아니면 뜨지 않는다 — 고객 신뢰 설정에 올려도 토큰 교환이 모두 실패한다.
func (i *Issuer) WithOCICertificate(certificatePEM string) error {
	block, _ := pem.Decode([]byte(certificatePEM))
	if block == nil {
		return errors.New("cluster.oci.signing-certificate 를 읽지 못했다 (X.509 PEM 이어야 한다)")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return fmt.Errorf("cluster.oci.signing-certificate 를 읽지 못했다 (X.509 PEM 이어야 한다): %w", err)
	}
	keys := i.keys
	if i.ociKeys != nil {
		keys = i.ociKeys
	}
	want, err1 := x509.MarshalPKIXPublicKey(keys.signer.Public())
	got, err2 := x509.MarshalPKIXPublicKey(cert.PublicKey)
	if err1 != nil || err2 != nil || !bytes.Equal(want, got) {
		return errors.New("cluster.oci.signing-certificate 의 공개 키가 OCI 토큰 서명 키와 다르다")
	}
	i.ociCertificate = base64.StdEncoding.EncodeToString(cert.Raw)
	return nil
}

// OCIPublicCertificate 는 고객 테넌시의 신뢰 설정에 올릴 인증서(base64 DER)다. CERTIFICATE 방식이 아니면 "".
func (i *Issuer) OCIPublicCertificate() string { return i.ociCertificate }

// JWKSURL 은 그 팀 발급자의 JWKS 주소다.
func (i *Issuer) JWKSURL(teamID uuid.UUID) string { return i.URL(teamID) + "/" + jwksPath }

// IssueForOCI 는 OCI 토큰 교환(Identity Propagation Trust)에 낼 토큰이다. 대상(aud)은 고객의 identity domain 주소다.
func (i *Issuer) IssueForOCI(teamID uuid.UUID, domainURL string) (string, error) {
	if i.ociKeys != nil {
		return i.signWith(i.ociKeys, teamID, domainURL)
	}
	return i.sign(teamID, domainURL)
}

// publicJWKS 는 OIDC 키와 OCI 키의 공개 키다 (kid 가 같으면 하나만).
func (i *Issuer) publicJWKS() []JWK {
	out := append([]JWK{}, i.keys.Public()...)
	if i.ociKeys != nil {
		for _, j := range i.ociKeys.Public() {
			if !i.keys.has(j.Kid) {
				out = append(out, j)
			}
		}
	}
	return out
}

// Issue 는 AWS 역할을 맡을 때 낼 토큰을 만든다. 역할을 맡을 때마다 새로 만들고, 유효 시간은 lifetime(기본 5분)이다.
func (i *Issuer) Issue(teamID uuid.UUID) (string, error) {
	return i.sign(teamID, Audience)
}

func (i *Issuer) sign(teamID uuid.UUID, audience string) (string, error) {
	return i.signWith(i.keys, teamID, audience)
}

func (i *Issuer) signWith(keys *Keys, teamID uuid.UUID, audience string) (string, error) {
	now := i.now()
	claims := jwt.RegisteredClaims{
		Issuer:    i.URL(teamID),
		Subject:   Subject(teamID),
		Audience:  jwt.ClaimStrings{audience},
		IssuedAt:  jwt.NewNumericDate(now),
		NotBefore: jwt.NewNumericDate(now),
		ExpiresAt: jwt.NewNumericDate(now.Add(i.lifetime)),
		ID:        uuid.NewString(),
	}
	var method jwt.SigningMethod
	switch keys.signer.(type) {
	case *ecdsa.PrivateKey:
		method = jwt.SigningMethodES256
	case *rsa.PrivateKey:
		method = jwt.SigningMethodRS256
	default:
		return "", errors.New("서명 키 종류를 모른다")
	}
	tok := jwt.NewWithClaims(method, claims)
	tok.Header["kid"] = keys.kid
	return tok.SignedString(keys.signer)
}

// Discovery 는 <발급자>/.well-known/openid-configuration 본문이다.
// AWS 는 issuer 가 토큰의 iss 와 같고 jwks_uri 가 https 이기를 요구한다.
type Discovery struct {
	Issuer          string   `json:"issuer"`
	JWKSURI         string   `json:"jwks_uri"`
	ResponseTypes   []string `json:"response_types_supported"`
	SubjectTypes    []string `json:"subject_types_supported"`
	SigningAlgs     []string `json:"id_token_signing_alg_values_supported"`
	ClaimsSupported []string `json:"claims_supported"`
}

// JWKS 는 공개 키 묶음 본문이다.
type JWKS struct {
	Keys []JWK `json:"keys"`
}

func (i *Issuer) discovery(teamID uuid.UUID) Discovery {
	issuer := i.URL(teamID)
	return Discovery{
		Issuer: issuer, JWKSURI: issuer + "/" + jwksPath,
		ResponseTypes: []string{"id_token"}, SubjectTypes: []string{"public"},
		SigningAlgs:     algsOf(i.publicJWKS()),
		ClaimsSupported: []string{"iss", "sub", "aud", "iat", "nbf", "exp", "jti"},
	}
}

// ---- 공개 경로 (인증 없음) ----

// 키를 교체할 때 새 공개 키가 금방 보이도록 캐시를 짧게 둔다 (Spring CacheControl.maxAge(5분).cachePublic()).
const cacheControl = "max-age=300, public"

type pathInput struct {
	// 이름을 teamId 로 두지 않는다 — 팀 권한 검사 대상이 아닌 공개 경로다.
	// 팀이 있는지는 확인하지 않는다: 어느 경로든 같은 공개 키라, 팀이 있는지 알려 주지 않는 편이 낫다.
	IssuerTeamID string `path:"issuerTeamId" format:"uuid"`
}

type discoveryOutput struct {
	CacheControl string `header:"Cache-Control"`
	Body         Discovery
}

type jwksOutput struct {
	CacheControl string `header:"Cache-Control"`
	Body         JWKS
}

// Register 는 공개 경로 둘을 올린다 (httpapi.Module).
func (i *Issuer) Register(api huma.API) {
	huma.Register(api, huma.Operation{
		OperationID: "oidc-discovery", Method: http.MethodGet, Tags: []string{"oidc"},
		Path:    "/oidc/{issuerTeamId}/.well-known/openid-configuration",
		Summary: "AWS STS 가 토큰 서명을 확인하러 오는 discovery. 인증 없음",
	}, func(_ context.Context, in *pathInput) (*discoveryOutput, error) {
		id, err := uuid.Parse(in.IssuerTeamID)
		if err != nil {
			return nil, huma.Error400BadRequest("")
		}
		return &discoveryOutput{CacheControl: cacheControl, Body: i.discovery(id)}, nil
	})
	huma.Register(api, huma.Operation{
		OperationID: "oidc-jwks", Method: http.MethodGet, Tags: []string{"oidc"},
		Path:    "/oidc/{issuerTeamId}/" + jwksPath,
		Summary: "공개 키 묶음 (모든 팀이 같다). 인증 없음",
	}, func(_ context.Context, _ *pathInput) (*jwksOutput, error) {
		return &jwksOutput{CacheControl: cacheControl, Body: JWKS{Keys: i.publicJWKS()}}, nil
	})
}

// algsOf 는 공개 키들의 알고리즘이다 (처음 나온 순서, 겹치지 않게).
func algsOf(keys []JWK) []string {
	var out []string
	seen := map[string]bool{}
	for _, j := range keys {
		if j.Alg != "" && !seen[j.Alg] {
			seen[j.Alg] = true
			out = append(out, j.Alg)
		}
	}
	return out
}
