package gitops

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	goredis "github.com/redis/go-redis/v9"

	"github.com/durokukie/kukie-api/internal/apperr"
	"github.com/durokukie/kukie-api/internal/jsontime"
	"github.com/durokukie/kukie-api/internal/store"
)

// 팀에 Kukie GitHub App 을 설치하는 흐름 (Kotlin StartGitHubInstallService·HandleGitHubSetupService·…).
//
//  1. 팀 관리자가 설치를 시작하면 서명한 1회용 state 를 실은 GitHub 설치 링크를 준다.
//  2. GitHub 에서 설치를 마치면 브라우저가 Setup URL(/github-app/setup)로 돌아온다. 로그인 쿠키가 없는 요청이라 팀은 state 로만 안다.
//  3. state 를 확인한 뒤에만 GitHub 에 그 설치를 묻고, 팀에 묶는다. 그리고 웹 앱으로 돌려보낸다.

const (
	stateTTL      = 30 * time.Minute
	installWindow = 10 * time.Minute // 사용자 인증이 꺼져 있을 때, state 발급 뒤 이 안에 새로 생긴 설치만 묶는다
	setupSkew     = time.Minute
	stateType     = "github_install"
	nonceKey      = "github-install-state:"
)

// Gateway 는 이 흐름이 부르는 GitHub 이다 (*GitHub). GitHub App 설정이 없으면 늘 GITHUB_UNAVAILABLE 을 주는 것으로 바꾼다.
type Gateway interface {
	VerifiesInstaller() bool
	FindInstallation(ctx context.Context, installationID int64) (*InstallationInfo, error)
	UserInstallationIDs(ctx context.Context, code string) (map[int64]bool, error)
	InstallationRepositories(ctx context.Context, installationID int64) ([]RepoName, error)
	FindRepoInstallationID(ctx context.Context, repo RepoName) (int64, error)
	IssueRepoTokenByName(ctx context.Context, installationID int64, repo RepoName) (RepoToken, error)
	IssueRepoTokenByID(ctx context.Context, installationID, repositoryID int64) (RepoToken, error)
	RevokeRepoToken(ctx context.Context, installationID, repositoryID int64)
}

// Unconfigured 는 GITHUB_APP_ID·GITHUB_APP_PRIVATE_KEY 가 없을 때의 Gateway 다.
type Unconfigured struct{}

func (Unconfigured) VerifiesInstaller() bool { return false }
func (Unconfigured) FindInstallation(context.Context, int64) (*InstallationInfo, error) {
	return nil, ErrUnavailable
}
func (Unconfigured) UserInstallationIDs(context.Context, string) (map[int64]bool, error) {
	return nil, ErrUnavailable
}
func (Unconfigured) InstallationRepositories(context.Context, int64) ([]RepoName, error) {
	return nil, ErrUnavailable
}
func (Unconfigured) FindRepoInstallationID(context.Context, RepoName) (int64, error) {
	return 0, ErrUnavailable
}
func (Unconfigured) IssueRepoTokenByName(context.Context, int64, RepoName) (RepoToken, error) {
	return RepoToken{}, ErrUnavailable
}
func (Unconfigured) IssueRepoTokenByID(context.Context, int64, int64) (RepoToken, error) {
	return RepoToken{}, ErrUnavailable
}
func (Unconfigured) RevokeRepoToken(context.Context, int64, int64) {}

// Service 는 GitOps 업무 규칙이다.
type Service struct {
	db     *pgxpool.Pool
	rdb    goredis.Cmdable
	github Gateway
	secret []byte // state 서명 키 (JWT_SECRET). 로그인 토큰과 type 이 달라 서로 바꿔 쓸 수 없다
	slug   string
	webURL string // GitHub 웹 주소 (https://github.com)
	appURL string // 웹 앱 주소 (WEB_APP_URL). Setup 뒤 돌려보낼 곳
	logger *slog.Logger
	now    func() time.Time
}

