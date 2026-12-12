// Package user 는 회원이다 (Kotlin UserController). 아직: 탈퇴(DELETE /users/me).
package user

import (
	"context"
	"errors"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/durokukie/kukie-api/internal/apperr"
	"github.com/durokukie/kukie-api/internal/auth"
	"github.com/durokukie/kukie-api/internal/config"
	"github.com/durokukie/kukie-api/internal/httpapi"
	"github.com/durokukie/kukie-api/internal/store"
	"github.com/durokukie/kukie-api/internal/validate"
)

// ErrUserNotFound 는 Kotlin UserErrorCode.USER_NOT_FOUND 다.
var ErrUserNotFound = apperr.New(http.StatusNotFound, "USER_NOT_FOUND", "존재하지 않는 사용자입니다.")

// UserResponse 는 Kotlin UserResponse 와 같은 이름·모양이다 (OpenAPI 스키마 이름도 같다). 에이전트도 이 응답으로 사용자를 확인한다.
type UserResponse struct {
	ID          uuid.UUID `json:"id"`
	Name        string    `json:"name"`
	Email       string    `json:"email"`
	HasPassword bool      `json:"hasPassword" doc:"이메일 비밀번호가 설정돼 있는지"`
	GitHubLogin *string   `json:"githubLogin" doc:"연결한 GitHub 계정명. 없으면 null"`
	// Kotlin 은 null 이면 필드를 빼지만(/users/me 는 늘 값이 있다) 모양을 맞추려고 포인터 + omitempty 로 둔다.
	ServingEnabled *bool `json:"servingEnabled,omitempty" doc:"서빙 화면을 쓸 수 있는지"`
	HostingEnabled *bool `json:"hostingEnabled,omitempty" doc:"호스팅 화면을 쓸 수 있는지"`
}

// Handler 는 /users 경로 묶음이다.
type Handler struct {
	db       *pgxpool.Pool
	features config.Features
	authn    *auth.Authenticator
	accounts *Accounts
	oauth    *auth.Service // GitHub 연결
	// 탈퇴 (WithWithdrawal)
	withdrawal *Withdrawal
	cookies    *auth.Cookies
}

// WithWithdrawal 은 DELETE /users/me 를 붙인다.
func (h *Handler) WithWithdrawal(w *Withdrawal, cookies *auth.Cookies) *Handler {
	h.withdrawal, h.cookies = w, cookies
	return h
}

// NewHandler 를 만든다.
func NewHandler(db *pgxpool.Pool, features config.Features, authn *auth.Authenticator, accounts *Accounts, oauth *auth.Service) *Handler {
	return &Handler{db: db, features: features, authn: authn, accounts: accounts, oauth: oauth}
}

type meOutput struct {
	Body UserResponse
}

