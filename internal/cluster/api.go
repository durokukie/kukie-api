package cluster

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/durokukie/kukie-api/internal/store"
)

// APIResponse 는 클러스터 Kubernetes API 의 답이다.
type APIResponse struct {
	Status int
	Body   string
}

// Session 은 한 클러스터에 붙은 동안 GET 을 보낸다. path 는 `/api/...` 처럼 슬래시로 시작하고 쿼리까지 담는다.
type Session interface {
	Get(ctx context.Context, path string) (APIResponse, error)
}

// API 는 사용자 요청 없이 서버가 클러스터의 Kubernetes API 를 읽는다 (Kotlin ClusterApi).
// 읽기(GET)만 하고, 자격증명은 서버 밖으로 나가지 않는다. 붙을 수 없는 클러스터면 오류다.
type API interface {
	Read(ctx context.Context, c store.TblCluster, fn func(Session) error) error
}

// 클러스터 API 한도 (Kotlin HttpClusterApi)
const (
	apiConnectTimeout = 5 * time.Second
	apiReadTimeout    = 20 * time.Second
	apiBodyLimit      = 1024 * 1024
)

// ErrNoTokenSource 는 그 종류(EKS·OKE)의 토큰을 만들 길이 설정되지 않은 클러스터다.
var ErrNoTokenSource = errors.New("이 종류의 클러스터 토큰을 만들 수 없습니다")

// HTTPAPI 는 저장된 자격증명으로 API 서버에 바로 붙는다 (Kotlin HttpClusterApi).
// kubeconfig(GENERIC) 클러스터는 저장된 토큰·인증서를, EKS·OKE 는 tokens 가 그때 만든 토큰을 쓴다.
type HTTPAPI struct {
	cipher  *Cipher
	address *AddressChecker
	tokens  map[string]TokenSource // provider(EKS·OKE) → 토큰
}

// NewHTTPAPI 를 만든다. tokens 는 EKS·OKE 의 토큰을 만든다 (없는 종류는 읽지 못한다).
func NewHTTPAPI(cipher *Cipher, address *AddressChecker, tokens map[string]TokenSource) *HTTPAPI {
	return &HTTPAPI{cipher: cipher, address: address, tokens: tokens}
}

// Read 는 report 등이 쓰는 API 다.
func (a *HTTPAPI) Read(ctx context.Context, c store.TblCluster, fn func(Session) error) error {
	// 등록한 뒤에 이름이 사설 주소로 바뀌었을 수 있다
	if reason := a.address.Rejection(ctx, c.ApiServer); reason != "" {
		return errors.New(reason)
	}
	// 인증서를 확인하지 않는 연결로는 자격증명을 보내지 않는다
	if c.Insecure {
		return errors.New("TLS 검증을 끈 클러스터는 서버가 직접 읽지 않습니다")
	}
	if a.cipher == nil {
		return errors.New("KUKIE_CREDENTIAL_KEY 가 없어 자격증명을 풀 수 없습니다")
	}
	stored, err := a.cipher.Decrypt(c.Credential)
	if err != nil {
		return err
	}
	token := stored["token"]
	if c.Provider != "GENERIC" {
		source, ok := a.tokens[c.Provider]
		if !ok {
			return ErrNoTokenSource
		}
		if token, err = source.Token(ctx, c, stored); err != nil {
			return err
		}
	}
	tlsConfig, err := clientTLS(c, stored)
	if err != nil {
		return err
	}
	transport := &http.Transport{TLSClientConfig: tlsConfig, DialContext: (&net.Dialer{Timeout: apiConnectTimeout}).DialContext}
	defer transport.CloseIdleConnections()
	s := &httpSession{base: strings.TrimRight(c.ApiServer, "/"), token: token, http: &http.Client{
		Transport: transport,
		Timeout:   apiConnectTimeout + apiReadTimeout,
		// 다른 곳으로 보내는 답을 따라가지 않는다 (자격증명이 따라 나가지 않게)
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
	return fn(s)
}

type httpSession struct {
	base, token string
	http        *http.Client
}

func (s *httpSession) Get(ctx context.Context, path string) (APIResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.base+path, nil)
	if err != nil {
		return APIResponse{}, err
	}
	if s.token != "" {
		req.Header.Set("Authorization", "Bearer "+s.token)
	}
	res, err := s.http.Do(req)
	if err != nil {
		return APIResponse{}, err
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(res.Body, apiBodyLimit+1))
	if err != nil {
		return APIResponse{}, err
	}
	if len(body) > apiBodyLimit {
		return APIResponse{}, errors.New("클러스터의 응답이 너무 큽니다")
	}
	return APIResponse{Status: res.StatusCode, Body: string(body)}, nil
}

// clientTLS 는 CA 로 서버를 확인하고, 클라이언트 인증서가 있으면 붙인다. CA 가 없으면 시스템이 믿는 공인 인증서로 확인한다.
func clientTLS(c store.TblCluster, stored map[string]string) (*tls.Config, error) {
	config := &tls.Config{MinVersion: tls.VersionTLS12}
	if c.CaData != nil {
		ca, err := base64.StdEncoding.DecodeString(*c.CaData)
		if err != nil {
			return nil, fmt.Errorf("CA 를 읽지 못했습니다: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(ca) {
			return nil, errors.New("CA 를 읽지 못했습니다")
		}
		config.RootCAs = pool
	}
	certificate, key := stored["client_certificate_data"], stored["client_key_data"]
	if certificate != "" && key != "" {
		certPEM, err1 := base64.StdEncoding.DecodeString(certificate)
		keyPEM, err2 := base64.StdEncoding.DecodeString(key)
		if err := errors.Join(err1, err2); err != nil {
			return nil, fmt.Errorf("클라이언트 인증서를 읽지 못했습니다: %w", err)
		}
		pair, err := tls.X509KeyPair(certPEM, keyPEM)
		if err != nil {
			return nil, fmt.Errorf("클라이언트 인증서를 읽지 못했습니다: %w", err)
		}
		config.Certificates = []tls.Certificate{pair}
	}
	return config, nil
}