// Config 는 Service 설정이다.
type Config struct {
	JWTSecret, Slug, GitHubWebURL, WebAppURL string
}

// NewService 를 만든다.
func NewService(db *pgxpool.Pool, rdb goredis.Cmdable, github Gateway, cfg Config, logger *slog.Logger) *Service {
	return &Service{db: db, rdb: rdb, github: github, secret: []byte(cfg.JWTSecret), slug: cfg.Slug, webURL: strings.TrimRight(cfg.GitHubWebURL, "/"),
		appURL: cfg.WebAppURL, logger: logger, now: func() time.Time { return time.Now().UTC() }}
}

// installState 는 설치를 시작한 팀과 사람이다. nonce 는 한 번만 쓸 수 있다.
type installState struct {
	TeamID, UserID uuid.UUID
	Nonce          string
	IssuedAt       time.Time
	ExpiresAt      time.Time
}

type stateClaims struct {
	jwt.RegisteredClaims
	Type   string `json:"type"`
	UserID string `json:"uid"`
}

func (s *Service) encodeState(st installState) (string, error) {
	return jwt.NewWithClaims(jwt.SigningMethodHS256, stateClaims{
		RegisteredClaims: jwt.RegisteredClaims{ID: st.Nonce, Subject: st.TeamID.String(),
			IssuedAt: jwt.NewNumericDate(st.IssuedAt), ExpiresAt: jwt.NewNumericDate(st.ExpiresAt)},
		Type: stateType, UserID: st.UserID.String(),
	}).SignedString(s.secret)
}

// decodeState 는 서명·만료·type 을 본다. 틀리면 false.
func (s *Service) decodeState(token string) (installState, bool) {
	var c stateClaims
	_, err := jwt.ParseWithClaims(token, &c, func(*jwt.Token) (any, error) { return s.secret, nil },
		jwt.WithValidMethods([]string{"HS256"}), jwt.WithExpirationRequired(), jwt.WithTimeFunc(s.now))
	if err != nil || c.Type != stateType || c.ID == "" || c.IssuedAt == nil {
		return installState{}, false
	}
	team, err1 := uuid.Parse(c.Subject)
	user, err2 := uuid.Parse(c.UserID)
	if err1 != nil || err2 != nil {
		return installState{}, false
	}
	return installState{TeamID: team, UserID: user, Nonce: c.ID, IssuedAt: c.IssuedAt.Time, ExpiresAt: c.ExpiresAt.Time}, true
}

// InstallLink 는 Kotlin GitHubInstallLinkResponse 다.
type InstallLink struct {
	InstallURL string           `json:"installUrl"`
	ExpiresAt  jsontime.Instant `json:"expiresAt"`
}

// StartInstall 은 팀에 GitHub App 을 설치할 GitHub 링크를 준다. state 는 서명했고 30분 안에 한 번만 쓸 수 있다.
func (s *Service) StartInstall(ctx context.Context, teamID, userID uuid.UUID) (InstallLink, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return InstallLink{}, err
	}
	issuedAt := s.now().Truncate(time.Second)
	st := installState{TeamID: teamID, UserID: userID, Nonce: hex.EncodeToString(b), IssuedAt: issuedAt, ExpiresAt: issuedAt.Add(stateTTL)}
	if err := s.rdb.Set(ctx, nonceKey+st.Nonce, teamID.String(), stateTTL).Err(); err != nil {
		return InstallLink{}, err
	}
	token, err := s.encodeState(st)
	if err != nil {
		return InstallLink{}, err
	}
	return InstallLink{InstallURL: s.webURL + "/apps/" + s.slug + "/installations/new?state=" + token, ExpiresAt: jsontime.InstantAt(st.ExpiresAt)}, nil
}

