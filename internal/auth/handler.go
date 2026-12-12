package auth

import (
	"regexp"

	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/durokukie/kukie-api/internal/httpapi"
	"github.com/durokukie/kukie-api/internal/validate"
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
		Code         string   `json:"code" doc:"OAuth 제공자로부터 발급받은 인가 코드"`
		RedirectURI  string   `json:"redirectUri" doc:"인가 코드를 발급받을 때 사용한 리다이렉트 URI"`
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
		RefreshToken string   `json:"refreshToken"`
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

type logInInput struct {
	Body struct {
		_        struct{} `json:"-" additionalProperties:"true"`
		Email    string   `json:"email"`
		Password string   `json:"password"`
	}
}

type emailInput struct {
	Body struct {
		_     struct{} `json:"-" additionalProperties:"true"`
		Email string   `json:"email"`
	}
}

type resetPasswordInput struct {
	Body struct {
		_                struct{} `json:"-" additionalProperties:"true"`
		Email            string   `json:"email"`
		VerificationCode string   `json:"verificationCode"`
		NewPassword      string   `json:"newPassword"`
	}
}

// PasswordPattern 은 Kotlin @Pattern(regexp = "^[!-~]+$") 다: 공백 없는 ASCII 출력 문자만.
var PasswordPattern = regexp.MustCompile(`^[!-~]+$`)

// PasswordPatternMessage 는 그 @Pattern 의 message 다.
const PasswordPatternMessage = "비밀번호는 공백 없이 영문, 숫자, 특수문자만 사용할 수 있습니다."

// Register 는 작업 셋을 올린다.
func (h *Handler) Register(api huma.API) {
	tags := []string{"auth"}
	huma.Register(api, huma.Operation{OperationID: "log-in", Method: http.MethodPost, Path: "/auth/login",
		Summary: "이메일·비밀번호 로그인 (쿠키도 굽는다)", Tags: tags}, h.logIn)
	huma.Register(api, huma.Operation{OperationID: "send-password-reset-code", Method: http.MethodPost, Path: "/auth/password-reset/code",
		Summary: "비밀번호 재설정 코드 메일 (가입 여부와 상관없이 204)", Tags: tags, DefaultStatus: http.StatusNoContent}, h.sendPasswordResetCode)
	huma.Register(api, huma.Operation{OperationID: "reset-password", Method: http.MethodPost, Path: "/auth/password-reset",
		Summary: "재설정 코드로 비밀번호 바꾸기", Tags: tags, DefaultStatus: http.StatusNoContent}, h.resetPassword)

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
	// Kotlin @NotBlank 두 칸
	if err := validate.First(validate.NotBlank(in.Body.Code), validate.NotBlank(in.Body.RedirectURI)); err != nil {
		return nil, err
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
		if err := validate.First(validate.NotBlank(in.Body.RefreshToken)); err != nil {
			return nil, err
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

func (h *Handler) logIn(ctx context.Context, in *logInInput) (*tokenOutput, error) {
	if err := validate.First(validate.NotBlank(in.Body.Email), validate.NotBlank(in.Body.Password)); err != nil {
		return nil, err
	}
	pair, err := h.svc.LogIn(ctx, in.Body.Email, in.Body.Password)
	if err != nil {
		return nil, err
	}
	return &tokenOutput{SetCookie: h.cookies.Issue(pair.AccessToken, pair.RefreshToken), Body: TokenBody(pair)}, nil
}

func (h *Handler) sendPasswordResetCode(ctx context.Context, in *emailInput) (*struct{}, error) {
	if err := validate.First(validate.NotBlank(in.Body.Email), validate.Email(in.Body.Email)); err != nil {
		return nil, err
	}
	return nil, h.svc.SendPasswordResetCode(ctx, in.Body.Email)
}

func (h *Handler) resetPassword(ctx context.Context, in *resetPasswordInput) (*struct{}, error) {
	b := in.Body
	if err := validate.First(
		validate.NotBlank(b.Email), validate.Email(b.Email), validate.Size(b.Email, 0, 255),
		validate.NotBlank(b.VerificationCode), validate.Size(b.VerificationCode, 6, 6),
		validate.NotBlank(b.NewPassword), validate.Size(b.NewPassword, 8, 72), validate.Matches(b.NewPassword, PasswordPattern, PasswordPatternMessage),
	); err != nil {
		return nil, err
	}
	return nil, h.svc.ResetPassword(ctx, b.Email, b.VerificationCode, b.NewPassword)
}
