package gitops

import (
	"bytes"
	"context"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// GitHub 은 Kukie GitHub App 으로 GitHub API 를 부른다 (Kotlin RestGitHubAppGateway + GitHubAppCredentials).
// 개인키와 토큰은 이 안에만 있고, 토큰 값은 로그에 남기지 않는다.
type GitHub struct {
	appID        int64
	key          *rsa.PrivateKey
	apiURL       string
	webURL       string
	clientID     string
	clientSecret string
	http         *http.Client
	logger       *slog.Logger
	now          func() time.Time

	mu     sync.Mutex
	appJWT *signedJWT
	tokens map[tokenKey]RepoToken
}

// GitHubConfig 는 GitHub App 설정이다.
type GitHubConfig struct {
	AppID                  int64
	PrivateKey             string // PEM (PKCS#1 또는 PKCS#8). 줄바꿈이 \n 글자로 들어와도 받는다
	APIURL, WebURL         string
	ClientID, ClientSecret string // 설치 때 사용자 인증(OAuth)을 켜면 준다
}

type signedJWT struct {
	value     string
	expiresAt time.Time
}

type tokenKey struct{ installationID, repositoryID int64 }

// RepoToken 은 레포 하나로 범위를 좁힌 설치 토큰이다.
type RepoToken struct {
	Token        string
	ExpiresAt    time.Time
	RepositoryID int64
	Repository   RepoName
}

// InstallationInfo 는 GitHub 이 알려 준 설치 정보다.
type InstallationInfo struct {
	InstallationID      int64
	AccountLogin        string
	AccountType         string
	RepositorySelection string
	Suspended           bool
	CreatedAt           time.Time
}

const (
	clockSkew      = 60 * time.Second
	jwtLifetime    = 10 * time.Minute // GitHub 상한
	jwtRenewBefore = time.Minute
	tokenReuseMin  = 30 * time.Minute // 받은 쪽이 한동안 쓸 수 있게 남은 시간이 넉넉할 때만 다시 준다
	pageSize       = 100
	maxPages       = 10
)

// NewGitHub 을 만든다.
func NewGitHub(cfg GitHubConfig, logger *slog.Logger) (*GitHub, error) {
	key, err := parsePrivateKey(cfg.PrivateKey)
	if err != nil {
		return nil, fmt.Errorf("GITHUB_APP_PRIVATE_KEY: %w", err)
	}
	return &GitHub{
		appID: cfg.AppID, key: key, apiURL: strings.TrimRight(cfg.APIURL, "/"), webURL: strings.TrimRight(cfg.WebURL, "/"),
		clientID: cfg.ClientID, clientSecret: cfg.ClientSecret,
		// Kotlin: 연결 5초, 읽기 15초
		http:   &http.Client{Timeout: 20 * time.Second},
		logger: logger, now: time.Now, tokens: map[tokenKey]RepoToken{},
	}, nil
}

// VerifiesInstaller 는 설치 때 사용자 인증을 켰는지다 (client id·secret 이 둘 다 있다).
func (g *GitHub) VerifiesInstaller() bool {
	return strings.TrimSpace(g.clientID) != "" && strings.TrimSpace(g.clientSecret) != ""
}

// parsePrivateKey 는 GitHub 이 주는 PKCS#1("RSA PRIVATE KEY") PEM 과 PKCS#8 PEM 을 읽는다.
func parsePrivateKey(text string) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode([]byte(strings.TrimSpace(strings.ReplaceAll(text, `\n`, "\n"))))
	if block == nil {
		return nil, errors.New("PEM 이 아닙니다")
	}
	if block.Type == "RSA PRIVATE KEY" {
		return x509.ParsePKCS1PrivateKey(block.Bytes)
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	rsaKey, ok := k.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("RSA 키가 아닙니다")
	}
	return rsaKey, nil
}