// StatusResponse 는 Kotlin GitHubAppStatusResponse 다.
type StatusResponse struct {
	Status        string                 `json:"status" enum:"INSTALLED,PENDING,NONE" doc:"설치가 있으면 INSTALLED, 조직 관리자 승인을 기다리면 PENDING"`
	RequestedAt   *jsontime.DateTime     `json:"requestedAt" doc:"조직 관리자 승인을 기다리기 시작한 때. 기다리는 요청이 없으면 null"`
	Installations []InstallationResponse `json:"installations"`
}

// InstallationResponse 는 팀에 묶인 설치 하나다.
type InstallationResponse struct {
	InstallationID      int64             `json:"installationId"`
	Account             string            `json:"account"`
	AccountType         string            `json:"accountType"`
	RepositorySelection string            `json:"repositorySelection" doc:"all(계정의 모든 레포) 또는 selected(고른 레포만)"`
	Repositories        []string          `json:"repositories" doc:"설치가 볼 수 있는 레포 (소문자 owner/repo)"`
	Suspended           bool              `json:"suspended"`
	InstalledAt         jsontime.DateTime `json:"installedAt"`
}

func statusOfTeam(installations []store.TblGithubInstallation, request *store.TblGithubInstallRequest) StatusResponse {
	out := StatusResponse{Status: "NONE", Installations: make([]InstallationResponse, len(installations))}
	if request != nil {
		out.Status = "PENDING"
		at := jsontime.At(request.RequestedAt)
		out.RequestedAt = &at
	}
	if len(installations) > 0 {
		out.Status = "INSTALLED"
	}
	for i, in := range installations {
		repos := []string{}
		_ = json.Unmarshal(in.Repositories, &repos)
		out.Installations[i] = InstallationResponse{
			InstallationID: in.InstallationID, Account: in.AccountLogin, AccountType: in.AccountType,
			RepositorySelection: in.RepositorySelection, Repositories: repos, Suspended: in.Suspended,
			InstalledAt: jsontime.At(in.CreatedAt),
		}
	}
	return out
}

func (s *Service) teamStatus(ctx context.Context, q *store.Queries, teamID uuid.UUID, installations []store.TblGithubInstallation) (StatusResponse, error) {
	req, err := q.GetGitHubInstallRequest(ctx, teamID)
	if errors.Is(err, pgx.ErrNoRows) {
		return statusOfTeam(installations, nil), nil
	}
	if err != nil {
		return StatusResponse{}, err
	}
	return statusOfTeam(installations, &req), nil
}

// Status 는 팀의 GitHub App 설치 상태다.
func (s *Service) Status(ctx context.Context, teamID uuid.UUID) (StatusResponse, error) {
	q := store.New(s.db)
	installations, err := q.ListGitHubInstallationsByTeam(ctx, teamID)
	if err != nil {
		return StatusResponse{}, err
	}
	return s.teamStatus(ctx, q, teamID, installations)
}

// Refresh 는 팀에 묶인 설치를 GitHub 에서 다시 읽는다. GitHub 를 부르는 동안 DB 연결을 쥐지 않게 트랜잭션을 걸지 않는다.
func (s *Service) Refresh(ctx context.Context, teamID uuid.UUID) (StatusResponse, error) {
	q := store.New(s.db)
	installations, err := q.ListGitHubInstallationsByTeam(ctx, teamID)
	if err != nil {
		return StatusResponse{}, err
	}
	for i, in := range installations {
		info, err := s.github.FindInstallation(ctx, in.InstallationID)
		if err != nil {
			return StatusResponse{}, err
		}
		if info == nil {
			continue
		}
		repos, err := s.repositoriesOf(ctx, info)
		if err != nil {
			return StatusResponse{}, err
		}
		if installations[i], err = q.RefreshGitHubInstallation(ctx, store.RefreshGitHubInstallationParams{
			ID: in.ID, AccountLogin: info.AccountLogin, AccountType: info.AccountType, RepositorySelection: info.RepositorySelection,
			Repositories: repos, Suspended: info.Suspended, UpdatedAt: s.now(),
		}); err != nil {
			return StatusResponse{}, err
		}
	}
	return s.teamStatus(ctx, q, teamID, installations)
}

