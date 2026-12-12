package auth

import (
	"github.com/durokukie/kukie-api/internal/mail"
	"github.com/durokukie/kukie-api/internal/verification"

	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	goredis "github.com/redis/go-redis/v9"

	"github.com/durokukie/kukie-api/internal/store"
)

// TokenPair 는 로그인·재발급 결과다 (Kotlin TokenResponse).
type TokenPair struct {
	AccessToken  string
	RefreshToken string
}

// ProfileFetcher 는 인가 코드로 프로필을 가져오는 것이다. *GitHub 이 이 모양이고, 시험에서는 가짜를 넣는다.
type ProfileFetcher interface {
	FetchProfile(ctx context.Context, code, redirectURI, codeVerifier string) (Profile, error)
}

// Service 는 로그인·재발급·로그아웃이다 (Kotlin OAuthLogInService·LogInSessions·RefreshTokenService·LogOutService).
type Service struct {
	db       *pgxpool.Pool
	tokens   *Tokens
	sessions *SessionStore
	github   ProfileFetcher
	google   ProfileFetcher  // WithGoogle. 없으면 Google 로그인은 401 OAUTH_LOGIN_FAILED
	handoff  goredis.Cmdable // WithHandoff
	now      func() time.Time
	// 이메일 로그인·비밀번호 재설정 (WithEmail)
	codes  *verification.Store
	mailer mail.Sender
}

// NewService 를 만든다.
func NewService(db *pgxpool.Pool, tokens *Tokens, sessions *SessionStore, github ProfileFetcher) *Service {
	return &Service{db: db, tokens: tokens, sessions: sessions, github: github, now: time.Now}
}

// 회원 표의 유니크 제약 이름 (Flyway V1·V32 가 만든 것). 동시 가입 충돌을 가리는 데 쓴다.
const (
	emailUniqueConstraint    = "tbl_user_email_key"
	githubIDUniqueConstraint = "tbl_user_github_id_key"
	nameMaxLength            = 50
	githubLoginMaxLength     = 39
	avatarURLMaxLength       = 500
)

// WithGoogle 은 Google 로그인을 붙인다.
func (s *Service) WithGoogle(google ProfileFetcher) *Service {
	s.google = google
	return s
}

// OAuthLogIn 은 제공자(github·google) 인가 코드로 로그인한다. 처음이면 가입시키고 signedUp=true 를 준다.
//
// 제공자 호출은 트랜잭션 밖에서 한다. 동시 가입으로 유니크 제약이 부딪히면 다시 조회해 복구한다 (Kotlin 과 같다).
func (s *Service) OAuthLogIn(ctx context.Context, provider, code, redirectURI, codeVerifier string) (TokenPair, bool, error) {
	fetcher := s.github
	if provider == "google" {
		fetcher = s.google
	}
	if fetcher == nil {
		return TokenPair{}, false, ErrOAuthLogInFailed
	}
	profile, err := fetcher.FetchProfile(ctx, code, redirectURI, codeVerifier)
	if err != nil {
		return TokenPair{}, false, err
	}
	user, signedUp, err := s.findOrCreateUser(ctx, profile)
	if err != nil {
		return TokenPair{}, false, err
	}
	pair, err := s.openSession(ctx, user.ID)
	return pair, signedUp, err
}

