package auth

import (
	"context"
	"net/http"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/durokukie/kukie-api/internal/apperr"
	"github.com/durokukie/kukie-api/internal/httpapi"
)

// Handler 는 /auth 경로 묶음이다 (Kotlin AuthController 중 GitHub 로그인·재발급·로그아웃).
// 아직 옮기지 않은 것: 이메일 로그인, Google, GitHub 계정 연결, 앱 handoff, 비밀번호 재설정.
type Handler struct {
	svc     *Service
	cookies *Cookies
	authn   *Authenticator
}

// NewHandler 를 만든다. httpapi.Module 인터페이스를 만족한다 (Register 메서드).
func NewHandler(svc *Service, cookies *Cookies, authn *Authenticator) *Handler {
	return &Handler{svc: svc, cookies: cookies, authn: authn}
}

// ---- 입력·출력 구조체. 필드 이름과 JSON 은 Kotlin DTO 와 같다 (camelCase). ----

type oauthLogInInput struct {
	// 지금은 github 만 받는다. google 은 아직 옮기지 않아 400 BAD_REQUEST 다 (Kotlin 에서 모르는 제공자와 같은 응답).
	Provider string `path:"provider" enum:"github" doc:"OAuth 제공자"`
	Body     struct {
		_            struct{} `json:"-" additionalProperties:"true"`
		Code         string   `json:"code" minLength:"1" doc:"OAuth 제공자로부터 발급받은 인가 코드"`
		RedirectURI  string   `json:"redirectUri" minLength:"1" doc:"인가 코드를 발급받을 때 사용한 리다이렉트 URI"`
		CodeVerifier *string  `json:"codeVerifier,omitempty" doc:"PKCE code verifier (인가 요청에 code challenge 를 쓴 경우 필수)"`
	}
}

// OAuthLogInBody 는 Kotlin OAuthLogInResponse 다.
type OAuthLogInBody struct {
	AccessToken  string `json:"accessToken"`
	RefreshToken string `json:"refreshToken"`
	SignedUp     bool   `json:"signedUp" doc:"이번 로그인으로 가입했으면 true"`
}

type oauthLogInOutput struct {
	SetCookie []http.Cookie `header:"Set-Cookie"`
	Body      OAuthLogInBody
}

type refreshInput struct {
	Cookie       string `header:"Cookie" hidden:"true"`
	SecFetchSite string `header:"Sec-Fetch-Site" hidden:"true"`
	// 본문이 없으면 리프레시 쿠키를 쓴다 (화면은 쿠키, 에이전트·앱은 본문)
	Body *struct {
		_            struct{} `json:"-" additionalProperties:"true"`
		RefreshToken string   `json:"refreshToken" minLength:"1"`
	} `required:"false"`
}

// TokenBody 는 Kotlin TokenResponse 다.
type TokenBody struct {
	AccessToken  string `json:"accessToken"`
	RefreshToken string `json:"refreshToken"`
}

type tokenOutput struct {
	SetCookie []http.Cookie `header:"Set-Cookie"`
	Body      TokenBody
}

type clearCookiesOutput struct {
	SetCookie []http.Cookie `header:"Set-Cookie"`
}

// Register 는 작업 셋을 올린다.
func (h *Handler) Register(api huma.API) {
	tags := []string{"auth"}

	huma.Register(api, huma.Operation{
		OperationID: "oauth-log-in",
		Method:      http.MethodPost,
		Path:        "/auth/oauth/{provider}",
		Summary:     "소셜 로그인 (처음이면 가입). 토큰을 본문과 httpOnly 쿠키로 함께 준다",
		Tags:        tags,
	}, h.oauthLogIn)

	huma.Register(api, huma.Operation{
		OperationID: "refresh-token",
		Method:      http.MethodPost,
		Path:        "/auth/refresh",
		Summary:     "토큰 재발급. 본문의 refreshToken, 없으면 리프레시 쿠키를 쓴다",
		Tags:        tags,
	}, h.refresh)

	huma.Register(api, huma.Operation{
		OperationID:   "log-out",
		Method:        http.MethodDelete,
		Path:          "/auth/logout",
		Summary:       "이 로그인(세션)만 끊고 쿠키를 지운다. 다른 창·기기는 그대로",
		Tags:          tags,
		DefaultStatus: http.StatusNoContent,
		Security:      httpapi.Authenticated,
		Middlewares:   huma.Middlewares{h.authn.Required(api)},
	}, h.logOut)
}

func (h *Handler) oauthLogIn(ctx context.Context, in *oauthLogInInput) (*oauthLogInOutput, error) {
	// Kotlin @NotBlank 는 공백만 있는 값도 거절한다. Huma minLength 는 길이만 보므로 여기서 한 번 더 본다.
	if strings.TrimSpace(in.Body.Code) == "" || strings.TrimSpace(in.Body.RedirectURI) == "" {
		return nil, apperr.BadRequest
	}
	verifier := ""
	if in.Body.CodeVerifier != nil {
		verifier = *in.Body.CodeVerifier
	}
	pair, signedUp, err := h.svc.GitHubLogIn(ctx, in.Body.Code, in.Body.RedirectURI, verifier)
	if err != nil {
		return nil, err
	}
	return &oauthLogInOutput{
		SetCookie: h.cookies.Issue(pair.AccessToken, pair.RefreshToken),
		Body:      OAuthLogInBody{AccessToken: pair.AccessToken, RefreshToken: pair.RefreshToken, SignedUp: signedUp},
	}, nil
}

func (h *Handler) refresh(ctx context.Context, in *refreshInput) (*tokenOutput, error) {
	var token string
	if in.Body != nil {
		if strings.TrimSpace(in.Body.RefreshToken) == "" {
			return nil, apperr.BadRequest
		}
		token = in.Body.RefreshToken
	} else {
		var err error
		if token, err = h.authn.RefreshCookie(in.Cookie, in.SecFetchSite); err != nil {
			return nil, err
		}
	}
	if token == "" {
		return nil, ErrUnauthorized
	}

	pair, err := h.svc.Refresh(ctx, token)
	if err != nil {
		return nil, err
	}
	return &tokenOutput{
		SetCookie: h.cookies.Issue(pair.AccessToken, pair.RefreshToken),
		Body:      TokenBody(pair), // 필드 이름·타입이 같은 구조체끼리는 바로 바꿀 수 있다
	}, nil
}

func (h *Handler) logOut(ctx context.Context, _ *struct{}) (*clearCookiesOutput, error) {
	sub, ok := UserFrom(ctx)
	if !ok {
		return nil, ErrUnauthorized
	}
	if err := h.svc.LogOut(ctx, sub); err != nil {
		return nil, err
	}
	return &clearCookiesOutput{SetCookie: h.cookies.Clear()}, nil
}
