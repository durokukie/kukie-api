package auth

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/durokukie/kukie-api/internal/apperr"
	"github.com/durokukie/kukie-api/internal/mail"
	"github.com/durokukie/kukie-api/internal/password"
	"github.com/durokukie/kukie-api/internal/store"
	"github.com/durokukie/kukie-api/internal/verification"
)

// 이메일 로그인·비밀번호 재설정 오류 (Kotlin AuthErrorCode·UserErrorCode)
var (
	ErrInvalidCredentials      = apperr.New(http.StatusUnauthorized, "INVALID_CREDENTIALS", "이메일 또는 비밀번호가 올바르지 않습니다.")
	errInvalidVerificationCode = apperr.New(http.StatusBadRequest, "INVALID_VERIFICATION_CODE", "잘못된 인증 번호이거나 만료되었습니다.")
)

// WithEmail 은 이메일 로그인·비밀번호 재설정에 쓸 코드 저장소와 메일을 둔다.
func (s *Service) WithEmail(codes *verification.Store, mailer mail.Sender) *Service {
	s.codes, s.mailer = codes, mailer
	return s
}

func normalize(email string) string { return strings.ToLower(strings.TrimSpace(email)) }

// LogIn 은 이메일·비밀번호 로그인이다 (Kotlin LogInService). 없는 이메일과 틀린 비밀번호를 가리지 않고 같은 401 을 준다.
func (s *Service) LogIn(ctx context.Context, email, raw string) (TokenPair, error) {
	u, err := store.New(s.db).GetUserByEmail(ctx, normalize(email))
	if errors.Is(err, pgx.ErrNoRows) {
		return TokenPair{}, ErrInvalidCredentials
	}
	if err != nil {
		return TokenPair{}, err
	}
	if !password.Matches(u.Password, raw) {
		return TokenPair{}, ErrInvalidCredentials
	}
	return s.openSession(ctx, u.ID)
}

// SendPasswordResetCode 는 재설정 코드를 메일로 보낸다 (Kotlin SendPasswordResetCodeService).
// 가입 여부를 드러내지 않도록 가입하지 않은 이메일에도 같은 응답을 준다.
func (s *Service) SendPasswordResetCode(ctx context.Context, email string) error {
	email = normalize(email)
	exists, err := store.New(s.db).ExistsUserByEmail(ctx, email)
	if err != nil || !exists {
		return err
	}
	code, err := verification.NewCode()
	if err != nil {
		return err
	}
	if err := s.codes.Save(ctx, verification.PasswordReset, email, code); err != nil {
		return err
	}
	subject, body, err := mail.PasswordResetCode(code, int(verification.Expiration/time.Minute))
	if err != nil {
		return err
	}
	return s.mailer.Send(ctx, email, subject, body)
}

// ResetPassword 는 재설정 코드로 비밀번호를 바꾼다 (Kotlin ResetPasswordService). 쓰고 나면 코드를 지운다.
func (s *Service) ResetPassword(ctx context.Context, email, code, next string) error {
	email = normalize(email)
	saved, err := s.codes.Find(ctx, verification.PasswordReset, email)
	if err != nil {
		return err
	}
	if saved == "" || saved != code {
		return errInvalidVerificationCode
	}
	q := store.New(s.db)
	u, err := q.GetUserByEmail(ctx, email)
	if errors.Is(err, pgx.ErrNoRows) {
		return errInvalidVerificationCode
	}
	if err != nil {
		return err
	}
	hash, err := password.Hash(next)
	if err != nil {
		return err
	}
	if err := q.UpdateUserPassword(ctx, store.UpdateUserPasswordParams{ID: u.ID, Password: &hash, UpdatedAt: s.now().UTC()}); err != nil {
		return err
	}
	return s.codes.Delete(ctx, verification.PasswordReset, email)
}
