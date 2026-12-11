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

// Profile 은 OAuth 제공자에게서 받은 회원 정보다 (Kotlin OAuthProfile).
type Profile struct {
	Email       string
	Name        string
	AvatarURL   string // 없으면 ""
	GitHubID    int64
	GitHubLogin string
}

// GitHub 은 GitHub OAuth 로 프로필을 가져온다 (Kotlin GitHubOAuthApi).
//
//  1. 인가 코드 → access token (github.com/login/oauth/access_token)
//  2. 사용자 (api.github.com/user)
//  3. 확인된 이메일 (api.github.com/user/emails) — primary+verified 우선, 없으면 verified 아무거나
type GitHub struct {
	clientID     string
	clientSecret string
	http         *http.Client
	// 주소는 시험에서 가짜 서버로 바꾸려고 필드로 둔다.
	TokenURL string
	APIURL   string
}

// NewGitHub 를 만든다.
func NewGitHub(clientID, clientSecret string) *GitHub {
	return &GitHub{
		clientID:     clientID,
		clientSecret: clientSecret,
		http:         &http.Client{Timeout: 10 * time.Second},
		TokenURL:     "https://github.com/login/oauth/access_token",
		APIURL:       "https://api.github.com",
	}
}

// FetchProfile 은 인가 코드로 프로필을 가져온다. 코드가 틀렸거나 GitHub 이 4xx 를 주면 ErrOAuthLogInFailed.
func (g *GitHub) FetchProfile(ctx context.Context, code, redirectURI, codeVerifier string) (Profile, error) {
	if g.clientID == "" || g.clientSecret == "" {
		return Profile{}, fmt.Errorf("GITHUB_CLIENT_ID·GITHUB_CLIENT_SECRET 이 없습니다: %w", ErrOAuthLogInFailed)
	}
	token, err := g.exchangeCode(ctx, code, redirectURI, codeVerifier)
	if err != nil {
		return Profile{}, err
	}

	var user struct {
		ID        int64   `json:"id"`
		Login     string  `json:"login"`
		Name      *string `json:"name"`
		AvatarURL *string `json:"avatar_url"`
	}
	if err := g.getJSON(ctx, token, "/user", &user); err != nil {
		return Profile{}, err
	}
	if user.ID <= 0 {
		return Profile{}, ErrOAuthLogInFailed
	}

	var emails []struct {
		Email    string `json:"email"`
		Primary  bool   `json:"primary"`
		Verified bool   `json:"verified"`
	}
	if err := g.getJSON(ctx, token, "/user/emails", &emails); err != nil {
		return Profile{}, err
	}
	email := ""
	for _, e := range emails {
		if e.Primary && e.Verified {
			email = e.Email
			break
		}
	}
	if email == "" {
		for _, e := range emails {
			if e.Verified {
				email = e.Email
				break
			}
		}
	}
	if email == "" {
		return Profile{}, ErrOAuthLogInFailed
	}

	p := Profile{Email: email, Name: user.Login, GitHubID: user.ID, GitHubLogin: user.Login}
	if user.Name != nil {
		p.Name = *user.Name
	}
	if user.AvatarURL != nil {
		p.AvatarURL = *user.AvatarURL
	}
	return p, nil
}

func (g *GitHub) exchangeCode(ctx context.Context, code, redirectURI, codeVerifier string) (string, error) {
	form := url.Values{
		"client_id":     {g.clientID},
		"client_secret": {g.clientSecret},
		"code":          {code},
		"redirect_uri":  {redirectURI},
	}
	if codeVerifier != "" {
		form.Set("code_verifier", codeVerifier)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	var body struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error"`
	}
	if err := g.do(req, &body); err != nil {
		return "", err
	}
	// GitHub 은 틀린 인가 코드에도 200 과 error 필드로 답한다
	if body.AccessToken == "" || body.Error != "" {
		return "", ErrOAuthLogInFailed
	}
	return body.AccessToken, nil
}

func (g *GitHub) getJSON(ctx context.Context, token, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.APIURL+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	return g.do(req, out)
}

// do 는 요청을 보내고 JSON 을 읽는다. 4xx 는 로그인 실패(401), 그 밖의 실패는 그대로 올려 500 이 된다 (Kotlin 과 같다).
func (g *GitHub) do(req *http.Request, out any) error {
	resp, err := g.http.Do(req)
	if err != nil {
		return fmt.Errorf("github %s: %w", req.URL.Path, err)
	}
	defer func() { _ = resp.Body.Close() }()

	switch {
	case resp.StatusCode >= 400 && resp.StatusCode < 500:
		_, _ = io.Copy(io.Discard, resp.Body)
		return ErrOAuthLogInFailed
	case resp.StatusCode >= 300:
		return fmt.Errorf("github %s: 상태 %d", req.URL.Path, resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("github %s 응답을 읽지 못했습니다: %w", req.URL.Path, err)
	}
	return nil
}