// Register 는 작업을 올린다.
func (h *Handler) Register(api huma.API) {
	huma.Register(api, huma.Operation{
		OperationID: "get-me",
		Method:      http.MethodGet,
		Path:        "/users/me",
		Summary:     "로그인한 회원. 에이전트도 이것으로 토큰을 확인한다",
		Tags:        []string{"user"},
		Security:    httpapi.Authenticated,
		Middlewares: huma.Middlewares{h.authn.Required(api)},
	}, h.getMe)
	authed := huma.Middlewares{h.authn.Required(api)}
	huma.Register(api, huma.Operation{OperationID: "create-user", Method: http.MethodPost, Path: "/users",
		Summary: "이메일로 가입 (인증 코드 필요)", Tags: []string{"user"}, DefaultStatus: http.StatusCreated}, h.create)
	huma.Register(api, huma.Operation{OperationID: "send-verification-code", Method: http.MethodPost, Path: "/users/verification-code",
		Summary: "가입 인증 코드 메일", Tags: []string{"user"}, DefaultStatus: http.StatusNoContent}, h.sendVerificationCode)
	huma.Register(api, huma.Operation{OperationID: "update-me", Method: http.MethodPut, Path: "/users/me",
		Summary: "이름 바꾸기", Tags: []string{"user"}, Security: httpapi.Authenticated, Middlewares: authed}, h.updateMe)
	huma.Register(api, huma.Operation{OperationID: "change-password", Method: http.MethodPut, Path: "/users/me/password",
		Summary: "비밀번호 바꾸기", Tags: []string{"user"}, Security: httpapi.Authenticated, Middlewares: authed, DefaultStatus: http.StatusNoContent}, h.changePassword)
	huma.Register(api, huma.Operation{OperationID: "delete-me", Method: http.MethodDelete, Path: "/users/me",
		Summary: "탈퇴 (혼자인 팀은 같이 지우고 회원 행은 익명화한다)", Tags: []string{"user"}, Security: httpapi.Authenticated,
		Middlewares: authed, DefaultStatus: http.StatusNoContent}, h.deleteMe)
	// 경로는 /auth 지만 응답이 UserResponse 라 여기 둔다 (auth 는 user 를 가져올 수 없다)
	huma.Register(api, huma.Operation{OperationID: "link-github-account", Method: http.MethodPost, Path: "/auth/oauth/github/link",
		Summary: "GitHub 계정 연결 (다른 회원에 있던 연결은 이 회원으로 옮긴다)", Tags: []string{"auth"},
		Security: httpapi.Authenticated, Middlewares: authed}, h.linkGitHub)
}

type linkInput struct {
	Body struct {
		_            struct{} `json:"-" additionalProperties:"true"`
		Code         string   `json:"code" doc:"GitHub 로부터 발급받은 인가 코드"`
		RedirectURI  string   `json:"redirectUri" doc:"인가 코드를 발급받을 때 사용한 리다이렉트 URI"`
		CodeVerifier string   `json:"codeVerifier" doc:"PKCE code verifier. 연결에서는 필수 — 이 브라우저가 시작한 인가만 받는다"`
	}
}

func (h *Handler) linkGitHub(ctx context.Context, in *linkInput) (*meOutput, error) {
	sub, ok := auth.UserFrom(ctx)
	if !ok {
		return nil, auth.ErrUnauthorized
	}
	b := in.Body
	if err := validate.First(validate.NotBlank(b.Code), validate.NotBlank(b.RedirectURI), validate.NotBlank(b.CodeVerifier)); err != nil {
		return nil, err
	}
	u, err := h.oauth.LinkGitHub(ctx, sub.UserID, b.Code, b.RedirectURI, b.CodeVerifier)
	if err != nil {
		return nil, err
	}
	return &meOutput{Body: UserResponse{ID: u.ID, Name: u.Name, Email: u.Email, HasPassword: u.Password != nil, GitHubLogin: u.GithubLogin}}, nil
}

type createInput struct {
	Body struct {
		_                struct{} `json:"-" additionalProperties:"true"`
		Name             string   `json:"name"`
		Email            string   `json:"email"`
		Password         string   `json:"password"`
		VerificationCode string   `json:"verificationCode"`
	}
}

type emailInput struct {
	Body struct {
		_     struct{} `json:"-" additionalProperties:"true"`
		Email string   `json:"email"`
	}
}

type updateInput struct {
	Body struct {
		_    struct{} `json:"-" additionalProperties:"true"`
		Name string   `json:"name"`
	}
}

type passwordInput struct {
	Body struct {
		_               struct{} `json:"-" additionalProperties:"true"`
		CurrentPassword string   `json:"currentPassword"`
		NewPassword     string   `json:"newPassword"`
	}
}