// AppJWT 는 App 으로 부를 때 쓰는 JWT 다 (RS256, 발급자 App ID, 10분). 만료 1분 전까지 다시 쓴다.
// GitHub 과 시계가 어긋나도 받도록 발급 시각을 1분 당긴다.
func (g *GitHub) AppJWT() (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	if g.appJWT != nil && g.appJWT.expiresAt.After(now.Add(jwtRenewBefore)) {
		return g.appJWT.value, nil
	}
	issuedAt := now.Add(-clockSkew)
	expiresAt := issuedAt.Add(jwtLifetime)
	value, err := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.RegisteredClaims{
		Issuer: strconv.FormatInt(g.appID, 10), IssuedAt: jwt.NewNumericDate(issuedAt), ExpiresAt: jwt.NewNumericDate(expiresAt),
	}).SignedString(g.key)
	if err != nil {
		return "", err
	}
	g.appJWT = &signedJWT{value: value, expiresAt: expiresAt}
	return value, nil
}

// status 는 GitHub 이 2xx 가 아닌 상태로 답한 것이다. 응답 본문에 토큰이 있을 수 있어 상태만 든다.
type status int

func (s status) Error() string { return "github status " + strconv.Itoa(int(s)) }

func statusOf(err error) int {
	var s status
	if errors.As(err, &s) {
		return int(s)
	}
	return 0
}

// do 는 GitHub 을 부르고 2xx 면 응답 JSON 을 out 에 읽는다. bearer 가 ""면 인증 헤더를 붙이지 않는다.
func (g *GitHub) do(ctx context.Context, method, target, bearer string, body any, out any, header func(http.Header)) error {
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if header != nil {
		header(req.Header)
	}
	res, err := g.http.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode < 200 || res.StatusCode > 299 {
		_, _ = io.Copy(io.Discard, res.Body)
		return status(res.StatusCode)
	}
	if out == nil {
		_, _ = io.Copy(io.Discard, res.Body)
		return nil
	}
	return json.NewDecoder(res.Body).Decode(out)
}

// unavailable 은 실패를 로그(상태와 종류만)에 남기고 502 GITHUB_UNAVAILABLE 로 바꾼다 (Kotlin call).
func (g *GitHub) unavailable(err error) error {
	g.logger.Warn("GitHub API 호출에 실패했습니다", "status", statusOf(err), "reason", fmt.Sprintf("%T", err))
	return ErrUnavailable
}

func (g *GitHub) api(path string, args ...any) string {
	escaped := make([]any, len(args))
	for i, a := range args {
		escaped[i] = url.PathEscape(fmt.Sprint(a))
	}
	return g.apiURL + fmt.Sprintf(path, escaped...)
}