// normalizeEmail 은 Kotlin Email 값 객체와 같다: 앞뒤 공백을 지우고 소문자로.
func normalizeEmail(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

func (s *Service) findOrCreateUser(ctx context.Context, p Profile) (store.TblUser, bool, error) {
	q := store.New(s.db)
	email := normalizeEmail(p.Email)

	user, err := q.GetUserByEmail(ctx, email)
	switch {
	case err == nil:
		u, err := s.refreshed(ctx, user, p)
		return u, false, err
	case !errors.Is(err, pgx.ErrNoRows):
		return store.TblUser{}, false, err
	}

	// 새 회원. GitHub 계정이 이미 다른 회원에게 연결돼 있으면 연결 없이 가입시킨다
	created, err := s.createUser(ctx, q, p, email, true)
	switch constraintOf(err) {
	case "":
		return created, err == nil, err
	case emailUniqueConstraint:
		// 그사이 같은 이메일로 누가 가입했다 → 그 회원으로 로그인
		user, err := q.GetUserByEmail(ctx, email)
		return user, false, err
	case githubIDUniqueConstraint:
		// 방금 다른 회원이 같은 GitHub 계정을 연결했다. 가입은 막지 않고 연결만 뺀다
		created, err := s.createUser(ctx, q, p, email, false)
		if constraintOf(err) == emailUniqueConstraint {
			user, err := q.GetUserByEmail(ctx, email)
			return user, false, err
		}
		return created, err == nil, err
	default:
		return store.TblUser{}, false, err
	}
}

func (s *Service) createUser(ctx context.Context, q *store.Queries, p Profile, email string, withGitHub bool) (store.TblUser, error) {
	params := store.CreateUserParams{
		ID:        uuid.Must(uuid.NewV7()), // Kotlin UuidCreator.getTimeOrderedEpoch() 와 같은 UUIDv7
		Name:      truncate(p.Name, nameMaxLength),
		Email:     email,
		AvatarUrl: validAvatar(p.AvatarURL),
		CreatedAt: s.now().UTC(),
	}
	if withGitHub && p.GitHubID > 0 {
		taken, err := q.ExistsUserByGitHubID(ctx, &p.GitHubID)
		if err != nil {
			return store.TblUser{}, err
		}
		if !taken {
			params.GithubID = &p.GitHubID
			params.GithubLogin = ptr(truncate(p.GitHubLogin, githubLoginMaxLength))
		}
	}
	return q.CreateUser(ctx, params)
}

// refreshed 는 이미 있는 회원의 사진·GitHub 연결을 새 프로필로 맞춘다. 바뀐 것이 없으면 쓰지 않는다.
func (s *Service) refreshed(ctx context.Context, user store.TblUser, p Profile) (store.TblUser, error) {
	if _, changed, err := s.applyProfile(ctx, store.New(s.db), user, p); err != nil || !changed {
		return user, err
	}

	// 연결 API 가 그사이 연결한 계정을 덮지 않게 회원 행을 잠그고 다시 판단한다.
	// pgx.BeginTxFunc 는 함수가 error 없이 끝나면 커밋, error 면 롤백한다.
	var updated store.TblUser
	err := pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{}, func(tx pgx.Tx) error {
		q := store.New(tx)
		locked, err := q.LockUserByID(ctx, user.ID)
		if err != nil {
			return err
		}
		next, changed, err := s.applyProfile(ctx, q, locked, p)
		if err != nil || !changed {
			updated = locked
			return err
		}
		updated, err = q.UpdateUserGitHubProfile(ctx, store.UpdateUserGitHubProfileParams{
			ID: locked.ID, AvatarUrl: next.AvatarUrl, GithubID: next.GithubID, GithubLogin: next.GithubLogin,
			UpdatedAt: s.now().UTC(),
		})
		return err
	})
	if constraintOf(err) == githubIDUniqueConstraint {
		// 방금 다른 회원이 같은 GitHub 계정을 연결했다. 로그인은 막지 않는다
		return store.New(s.db).GetUserByEmail(ctx, user.Email)
	}
	return updated, err
}

// applyProfile 은 Kotlin User.refresh 다: 사진을 바꾸고, GitHub 계정이 비어 있으면 연결한다.
// 로그인은 있던 연결을 바꾸거나 다른 회원에게서 가져오지 않는다. 그것은 회원이 직접 하는 연결 API 만 한다.
func (s *Service) applyProfile(ctx context.Context, q *store.Queries, u store.TblUser, p Profile) (store.TblUser, bool, error) {
	before := fmt.Sprint(deref(u.AvatarUrl), deref64(u.GithubID), deref(u.GithubLogin))

	if a := validAvatar(p.AvatarURL); a != nil {
		u.AvatarUrl = a
	}
	switch {
	case p.GitHubID <= 0:
		// Google 처럼 GitHub 계정이 없는 로그인은 연결을 건드리지 않는다 (Kotlin linkGitHubIfFree 의 profile.gitHub == null)
	case u.GithubID != nil && *u.GithubID == p.GitHubID:
		u.GithubLogin = ptr(truncate(p.GitHubLogin, githubLoginMaxLength)) // 계정명이 바뀌었을 수 있다
	case u.GithubID == nil:
		taken, err := q.ExistsUserByGitHubID(ctx, &p.GitHubID)
		if err != nil {
			return u, false, err
		}
		if !taken {
			u.GithubID, u.GithubLogin = &p.GitHubID, ptr(truncate(p.GitHubLogin, githubLoginMaxLength))
		}
	}

	after := fmt.Sprint(deref(u.AvatarUrl), deref64(u.GithubID), deref(u.GithubLogin))
	return u, before != after, nil
}