// repositoriesOf 는 설치가 볼 수 있는 레포 이름(JSON 배열)이다. 정지된 설치는 빈 목록.
func (s *Service) repositoriesOf(ctx context.Context, info *InstallationInfo) ([]byte, error) {
	names := []string{}
	if !info.Suspended {
		repos, err := s.github.InstallationRepositories(ctx, info.InstallationID)
		if err != nil {
			return nil, err
		}
		for _, r := range repos {
			names = append(names, r.FullName())
		}
	}
	return json.Marshal(names)
}

// SetupInput 은 GitHub 이 Setup URL 로 보낸 값이다. installation_id 는 주소에 실려 와 고칠 수 있다.
type SetupInput struct {
	InstallationID *int64
	SetupAction    string
	State          *string
	Code           string
}

// Setup 결과 (웹 앱 주소의 result)
const (
	outcomeInstalled = "installed"
	outcomeUpdated   = "updated"
	outcomeRequested = "requested"
)

// Setup 은 GitHub 이 설치 뒤 보낸 브라우저 요청을 처리하고, 웹 앱으로 돌려보낼 주소를 준다 (Kotlin GitHubSetupController).
// 업무 오류는 웹 앱 주소에 result=failed&error=<code> 로 싣는다. 그 밖의 오류(DB 등)만 error 로 돌려준다.
func (s *Service) Setup(ctx context.Context, in SetupInput) (string, error) {
	outcome, teamID, err := s.setup(ctx, in)
	var query [][2]string
	var appErr *apperr.Error
	switch {
	case err == nil:
		query = append(query, [2]string{"result", outcome})
		if teamID != nil {
			query = append(query, [2]string{"teamId", teamID.String()})
		}
	case errors.As(err, &appErr):
		query = append(query, [2]string{"result", "failed"}, [2]string{"error", appErr.Code})
	default:
		return "", err
	}
	u := s.appURL + "/github-app/setup"
	for i, kv := range query {
		sep := "&"
		if i == 0 {
			sep = "?"
		}
		u += sep + url.QueryEscape(kv[0]) + "=" + url.QueryEscape(kv[1])
	}
	return u, nil
}

func (s *Service) setup(ctx context.Context, in SetupInput) (string, *uuid.UUID, error) {
	// GitHub 설정에서 레포 고르기를 바꾸면 state 없이 온다. 누가 보냈는지 모르니 아무것도 읽거나 바꾸지 않는다
	if in.State == nil && in.SetupAction == "update" {
		return outcomeUpdated, nil, nil
	}
	st, err := s.consumeState(ctx, in.State)
	if err != nil {
		return "", nil, err
	}
	switch in.SetupAction {
	case "request":
		// 조직 관리자의 승인을 기다린다. 승인되면 관리자가 GitHub 에서 설치를 마치고, 팀은 설치를 한 번 더 눌러 묶는다
		if err := store.New(s.db).SaveGitHubInstallRequest(ctx, store.SaveGitHubInstallRequestParams{
			TeamID: st.TeamID, RequestedBy: st.UserID, RequestedAt: s.now(),
		}); err != nil {
			return "", nil, err
		}
		return outcomeRequested, &st.TeamID, nil
	case "install", "update":
		if in.InstallationID == nil {
			return "", nil, ErrInstallationNotFound
		}
		outcome, err := s.install(ctx, st, *in.InstallationID, in)
		return outcome, &st.TeamID, err
	default:
		return "", nil, ErrInvalidInstallState
	}
}

