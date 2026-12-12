package cluster

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/durokukie/kukie-api/internal/store"
)

// Kotlin HttpClusterApi 의 규칙을 진짜 TLS 가짜 API 서버로 본다 (Kotlin 에는 이 클래스 단독 시험이 없다).
func TestHTTPAPI(t *testing.T) {
	var gotAuth []string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = append(gotAuth, r.Header.Get("Authorization"))
		switch r.URL.Path {
		case "/api/v1/namespaces":
			_, _ = w.Write([]byte(`{"items":[]}`))
		case "/big":
			_, _ = w.Write([]byte(strings.Repeat("x", apiBodyLimit+1)))
		case "/redirect":
			http.Redirect(w, r, "https://example.com/steal", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	cipher, err := NewCipher(testKey)
	require.NoError(t, err)
	sealed, err := cipher.Encrypt(map[string]string{"token": "abc"})
	require.NoError(t, err)
	ca := base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}))
	cluster := store.TblCluster{Provider: "GENERIC", ApiServer: server.URL + "/", CaData: &ca, Credential: sealed}
	api := NewHTTPAPI(cipher, NewAddressChecker(true), map[string]TokenSource{"OKE": fixedToken("oke-token")})
	ctx := context.Background()

	get := func(c store.TblCluster, path string) (APIResponse, error) {
		var res APIResponse
		err := api.Read(ctx, c, func(s Session) error {
			var err error
			res, err = s.Get(ctx, path)
			return err
		})
		return res, err
	}

	t.Run("등록한 CA 로 서버를 확인하고 토큰을 Bearer 로 보낸다", func(t *testing.T) {
		res, err := get(cluster, "/api/v1/namespaces")
		require.NoError(t, err)
		assert.Equal(t, APIResponse{Status: 200, Body: `{"items":[]}`}, res)
		assert.Equal(t, "Bearer abc", gotAuth[len(gotAuth)-1])
		res, err = get(cluster, "/nope")
		require.NoError(t, err)
		assert.Equal(t, 404, res.Status, "상태 코드는 오류가 아니라 답으로 준다")
	})

	t.Run("다른 CA 면 붙지 않는다", func(t *testing.T) {
		// httptest 의 TLS 서버들은 같은 내장 인증서를 쓰므로 따로 만든 인증서를 CA 로 준다
		otherCA, _ := selfSigned(t, "other-ca")
		wrong := base64.StdEncoding.EncodeToString(otherCA)
		c := cluster
		c.CaData = &wrong
		_, err := get(c, "/api/v1/namespaces")
		var unknown x509.UnknownAuthorityError
		assert.ErrorAs(t, err, &unknown)
		_, err = get(store.TblCluster{Provider: "GENERIC", ApiServer: server.URL, Credential: cluster.Credential}, "/api/v1/namespaces")
		assert.ErrorAs(t, err, &unknown, "CA 가 없으면 시스템이 믿는 공인 인증서로만 확인한다")
	})

	t.Run("다른 곳으로 보내는 답은 따라가지 않는다", func(t *testing.T) {
		res, err := get(cluster, "/redirect")
		require.NoError(t, err)
		assert.Equal(t, http.StatusFound, res.Status)
	})

	t.Run("1MiB 넘는 답은 오류", func(t *testing.T) {
		_, err := get(cluster, "/big")
		assert.ErrorContains(t, err, "너무 큽니다")
	})

	t.Run("TLS 검증을 끈 클러스터, 사설 주소, EKS·OKE 는 붙지 않는다", func(t *testing.T) {
		calls := len(gotAuth)
		insecure := cluster
		insecure.Insecure = true
		_, err := get(insecure, "/api/v1/namespaces")
		assert.ErrorContains(t, err, "TLS 검증을 끈")

		err = NewHTTPAPI(cipher, NewAddressChecker(false), nil).Read(ctx, cluster, func(Session) error { return nil })
		assert.Error(t, err, "127.0.0.1 은 로컬을 허용하지 않으면 막힌다")

		eks := cluster
		eks.Provider = "EKS"
		_, err = get(eks, "/api/v1/namespaces")
		assert.ErrorIs(t, err, ErrNoTokenSource)
		assert.Len(t, gotAuth, calls, "어느 경우도 요청을 보내지 않는다")
	})

	t.Run("EKS·OKE 는 그때 만든 토큰으로 붙는다", func(t *testing.T) {
		oke := cluster
		oke.Provider = "OKE"
		_, err := get(oke, "/api/v1/namespaces")
		require.NoError(t, err)
		assert.Equal(t, "Bearer oke-token", gotAuth[len(gotAuth)-1])
	})

	t.Run("클라이언트 인증서가 있으면 mTLS 로 붙는다", func(t *testing.T) {
		mtls := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if len(r.TLS.PeerCertificates) == 0 {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte("hi " + r.TLS.PeerCertificates[0].Subject.CommonName))
		}))
		mtls.TLS = &tls.Config{ClientAuth: tls.RequireAnyClientCert}
		mtls.StartTLS()
		defer mtls.Close()
		mca := base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: mtls.Certificate().Raw}))
		certPEM, keyPEM := selfSigned(t, "kukie-user")
		creds, err := cipher.Encrypt(map[string]string{
			"client_certificate_data": base64.StdEncoding.EncodeToString(certPEM), "client_key_data": base64.StdEncoding.EncodeToString(keyPEM),
		})
		require.NoError(t, err)

		res, err := get(store.TblCluster{Provider: "GENERIC", ApiServer: mtls.URL, CaData: &mca, Credential: creds}, "/")
		require.NoError(t, err)
		assert.Equal(t, APIResponse{Status: 200, Body: "hi kukie-user"}, res)
	})
}

// selfSigned 는 시험용 자체 서명 인증서와 키(PEM)다.
func selfSigned(t *testing.T, cn string) (certPEM, keyPEM []byte) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: cn},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	require.NoError(t, err)
	keyDER, err := x509.MarshalECPrivateKey(key)
	require.NoError(t, err)
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
}

type fixedToken string

func (f fixedToken) Token(context.Context, store.TblCluster, map[string]string) (string, error) {
	return string(f), nil
}
