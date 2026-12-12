package auth

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Google 은 Google OAuth 로 프로필을 가져온다 (Kotlin GoogleOAuthApi).
//
//  1. 인가 코드 → access token (oauth2.googleapis.com/token)
//  2. 사용자 정보 (openidconnect.googleapis.com/v1/userinfo) — 확인된 이메일만 받는다
//
// Google 로그인은 GitHub 계정을 연결하지 않는다 (Profile.GitHubID 가 0).
type Google struct {
	clientID     string
	clientSecret string
	http         *http.Client
	// 주소는 시험에서 가짜 서버로 바꾸려고 필드로 둔다.
	TokenURL    string
	UserInfoURL string
}

// NewGoogle 을 만든다.
func NewGoogle(clientID, clientSecret string) *Google {
	return &Google{
		clientID:     clientID,
		clientSecret: clientSecret,
		http:         &http.Client{Timeout: 10 * time.Second},
		TokenURL:     "https://oauth2.googleapis.com/token",
		UserInfoURL:  "https://openidconnect.googleapis.com/v1/userinfo",
	}
}

// FetchProfile 은 인가 코드로 프로필을 가져온다. 코드가 틀렸거나 이메일이 확인되지 않았으면 ErrOAuthLogInFailed.
func (g *Google) FetchProfile(ctx context.Context, code, redirectURI, codeVerifier string) (Profile, error) {
	if g.clientID == "" || g.clientSecret == "" {
		return Profile{}, fmt.Errorf("GOOGLE_CLIENT_ID·GOOGLE_CLIENT_SECRET 이 없습니다: %w", ErrOAuthLogInFailed)
	}
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"client_id":     {g.clientID},
		"client_secret": {g.clientSecret},
		"redirect_uri":  {redirectURI},
	}
	if codeVerifier != "" {
		form.Set("code_verifier", codeVerifier)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return Profile{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	var token struct {
		AccessToken string `json:"access_token"`
	}
	// Kotlin 은 토큰 교환의 4xx 만 로그인 실패로 본다
	if err := g.do(req, &token, true); err != nil {
		return Profile{}, err
	}
	if token.AccessToken == "" {
		return Profile{}, ErrOAuthLogInFailed
	}

	req, err = http.NewRequestWithContext(ctx, http.MethodGet, g.UserInfoURL, nil)
	if err != nil {
		return Profile{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token.AccessToken)
	var info struct {
		Email         *string `json:"email"`
		EmailVerified *bool   `json:"email_verified"`
		Name          *string `json:"name"`
		Picture       *string `json:"picture"`
	}
	if err := g.do(req, &info, false); err != nil {
		return Profile{}, err
	}
	if info.Email == nil || info.EmailVerified == nil || !*info.EmailVerified {
		return Profile{}, ErrOAuthLogInFailed
	}
	p := Profile{Email: *info.Email, Name: strings.SplitN(*info.Email, "@", 2)[0]}
	if info.Name != nil {
		p.Name = *info.Name
	}
	if info.Picture != nil {
		p.AvatarURL = *info.Picture
	}
	return p, nil
}

// do 는 요청을 보내고 JSON 을 읽는다. clientError 면 4xx 를 로그인 실패(401)로, 아니면 그 밖의 실패처럼 500 으로 올린다.
func (g *Google) do(req *http.Request, out any, clientError bool) error {
	resp, err := g.http.Do(req)
	if err != nil {
		return fmt.Errorf("google %s: %w", req.URL.Path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, resp.Body)
		if clientError && resp.StatusCode >= 400 && resp.StatusCode < 500 {
			return ErrOAuthLogInFailed
		}
		return fmt.Errorf("google %s: 상태 %d", req.URL.Path, resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("google %s 응답을 읽지 못했습니다: %w", req.URL.Path, err)
	}
	return nil
}