type installationResponse struct {
	ID      int64 `json:"id"`
	AppID   int64 `json:"app_id"`
	Account struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"account"`
	RepositorySelection string    `json:"repository_selection"`
	SuspendedAt         *string   `json:"suspended_at"`
	CreatedAt           time.Time `json:"created_at"`
}

type repositoryResponse struct {
	ID       int64  `json:"id"`
	FullName string `json:"full_name"`
}

// FindInstallation 은 설치 하나다. 우리 앱의 설치가 아니거나 없으면 nil.
func (g *GitHub) FindInstallation(ctx context.Context, installationID int64) (*InstallationInfo, error) {
	token, err := g.AppJWT()
	if err != nil {
		return nil, err
	}
	var r installationResponse
	if err := g.do(ctx, http.MethodGet, g.api("/app/installations/%v", installationID), token, nil, &r, nil); err != nil {
		if statusOf(err) == http.StatusNotFound {
			return nil, nil
		}
		return nil, g.unavailable(err)
	}
	if r.AppID != g.appID {
		return nil, nil
	}
	return &InstallationInfo{
		InstallationID: r.ID, AccountLogin: r.Account.Login, AccountType: r.Account.Type,
		RepositorySelection: r.RepositorySelection, Suspended: r.SuspendedAt != nil, CreatedAt: r.CreatedAt,
	}, nil
}

// UserInstallationIDs 는 설치 화면의 사용자 인증 code 를 사용자 토큰으로 바꿔, 그 사용자가 접근할 수 있는 우리 앱 설치 id 를 준다.
// code 가 틀렸으면 빈 집합. 다 쓴 사용자 토큰은 거둔다.
func (g *GitHub) UserInstallationIDs(ctx context.Context, code string) (map[int64]bool, error) {
	userToken, err := g.exchangeCode(ctx, code)
	if err != nil || userToken == "" {
		return map[int64]bool{}, err
	}
	defer g.revokeUserToken(ctx, userToken)
	ids := map[int64]bool{}
	for page := 1; page <= maxPages; page++ {
		var r struct {
			Installations []installationResponse `json:"installations"`
		}
		if err := g.do(ctx, http.MethodGet, g.apiURL+fmt.Sprintf("/user/installations?per_page=%d&page=%d", pageSize, page), userToken, nil, &r, nil); err != nil {
			return nil, g.unavailable(err)
		}
		if len(r.Installations) == 0 {
			break
		}
		for _, i := range r.Installations {
			if i.AppID == g.appID {
				ids[i.ID] = true
			}
		}
	}
	return ids, nil
}

// exchangeCode: GitHub 은 틀린 code 에도 200 과 error 칸으로 답한다.
func (g *GitHub) exchangeCode(ctx context.Context, code string) (string, error) {
	form := url.Values{"client_id": {g.clientID}, "client_secret": {g.clientSecret}, "code": {code}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.webURL+"/login/oauth/access_token", strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	res, err := g.http.Do(req)
	if err != nil {
		return "", g.unavailable(err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return "", g.unavailable(status(res.StatusCode))
	}
	var r struct {
		AccessToken string  `json:"access_token"`
		Error       *string `json:"error"`
	}
	if err := json.NewDecoder(res.Body).Decode(&r); err != nil {
		return "", g.unavailable(err)
	}
	if r.Error != nil {
		return "", nil
	}
	return r.AccessToken, nil
}

func (g *GitHub) revokeUserToken(ctx context.Context, userToken string) {
	err := g.do(ctx, http.MethodDelete, g.api("/applications/%v/token", g.clientID), "", map[string]string{"access_token": userToken}, nil,
		func(h http.Header) { h.Set("Authorization", "Basic "+basic(g.clientID, g.clientSecret)) })
	if err != nil {
		g.logger.Warn("GitHub 사용자 토큰을 거두지 못했습니다", "status", statusOf(err))
	}
}

func basic(user, pass string) string {
	req := http.Request{Header: http.Header{}}
	req.SetBasicAuth(user, pass)
	return strings.TrimPrefix(req.Header.Get("Authorization"), "Basic ")
}

type accessTokenResponse struct {
	Token        string               `json:"token"`
	ExpiresAt    time.Time            `json:"expires_at"`
	Repositories []repositoryResponse `json:"repositories"`
}

// createToken 은 설치 토큰을 만든다. 설치가 없거나(404) 레포를 볼 수 없으면(422) 설치 안 됨, 정지된 설치는 403 이다.
func (g *GitHub) createToken(ctx context.Context, installationID int64, body map[string]any) (accessTokenResponse, error) {
	token, err := g.AppJWT()
	if err != nil {
		return accessTokenResponse{}, err
	}
	var r accessTokenResponse
	err = g.do(ctx, http.MethodPost, g.api("/app/installations/%v/access_tokens", installationID), token, body, &r, nil)
	switch statusOf(err) {
	case 0:
		if err != nil {
			return r, g.unavailable(err)
		}
		return r, nil
	case http.StatusNotFound, http.StatusUnprocessableEntity:
		return r, ErrAppNotInstalled
	case http.StatusForbidden:
		return r, ErrAppSuspended
	default:
		return r, g.unavailable(err)
	}
}

// revoke 는 설치 토큰을 그 토큰으로 거둔다. 실패해도 던지지 않는다.
func (g *GitHub) revoke(ctx context.Context, token string) {
	if err := g.do(ctx, http.MethodDelete, g.apiURL+"/installation/token", token, nil, nil, nil); err != nil {
		g.logger.Warn("GitHub 설치 토큰을 거두지 못했습니다", "status", statusOf(err))
	}
}

// InstallationRepositories 는 설치가 볼 수 있는 레포들이다. 잠깐 쓸 토큰을 만들어 읽고 거둔다.
func (g *GitHub) InstallationRepositories(ctx context.Context, installationID int64) ([]RepoName, error) {
	t, err := g.createToken(ctx, installationID, map[string]any{})
	if err != nil {
		return nil, err
	}
	defer g.revoke(ctx, t.Token)
	var out []RepoName
	for page := 1; page <= maxPages; page++ {
		var r struct {
			Repositories []repositoryResponse `json:"repositories"`
		}
		if err := g.do(ctx, http.MethodGet, g.apiURL+fmt.Sprintf("/installation/repositories?per_page=%d&page=%d", pageSize, page), t.Token, nil, &r, nil); err != nil {
			return nil, g.unavailable(err)
		}
		if len(r.Repositories) == 0 {
			break
		}
		for _, repo := range r.Repositories {
			name, err := ParseRepoName(repo.FullName)
			if err != nil {
				return nil, err
			}
			out = append(out, name)
		}
	}
	return out, nil
}

// FindRepoInstallationID 는 그 레포의 우리 앱 설치 id 다. 없으면 0.
func (g *GitHub) FindRepoInstallationID(ctx context.Context, repo RepoName) (int64, error) {
	token, err := g.AppJWT()
	if err != nil {
		return 0, err
	}
	var r installationResponse
	if err := g.do(ctx, http.MethodGet, g.api("/repos/%v/%v/installation", repo.Owner, repo.Name), token, nil, &r, nil); err != nil {
		if statusOf(err) == http.StatusNotFound {
			return 0, nil
		}
		return 0, g.unavailable(err)
	}
	if r.AppID != g.appID {
		return 0, nil
	}
	return r.ID, nil
}

// IssueRepoTokenByName 은 그 레포 하나로 좁힌 설치 토큰이다. 설치가 레포를 볼 수 없으면 GITHUB_APP_NOT_INSTALLED.
// GitHub 에는 owner 를 뺀 이름만 보낸다.
func (g *GitHub) IssueRepoTokenByName(ctx context.Context, installationID int64, repo RepoName) (RepoToken, error) {
	if t, ok := g.cached(func(k tokenKey, t RepoToken) bool { return k.installationID == installationID && t.Repository == repo }); ok {
		return t, nil
	}
	r, err := g.createToken(ctx, installationID, map[string]any{"repositories": []string{repo.Name}})
	if err != nil {
		return RepoToken{}, err
	}
	t, err := g.remember(installationID, r)
	if err != nil {
		return RepoToken{}, err
	}
	if t.Repository != repo {
		return RepoToken{}, ErrAppNotInstalled
	}
	return t, nil
}

// IssueRepoTokenByID 는 레포 id 로 좁힌 설치 토큰이다.
func (g *GitHub) IssueRepoTokenByID(ctx context.Context, installationID, repositoryID int64) (RepoToken, error) {
	key := tokenKey{installationID, repositoryID}
	if t, ok := g.cached(func(k tokenKey, _ RepoToken) bool { return k == key }); ok {
		return t, nil
	}
	r, err := g.createToken(ctx, installationID, map[string]any{"repository_ids": []int64{repositoryID}})
	if err != nil {
		return RepoToken{}, err
	}
	return g.remember(installationID, r)
}

// RevokeRepoToken 은 연결을 끊은 레포의 토큰을 기억에서 지우고 GitHub 에서도 거둔다 (실패해도 던지지 않는다).
func (g *GitHub) RevokeRepoToken(ctx context.Context, installationID, repositoryID int64) {
	g.mu.Lock()
	key := tokenKey{installationID, repositoryID}
	t, ok := g.tokens[key]
	delete(g.tokens, key)
	g.mu.Unlock()
	if ok {
		g.revoke(ctx, t.Token)
	}
}

func (g *GitHub) cached(match func(tokenKey, RepoToken) bool) (RepoToken, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for k, t := range g.tokens {
		if match(k, t) && t.ExpiresAt.After(g.now().Add(tokenReuseMin)) {
			return t, true
		}
	}
	return RepoToken{}, false
}

func (g *GitHub) remember(installationID int64, r accessTokenResponse) (RepoToken, error) {
	if len(r.Repositories) != 1 {
		return RepoToken{}, ErrAppNotInstalled
	}
	name, err := ParseRepoName(r.Repositories[0].FullName)
	if err != nil {
		return RepoToken{}, err
	}
	t := RepoToken{Token: r.Token, ExpiresAt: r.ExpiresAt, RepositoryID: r.Repositories[0].ID, Repository: name}
	g.mu.Lock()
	g.tokens[tokenKey{installationID, t.RepositoryID}] = t
	g.mu.Unlock()
	return t, nil
}