func (h *Handler) create(ctx context.Context, in *createInput) (*struct{}, error) {
	b := in.Body
	if err := validate.First(
		validate.NotBlank(b.Name), validate.Size(b.Name, 0, 50),
		validate.NotBlank(b.Email), validate.Email(b.Email), validate.Size(b.Email, 0, 255),
		validate.NotBlank(b.Password), validate.Size(b.Password, 8, 72), validate.Matches(b.Password, auth.PasswordPattern, auth.PasswordPatternMessage),
		validate.NotBlank(b.VerificationCode), validate.Size(b.VerificationCode, 6, 6),
	); err != nil {
		return nil, err
	}
	return nil, h.accounts.Create(ctx, b.Name, b.Email, b.Password, b.VerificationCode)
}

func (h *Handler) sendVerificationCode(ctx context.Context, in *emailInput) (*struct{}, error) {
	if err := validate.First(validate.NotBlank(in.Body.Email), validate.Email(in.Body.Email)); err != nil {
		return nil, err
	}
	return nil, h.accounts.SendVerificationCode(ctx, in.Body.Email)
}

func (h *Handler) updateMe(ctx context.Context, in *updateInput) (*meOutput, error) {
	sub, ok := auth.UserFrom(ctx)
	if !ok {
		return nil, auth.ErrUnauthorized
	}
	if err := validate.First(validate.NotBlank(in.Body.Name), validate.Size(in.Body.Name, 0, 50)); err != nil {
		return nil, err
	}
	u, err := h.accounts.UpdateName(ctx, sub.UserID, in.Body.Name)
	if err != nil {
		return nil, err
	}
	// Kotlin UpdateUserService 는 UserResponse.from(user) 라 서빙·호스팅 칸이 없다
	return &meOutput{Body: UserResponse{ID: u.ID, Name: u.Name, Email: u.Email, HasPassword: u.Password != nil, GitHubLogin: u.GithubLogin}}, nil
}

func (h *Handler) changePassword(ctx context.Context, in *passwordInput) (*struct{}, error) {
	sub, ok := auth.UserFrom(ctx)
	if !ok {
		return nil, auth.ErrUnauthorized
	}
	b := in.Body
	if err := validate.First(
		validate.NotBlank(b.CurrentPassword),
		validate.NotBlank(b.NewPassword), validate.Size(b.NewPassword, 8, 72), validate.Matches(b.NewPassword, auth.PasswordPattern, auth.PasswordPatternMessage),
	); err != nil {
		return nil, err
	}
	return nil, h.accounts.ChangePassword(ctx, sub.UserID, b.CurrentPassword, b.NewPassword)
}

func (h *Handler) getMe(ctx context.Context, _ *struct{}) (*meOutput, error) {
	sub, ok := auth.UserFrom(ctx)
	if !ok {
		return nil, auth.ErrUnauthorized
	}
	u, err := store.New(h.db).GetUserByID(ctx, sub.UserID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrUserNotFound
	}
	if err != nil {
		return nil, err
	}
	// 액세스 토큰은 상태를 안 보는 JWT 라 탈퇴 뒤에도 만료 전까지 통한다. 에이전트가 사용자를 확인하는 이 길만은 막는다
	if u.DeletedAt != nil {
		return nil, auth.ErrUnauthorized
	}
	return &meOutput{Body: UserResponse{
		ID:             u.ID,
		Name:           u.Name,
		Email:          u.Email,
		HasPassword:    u.Password != nil,
		GitHubLogin:    u.GithubLogin,
		ServingEnabled: &h.features.Serving,
		HostingEnabled: &h.features.Hosting,
	}}, nil
}

type clearCookiesOutput struct {
	SetCookie []http.Cookie `header:"Set-Cookie"`
}

func (h *Handler) deleteMe(ctx context.Context, _ *struct{}) (*clearCookiesOutput, error) {
	sub, ok := auth.UserFrom(ctx)
	if !ok {
		return nil, auth.ErrUnauthorized
	}
	if err := h.withdrawal.Withdraw(ctx, sub.UserID); err != nil {
		return nil, err
	}
	return &clearCookiesOutput{SetCookie: h.cookies.Clear()}, nil
}
