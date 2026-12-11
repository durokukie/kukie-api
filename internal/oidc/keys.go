// Package oidc 는 Kukie OIDC 발급자다 (Kotlin cluster/oidc).
//
// 고객 AWS 계정의 KukieAccess 역할을 맡을 때(sts:AssumeRoleWithWebIdentity) 우리가 서명한 토큰을 낸다.
// AWS 는 그 서명을 확인하려고 우리 discovery·JWKS 주소로 공개 키를 가지러 온다.
// 발급자 주소는 팀마다 다르고(<base>/<팀 ID>) 공개 키 묶음은 모든 팀이 같다.
//
// 이 서명 키가 새면 연결된 모든 고객 역할을 맡을 수 있다. 토큰·키를 로그에 남기지 않는다.
package oidc

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"slices"
)

// JWK 는 JWKS 에 내는 공개 키 하나다 (RFC 7517). EC 는 crv·x·y, RSA 는 n·e 를 쓴다.
type JWK struct {
	Kty string `json:"kty"`
	Crv string `json:"crv,omitempty"`
	X   string `json:"x,omitempty"`
	Y   string `json:"y,omitempty"`
	N   string `json:"n,omitempty"`
	E   string `json:"e,omitempty"`
	Alg string `json:"alg"`
	Use string `json:"use"`
	Kid string `json:"kid"`
}

// Keys 는 서명 키 하나와 JWKS 에 낼 공개 키들이다 (Kotlin OidcSigningKeys). 서명 키의 공개 키가 맨 앞이다.
type Keys struct {
	signer crypto.Signer
	alg    string // ES256 또는 RS256 (AWS STS 가 받는 알고리즘)
	kid    string
	public []JWK
}

// ParseKeys 는 PKCS#8 PEM 개인 키와(EC P-256 → ES256, RSA 2048비트 이상 → RS256),
// 키를 교체하는 동안 함께 낼 X.509 PEM 공개 키들로 만든다. additional 에는 PEM 블록 여러 개를 이어 붙여도 된다.
func ParseKeys(privatePEM, additional string) (*Keys, error) {
	block, _ := pem.Decode([]byte(privatePEM))
	if block == nil || block.Type != "PRIVATE KEY" {
		return nil, errors.New("OIDC 서명 키를 읽지 못했다 (PKCS#8 PEM, BEGIN PRIVATE KEY 여야 한다)")
	}
	key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("OIDC 서명 키를 읽지 못했다: %w", err)
	}
	signer, ok := key.(crypto.Signer)
	if !ok {
		return nil, errors.New("서명 키는 EC 또는 RSA 여야 한다")
	}
	first, err := jwkOf(signer.Public())
	if err != nil {
		return nil, err
	}
	k := &Keys{signer: signer, alg: first.Alg, kid: first.Kid, public: []JWK{first}}

	rest := []byte(additional)
	for {
		var b *pem.Block
		b, rest = pem.Decode(rest)
		if b == nil {
			break
		}
		pub, err := x509.ParsePKIXPublicKey(b.Bytes)
		if err != nil {
			return nil, fmt.Errorf("추가 공개 키를 읽지 못했다 (X.509 PEM 이어야 한다): %w", err)
		}
		j, err := jwkOf(pub)
		if err != nil {
			return nil, err
		}
		if !k.has(j.Kid) {
			k.public = append(k.public, j)
		}
	}
	return k, nil
}

// Ephemeral 은 로컬·테스트용 키다. 서버가 뜰 때마다 달라진다.
// 배포한 곳에서 쓰면 재시작·여러 파드마다 키가 달라 고객 역할을 맡지 못한다.
func Ephemeral() *Keys {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err) // 운영체제 난수가 없으면 어차피 아무것도 못 한다
	}
	j, _ := jwkOf(&priv.PublicKey)
	return &Keys{signer: priv, alg: j.Alg, kid: j.Kid, public: []JWK{j}}
}

func (k *Keys) has(kid string) bool {
	for _, j := range k.public {
		if j.Kid == kid {
			return true
		}
	}
	return false
}

// Public 은 JWKS 에 낼 공개 키들이다.
func (k *Keys) Public() []JWK { return k.public }

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// jwkOf 는 공개 키를 JWK 로 바꾸고 kid 를 지문(RFC 7638)으로 정한다. 그래서 설정에 kid 를 따로 적지 않는다.
func jwkOf(pub crypto.PublicKey) (JWK, error) {
	var j JWK
	switch p := pub.(type) {
	case *ecdsa.PublicKey:
		if p.Curve != elliptic.P256() {
			return j, errors.New("EC 서명 키는 P-256 이어야 한다")
		}
		ecdh, err := p.ECDH()
		if err != nil {
			return j, err
		}
		raw := ecdh.Bytes() // 0x04 || X(32) || Y(32)
		j = JWK{Kty: "EC", Crv: "P-256", X: b64(raw[1:33]), Y: b64(raw[33:65]), Alg: "ES256"}
	case *rsa.PublicKey:
		if p.N.BitLen() < 2048 {
			return j, errors.New("RSA 서명 키는 2048비트 이상이어야 한다")
		}
		j = JWK{Kty: "RSA", N: b64(p.N.Bytes()), E: b64(big.NewInt(int64(p.E)).Bytes()), Alg: "RS256"}
	default:
		return j, errors.New("공개 키는 EC 또는 RSA 여야 한다")
	}
	j.Use = "sig"
	j.Kid = thumbprint(j)
	return j, nil
}

// thumbprint 는 RFC 7638: 필수 필드만 사전 순으로 적은 JSON 의 SHA-256 을 base64url 로.
func thumbprint(j JWK) string {
	var canonical string
	if j.Kty == "EC" {
		canonical = fmt.Sprintf(`{"crv":%q,"kty":"EC","x":%q,"y":%q}`, j.Crv, j.X, j.Y)
	} else {
		canonical = fmt.Sprintf(`{"e":%q,"kty":"RSA","n":%q}`, j.E, j.N)
	}
	sum := sha256.Sum256([]byte(canonical))
	return b64(sum[:])
}

// algs 는 공개 키들의 알고리즘 (중복 없이, 처음 나온 순서).
func (k *Keys) algs() []string {
	var out []string
	for _, j := range k.public {
		if !slices.Contains(out, j.Alg) {
			out = append(out, j.Alg)
		}
	}
	return out
}