// openSession 은 로그인마다 새 세션을 열고 그 세션의 토큰을 낸다 (Kotlin LogInSessions).
func (s *Service) openSession(ctx context.Context, userID uuid.UUID) (TokenPair, error) {
	sessionID := uuid.NewString()
	access, err := s.tokens.Access(userID, sessionID)
	if err != nil {
		return TokenPair{}, err
	}
	refresh, err := s.tokens.Refresh(userID, sessionID)
	if err != nil {
		return TokenPair{}, err
	}
	if err := s.sessions.Create(ctx, userID, sessionID, refresh); err != nil {
		return TokenPair{}, err
	}
	return TokenPair{AccessToken: access, RefreshToken: refresh}, nil
}

// Refresh 는 보낸 리프레시 토큰의 세션만 돌린다. 다른 창·기기의 세션은 건드리지 않는다.
func (s *Service) Refresh(ctx context.Context, refreshToken string) (TokenPair, error) {
	sub, ok, err := s.tokens.Parse(refreshToken, TypeRefresh)
	if err != nil {
		return TokenPair{}, err
	}
	if !ok {
		return TokenPair{}, ErrInvalidToken
	}
	if sub.SessionID == "" {
		// 세션 도입 전 토큰. 옛 키와 맞으면 한 번 받아 주고 새 세션으로 옮긴다. 배포만으로 로그아웃되지 않게 한다
		taken, err := s.sessions.TakeLegacy(ctx, sub.UserID, refreshToken)
		if err != nil {
			return TokenPair{}, err
		}
		if !taken {
			return TokenPair{}, ErrInvalidToken
		}
		return s.openSession(ctx, sub.UserID)
	}

	access, err := s.tokens.Access(sub.UserID, sub.SessionID)
	if err != nil {
		return TokenPair{}, err
	}
	next, err := s.tokens.Refresh(sub.UserID, sub.SessionID)
	if err != nil {
		return TokenPair{}, err
	}
	rotation, current, err := s.sessions.Rotate(ctx, sub.UserID, sub.SessionID, refreshToken, next)
	switch {
	case err != nil:
		return TokenPair{}, err
	case rotation == Rotated:
		return TokenPair{AccessToken: access, RefreshToken: next}, nil
	case rotation == RecentlyRotated:
		return TokenPair{AccessToken: access, RefreshToken: current}, nil
	default: // Reused, Missing
		return TokenPair{}, ErrInvalidToken
	}
}

// LogOut 은 지금 쓰는 세션만 끊는다. 세션 id 가 없으면 세션 도입 전 액세스 토큰이라 옛 키를 지운다.
func (s *Service) LogOut(ctx context.Context, sub Subject) error {
	if sub.SessionID != "" {
		return s.sessions.Delete(ctx, sub.UserID, sub.SessionID)
	}
	return s.sessions.DeleteLegacy(ctx, sub.UserID)
}

// constraintOf 는 유니크 제약 위반(23505)이면 그 제약 이름을, 아니면 "" 를 준다.
func constraintOf(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return pgErr.ConstraintName
	}
	return ""
}

// validAvatar 는 https 만 받는다(화면이 img 로 띄운다). 사진을 안 주는 로그인은 있던 사진을 지우지 않는다.
func validAvatar(url string) *string {
	if strings.HasPrefix(url, "https://") && len(url) <= avatarURLMaxLength {
		return &url
	}
	return nil
}

// truncate 는 글자(rune) 수로 자른다. Go 문자열은 바이트라서 그냥 자르면 한글이 깨진다.
func truncate(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

func ptr[T any](v T) *T { return &v } // 제네릭 함수: 어떤 타입이든 값의 포인터를 만든다

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func deref64(p *int64) int64 {
	if p == nil {
		return 0
	}
	return *p
}
