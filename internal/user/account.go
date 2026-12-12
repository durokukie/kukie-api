package user

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/durokukie/kukie-api/internal/apperr"
	"github.com/durokukie/kukie-api/internal/mail"
	"github.com/durokukie/kukie-api/internal/password"
	"github.com/durokukie/kukie-api/internal/store"
	"github.com/durokukie/kukie-api/internal/verification"
)

// 회원 오류 (Kotlin UserErrorCode)
var (
	ErrDuplicatedEmail         = apperr.New(http.StatusConflict, "DUPLICATED_EMAIL", "이미 가입된 이메일입니다.")
	ErrInvalidVerificationCode = apperr.New(http.StatusBadRequest, "INVALID_VERIFICATION_CODE", "잘못된 인증 번호이거나 만료되었습니다.")
	ErrPasswordNotSet          = apperr.New(http.StatusBadRequest, "PASSWORD_NOT_SET", "비밀번호가 설정되지 않은 계정입니다. 이메일 인증으로 비밀번호를 설정해 주세요.")
	ErrInvalidCurrentPassword  = apperr.New(http.StatusBadRequest, "INVALID_CURRENT_PASSWORD", "현재 비밀번호가 올바르지 않습니다.")
	ErrSamePassword            = apperr.New(http.StatusBadRequest, "SAME_PASSWORD", "새 비밀번호가 현재 비밀번호와 같습니다.")
)

// emailUniqueConstraint 는 tbl_user.email 의 유니크 제약 이름이다 (Kotlin User.EMAIL_UNIQUE_CONSTRAINT).
const emailUniqueConstraint = "tbl_user_email_key"

// Accounts 는 이메일 계정 일이다 (Kotlin CreateUserService·SendVerificationCodeService·UpdateUserService·ChangePasswordService).
type Accounts struct {
	db     *pgxpool.Pool
	codes  *verification.Store
	mailer mail.Sender
	now    func() time.Time
}

// NewAccounts 를 만든다.
func NewAccounts(db *pgxpool.Pool, codes *verification.Store, mailer mail.Sender) *Accounts {
	return &Accounts{db: db, codes: codes, mailer: mailer, now: func() time.Time { return time.Now().UTC() }}
}

// NormalizeEmail 은 Kotlin Email 값 객체처럼 trim + 소문자다.
func NormalizeEmail(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

// SendVerificationCode 는 가입 인증 코드를 메일로 보낸다. 이미 가입한 이메일이면 409.
func (a *Accounts) SendVerificationCode(ctx context.Context, email string) error {
	email = NormalizeEmail(email)
	exists, err := store.New(a.db).ExistsUserByEmail(ctx, email)
	if err != nil {
		return err
	}
	if exists {
		return ErrDuplicatedEmail
	}
	code, err := verification.NewCode()
	if err != nil {
		return err
	}
	if err := a.codes.Save(ctx, verification.SignUp, email, code); err != nil {
		return err
	}
	subject, body, err := mail.VerificationCode(code, int(verification.Expiration/time.Minute))
	if err != nil {
		return err
	}
	return a.mailer.Send(ctx, email, subject, body)
}

// Create 는 가입이다. 인증 코드가 맞아야 하고, 쓰고 나면 코드를 지운다.
func (a *Accounts) Create(ctx context.Context, name, email, raw, code string) error {
	email = NormalizeEmail(email)
	q := store.New(a.db)
	exists, err := q.ExistsUserByEmail(ctx, email)
	if err != nil {
		return err
	}
	if exists {
		return ErrDuplicatedEmail
	}
	saved, err := a.codes.Find(ctx, verification.SignUp, email)
	if err != nil {
		return err
	}
	if saved == "" || saved != code {
		return ErrInvalidVerificationCode
	}
	hash, err := password.Hash(raw)
	if err != nil {
		return err
	}
	now := a.now()
	_, err = q.CreateUser(ctx, store.CreateUserParams{ID: uuid.Must(uuid.NewV7()), Name: name, Email: email, Password: &hash, CreatedAt: now})
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.ConstraintName == emailUniqueConstraint {
		return ErrDuplicatedEmail
	}
	if err != nil {
		return err
	}
	return a.codes.Delete(ctx, verification.SignUp, email)
}

// UpdateName 은 이름을 바꾼다. 같은 이름이면 쓰지 않는다 (JPA 는 바뀐 것이 없으면 updated_at 도 그대로다).
func (a *Accounts) UpdateName(ctx context.Context, userID uuid.UUID, name string) (store.TblUser, error) {
	q := store.New(a.db)
	u, err := q.GetUserByID(ctx, userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return store.TblUser{}, ErrUserNotFound
	}
	if err != nil || u.Name == name {
		return u, err
	}
	return q.UpdateUserName(ctx, store.UpdateUserNameParams{ID: userID, Name: name, UpdatedAt: a.now()})
}

// ChangePassword 는 비밀번호를 바꾼다. 비밀번호가 없는 계정(소셜 가입)·현재 비밀번호 틀림·같은 비밀번호는 400.
func (a *Accounts) ChangePassword(ctx context.Context, userID uuid.UUID, current, next string) error {
	q := store.New(a.db)
	u, err := q.GetUserByID(ctx, userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrUserNotFound
	}
	if err != nil {
		return err
	}
	if u.Password == nil {
		return ErrPasswordNotSet
	}
	if !password.Matches(u.Password, current) {
		return ErrInvalidCurrentPassword
	}
	if current == next {
		return ErrSamePassword
	}
	hash, err := password.Hash(next)
	if err != nil {
		return err
	}
	return q.UpdateUserPassword(ctx, store.UpdateUserPasswordParams{ID: userID, Password: &hash, UpdatedAt: a.now()})
}
