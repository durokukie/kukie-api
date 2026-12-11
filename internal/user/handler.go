// Package user 는 회원이다. 지금은 GET /users/me 만 옮겼다 (Kotlin UserController·GetUserService).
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
}

// NewHandler 를 만든다.
func NewHandler(db *pgxpool.Pool, features config.Features, authn *auth.Authenticator) *Handler {
	return &Handler{db: db, features: features, authn: authn}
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