// consumeState 는 state 를 확인하고 nonce 를 한 번만 꺼낸다 (Redis GETDEL). GitHub 를 부르기 전에 한다:
// 누구나 부를 수 있는 주소라 앱 rate limit 을 쓰게 하면 안 된다.
func (s *Service) consumeState(ctx context.Context, token *string) (installState, error) {
	if token == nil {
		return installState{}, ErrInvalidInstallState
	}
	st, ok := s.decodeState(*token)
	if !ok {
		return installState{}, ErrInvalidInstallState
	}
	team, err := s.rdb.GetDel(ctx, nonceKey+st.Nonce).Result()
	if errors.Is(err, goredis.Nil) {
		return installState{}, ErrInvalidInstallState
	}
	if err != nil {
		return installState{}, err
	}
	if team != st.TeamID.String() {
		return installState{}, ErrInvalidInstallState
	}
	return st, nil
}

// install 은 설치를 팀에 묶는다. 이미 다른 팀에 묶인 설치는 받지 않는다. 아직 묶이지 않은 설치는 설치한 사람이 그 설치에
// 접근할 수 있을 때만 묶는다: 사용자 인증이 켜져 있으면 GitHub 의 /user/installations 로, 아니면 state 를 발급한 뒤 새로 생긴
// 설치인지로. GitHub 를 부르는 동안 DB 연결을 쥐지 않게 트랜잭션을 걸지 않는다.
func (s *Service) install(ctx context.Context, st installState, installationID int64, in SetupInput) (string, error) {
	q := store.New(s.db)
	existing, err := q.GetGitHubInstallation(ctx, installationID)
	found := err == nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	if found && existing.TeamID != st.TeamID {
		return "", ErrInstallationTaken
	}
	if !found && s.github.VerifiesInstaller() {
		if in.Code == "" {
			return "", ErrInstallationNotVerified
		}
		ids, err := s.github.UserInstallationIDs(ctx, in.Code)
		if err != nil {
			return "", err
		}
		if !ids[installationID] {
			return "", ErrInstallationNotVerified
		}
	}
	info, err := s.github.FindInstallation(ctx, installationID)
	if err != nil {
		return "", err
	}
	if info == nil {
		return "", ErrInstallationNotFound
	}
	if !found && !s.github.VerifiesInstaller() {
		// 이 state 로 방금 새로 만든 설치만 묶는다: Kukie 밖에서 미리 설치해 둔 남의 설치를 id 만 바꿔 가져가지 못하게 한다
		earliest := st.IssuedAt.Add(-setupSkew)
		latest := minTime(st.IssuedAt.Add(installWindow), s.now()).Add(setupSkew)
		if in.SetupAction != "install" || info.CreatedAt.Before(earliest) || info.CreatedAt.After(latest) {
			return "", ErrInstallationNotVerified
		}
	}
	repos, err := s.repositoriesOf(ctx, info)
	if err != nil {
		return "", err
	}
	if found {
		_, err = q.RefreshGitHubInstallation(ctx, store.RefreshGitHubInstallationParams{
			ID: existing.ID, AccountLogin: info.AccountLogin, AccountType: info.AccountType,
			RepositorySelection: info.RepositorySelection, Repositories: repos, Suspended: info.Suspended, UpdatedAt: s.now(),
		})
	} else {
		_, err = q.CreateGitHubInstallation(ctx, store.CreateGitHubInstallationParams{
			ID: uuid.Must(uuid.NewV7()), TeamID: st.TeamID, InstallationID: installationID, AccountLogin: info.AccountLogin,
			AccountType: info.AccountType, RepositorySelection: info.RepositorySelection, Repositories: repos,
			Suspended: info.Suspended, InstalledBy: st.UserID, CreatedAt: s.now(),
		})
	}
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "23505" {
		return "", ErrInstallationTaken // 같은 설치를 두 팀이 동시에 묶으려 했다
	}
	if err != nil {
		return "", err
	}
	if err := q.DeleteGitHubInstallRequest(ctx, st.TeamID); err != nil {
		return "", err
	}
	if !found && in.SetupAction == "install" {
		return outcomeInstalled, nil
	}
	return outcomeUpdated, nil
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
