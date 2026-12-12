package oidc

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func pkcs8PEM(t *testing.T, key any) string {
	der, err := x509.MarshalPKCS8PrivateKey(key)
	require.NoError(t, err)
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
}

func spkiPEM(t *testing.T, pub any) string {
	der, err := x509.MarshalPKIXPublicKey(pub)
	require.NoError(t, err)
	return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
}

// RFC 7638 3.1 의 예시 RSA 키와 그 지문
func TestThumbprintMatchesRFC7638(t *testing.T) {
	n := "0vx7agoebGcQSuuPiLJXZptN9nndrQmbXEps2aiAFbWhM78LhWx4cbbfAAtVT86zwu1RK7aPFFxuhDR1L6tSoc_BJECPebWKRXjBZCiFV4n3oknjhMstn64tZ_2W-5JsGY4Hc5n9yBXArwl93lqt7_RN5w6Cf0h4QyQ5v-65YGjQR0_FDW2QvzqY368QQMicAtaSqzs8KJZgnYb9c7d0zgdAZHzu6qMQvRL5hajrn1n91CbOpbISD08qNLyrdkt-bFTWhAI4vMQFh6WeZu0fM4lFd2NcRwr3XPksINHaQ-G_xBniIqbw0Ls1jF44-csFCur-kEgU8awapJzKnqDKgw"
	j := JWK{Kty: "RSA", N: n, E: "AQAB"}
	assert.Equal(t, "NzbLsXh8uDCcd-6MNwXF4W_7noWXFZAfHkxZsRGC9Xs", thumbprint(j))
}

func TestParseKeys(t *testing.T) {
	ec, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	rsaKey, _ := rsa.GenerateKey(rand.Reader, 2048)
	next, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)

	k, err := ParseKeys(pkcs8PEM(t, ec), spkiPEM(t, &next.PublicKey)+spkiPEM(t, &ec.PublicKey))
	require.NoError(t, err)
	assert.Equal(t, "ES256", k.alg)
	require.Len(t, k.Public(), 2, "서명 키 + 교체용 공개 키, 같은 키는 한 번만")
	assert.Equal(t, k.kid, k.Public()[0].Kid, "서명 키의 공개 키가 맨 앞")
	assert.Equal(t, "sig", k.Public()[0].Use)
	assert.Equal(t, []string{"ES256"}, algsOf(k.Public()))

	r, err := ParseKeys(pkcs8PEM(t, rsaKey), "")
	require.NoError(t, err)
	assert.Equal(t, "RS256", r.alg)

	small, _ := rsa.GenerateKey(rand.Reader, 1024)
	p384, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	for _, bad := range []string{"", "not pem", pkcs8PEM(t, small), pkcs8PEM(t, p384)} {
		_, err := ParseKeys(bad, "")
		assert.Error(t, err)
	}
}

func TestIssueAndVerifyWithJWKS(t *testing.T) {
	ec, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	k, err := ParseKeys(pkcs8PEM(t, ec), "")
	require.NoError(t, err)
	iss := NewIssuer("https://dev.durokukie.com/oidc/", k, 5*time.Minute)
	teamID := uuid.New()

	tok, err := iss.Issue(teamID)
	require.NoError(t, err)

	// AWS 가 하는 것처럼 JWKS 의 공개 키(kid 로 찾음)로 확인한다
	keyFor := func(t2 *jwt.Token) (any, error) {
		for _, j := range k.Public() {
			if j.Kid == t2.Header["kid"] {
				x, _ := base64.RawURLEncoding.DecodeString(j.X)
				y, _ := base64.RawURLEncoding.DecodeString(j.Y)
				return ecdsa.ParseUncompressedPublicKey(elliptic.P256(), append(append([]byte{4}, x...), y...))
			}
		}
		return nil, jwt.ErrTokenUnverifiable
	}
	var claims jwt.MapClaims
	_, err = jwt.ParseWithClaims(tok, &claims, keyFor, jwt.WithValidMethods([]string{"ES256"}),
		jwt.WithIssuer("https://dev.durokukie.com/oidc/"+teamID.String()), jwt.WithAudience("sts.amazonaws.com"))
	require.NoError(t, err)
	assert.Equal(t, "kukie:team:"+teamID.String(), claims["sub"])
	assert.Equal(t, "sts.amazonaws.com", claims["aud"], "aud 는 배열이 아니라 문자열")
	assert.NotEmpty(t, claims["jti"])
	assert.InDelta(t, 300, claims["exp"].(float64)-claims["iat"].(float64), 1)
	assert.Equal(t, claims["iat"], claims["nbf"])

	d := iss.discovery(teamID)
	assert.Equal(t, "https://dev.durokukie.com/oidc/"+teamID.String(), d.Issuer, "discovery 의 issuer 는 토큰의 iss 와 같아야 한다")
	assert.Equal(t, d.Issuer+"/jwks.json", d.JWKSURI)
	assert.Equal(t, []string{"ES256"}, d.SigningAlgs)
}

// OCI 키를 따로 두면 OCI 토큰만 그 키로 서명하고, 두 공개 키를 JWKS·discovery 에 함께 낸다 (Kotlin KukieOidcIssuer).
func TestIssuerOCIKeys(t *testing.T) {
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	der, err := x509.MarshalPKCS8PrivateKey(rsaKey)
	require.NoError(t, err)
	ociKeys, err := ParseKeys(string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})), "")
	require.NoError(t, err)
	main := Ephemeral()
	issuer := NewIssuer("https://kukie.test/oidc", main, 5*time.Minute).WithOCIKeys(ociKeys)
	team := uuid.New()

	oci, err := issuer.IssueForOCI(team, "https://idcs-1.identity.oraclecloud.com")
	require.NoError(t, err)
	header, claims := decodeJWT(t, oci)
	assert.Equal(t, "RS256", header["alg"])
	assert.Equal(t, ociKeys.kid, header["kid"])
	assert.Equal(t, "https://idcs-1.identity.oraclecloud.com", claims["aud"])
	assert.Equal(t, "kukie:team:"+team.String(), claims["sub"])

	aws, err := issuer.Issue(team)
	require.NoError(t, err)
	header, _ = decodeJWT(t, aws)
	assert.Equal(t, "ES256", header["alg"], "AWS 토큰은 원래 키로")

	assert.Len(t, issuer.publicJWKS(), 2)
	assert.Equal(t, []string{"ES256", "RS256"}, issuer.discovery(team).SigningAlgs)

	plain, err := NewIssuer("https://kukie.test/oidc", main, 5*time.Minute).IssueForOCI(team, "https://idcs-1")
	require.NoError(t, err)
	header, _ = decodeJWT(t, plain)
	assert.Equal(t, "ES256", header["alg"], "OCI 키가 없으면 원래 키로")
}

func decodeJWT(t *testing.T, token string) (header, claims map[string]any) {
	parts := strings.Split(token, ".")
	require.Len(t, parts, 3)
	for i, out := range []*map[string]any{&header, &claims} {
		raw, err := base64.RawURLEncoding.DecodeString(parts[i])
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(raw, out))
	}
	return header, claims
}
