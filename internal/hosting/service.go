package hosting

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	goredis "github.com/redis/go-redis/v9"

	"github.com/durokukie/kukie-api/internal/jsontime"
	"github.com/durokukie/kukie-api/internal/store"
)

// Settings 는 호스팅 서비스의 설정이다.
type Settings struct {
	Enabled bool
	// GitHubApp 은 호스팅용 GitHub App 의 slug 다 (github.com/apps/<slug>).
	GitHubApp string
	// AgentPollWait·AgentDeployWait 은 에이전트 요청을 붙잡는 최대 시간이다.
	AgentPollWait, AgentDeployWait time.Duration
	// WebAppURL 은 허용 화면 주소에 쓴다 (끝의 / 없음).
	WebAppURL string
	// GitHubClientID·Secret 은 GitHub 공개 프로필을 읽을 때 붙인다 (시간당 한도를 다른 요청과 나눠 쓰지 않게).
	GitHubClientID, GitHubClientSecret string
}

// Service 는 호스팅 경로들이 쓰는 일이다 (Kotlin 의 Get…/Start…/Send… Service 들).
type Service struct {
	apps     *Apps
	keys     *Keys
	logins   loginStore
	rate     RateLimit
	cooldown cooldown
	queue    CommandQueue
	uploads  UploadStore
	polls    *LongPolls
	settings Settings
	logger   *slog.Logger
	http     *http.Client
	// GitHubAPI 는 회원의 GitHub 계정을 다시 읽는 주소다 (Kotlin 은 https://api.github.com 고정). 시험에서 가짜로 바꾼다.
	GitHubAPI string
	// pollInterval 은 토큰을 기다리며 다시 보는 간격이다 (Kotlin 1초). checkInterval 은 배포 결과를 다시 보는 간격이다 (3초).
	pollInterval, checkInterval time.Duration
	now                         func() time.Time
	redis                       goredis.Cmdable
	analyzer                    *Analyzer
	// async 는 시작 명령 재시도를 뒤에서 돌린다 (Kotlin 가상 스레드 실행기). 시험에서 바꿀 수 있다.
	async func(func())
}

// Deps 는 Service 가 쓰는 바깥 부품이다.
type Deps struct {
	DB      *pgxpool.Pool
	Redis   goredis.Cmdable
	State   StateStore
	Uploads UploadStore
	Queue   CommandQueue
	Logger  *slog.Logger
	// Analyzer 는 배포 실패 AI 분석·시작 명령 고르기다.
	Analyzer *Analyzer
}

// NewService 를 만든다.
func NewService(d Deps, s Settings) *Service {
	return &Service{
		apps: NewApps(s.Enabled, d.State, store.New(d.DB), d.Logger), keys: NewKeys(d.DB), logins: loginStore{d.Redis},
		rate: RateLimit{d.Redis}, cooldown: cooldown{d.Redis}, queue: d.Queue, uploads: d.Uploads, polls: NewLongPolls(),
		settings: s, logger: d.Logger, http: &http.Client{Timeout: 5 * time.Second}, GitHubAPI: "https://api.github.com",
		pollInterval: time.Second, checkInterval: checkInterval, now: time.Now, redis: d.Redis, analyzer: d.Analyzer,
		async: func(f func()) { go f() },
	}
}

// Keys 는 에이전트 키 확인이다 (인증 미들웨어가 쓴다).
func (s *Service) Keys() *Keys { return s.keys }

// HostingCommandResponse 는 Kotlin HostingCommandResponse 다.
type HostingCommandResponse struct {
	CommandID string `json:"commandId" doc:"배포 시작과 재배포는 앱의 latest.commandId 가 이 값이 되면 시작된 것이다"`
}

// send 는 명령을 큐에 넣는다 (Kotlin HostingCommandSender). 같은 대상에 같은 명령을 방금 보냈으면 넣지 않는다.
// check 는 대기 시간을 잡은 뒤, 큐에 넣기 전에 부른다. 여기서 거절하면 대기 시간은 풀지 않는다.
func (s *Service) send(ctx context.Context, userID uuid.UUID, c HostingCommand, check func() error) (*HostingCommandResponse, error) {
	ok, err := s.cooldown.tryStart(ctx, c)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrCommandTooSoon
	}
	if check != nil {
		if err := check(); err != nil {
			return nil, err
		}
	}
	if err := s.queue.Send(ctx, c); err != nil {
		s.cooldown.release(ctx, c)
		return nil, err
	}
	s.logger.Info("호스팅 명령을 보냈습니다", "user", userID, "type", c.Type, "app", c.Team+"/"+c.Target(), "command", c.CommandID)
	return &HostingCommandResponse{CommandID: c.CommandID}, nil
}

// ===== 앱 목록 =====

// HostingAppsResponse 는 Kotlin HostingAppsResponse 다.
type HostingAppsResponse struct {
	GitHubLogin  *string                      `json:"githubLogin" doc:"연결한 GitHub 계정명. null 이면 Kukie 계정으로 쓰고 있어 업로드로만 배포한다"`
	Team         string                       `json:"team" doc:"앱 주소에 들어가는 팀 이름(<앱>--<팀>)"`
	Joined       bool                         `json:"joined" doc:"호스팅을 쓸 수 있는 계정인지. false 면 사용 신청(POST /hosting/membership)을 먼저 해야 한다"`
	ClosesOn     string                       `json:"closesOn" doc:"서비스 종료일. 이날 앱과 데이터가 지워진다"`
	AppLimit     int                          `json:"appLimit"`
	Apps         []HostingAppResponse         `json:"apps"`
	SkippedPush  *SkippedPushResponse         `json:"skippedPush" doc:"배포를 시작하지 못한 마지막 요청이나 push. 없으면 null"`
	Installation *HostingInstallationResponse `json:"installation" doc:"GitHub App 설치. null 이면 App 을 아직 설치하지 않았다"`
	InstallURL   string                       `json:"installUrl" doc:"GitHub App 설치 페이지"`
}

// HostingInstallationResponse 는 Kotlin HostingInstallationResponse 다.
type HostingInstallationResponse struct {
	Allowed      bool              `json:"allowed"`
	Repositories []HostingRepoItem `json:"repositories"`
}

// HostingAppResponse 는 Kotlin HostingAppResponse 다.
type HostingAppResponse struct {
	App        string                     `json:"app"`
	Repository *string                    `json:"repository"`
	Uploaded   bool                       `json:"uploaded"`
	URL        string                     `json:"url"`
	Config     HostingConfig              `json:"config"`
	Latest     HostingLatest              `json:"latest"`
	Suspended  *HostingSuspensionResponse `json:"suspended"`
}

// HostingSuspensionResponse 는 Kotlin HostingSuspensionResponse 다.
type HostingSuspensionResponse struct {
	Code string           `json:"code"`
	At   jsontime.Instant `json:"at"`
}

// SkippedPushResponse 는 Kotlin SkippedPushResponse 다.
type SkippedPushResponse struct {
	Repository *string          `json:"repository"`
	App        *string          `json:"app"`
	CommandID  *string          `json:"commandId"`
	Reason     string           `json:"reason"`
	At         jsontime.Instant `json:"at"`
}

const appLimit = 3

func appResponse(app *HostingApp, s *HostingSuspension) HostingAppResponse {
	out := HostingAppResponse{App: app.App, Uploaded: app.Uploaded(), URL: app.URL, Config: app.Config, Latest: app.Latest}
	if app.Repo != nil {
		out.Repository = ptr(app.Repo.FullName)
	}
	if s != nil {
		out.Suspended = &HostingSuspensionResponse{Code: s.Code, At: s.At}
	}
	return out
}

// Apps 는 회원의 앱 목록이다 (Kotlin GetHostingAppsService).
func (s *Service) Apps(ctx context.Context, userID uuid.UUID) (*HostingAppsResponse, error) {
	account, err := s.apps.AccountOf(ctx, userID)
	if err != nil {
		return nil, err
	}
	apps, err := s.apps.OwnedBy(ctx, account)
	if err != nil {
		return nil, err
	}
	skipped, err := s.apps.SkippedPushOf(ctx, account, apps)
	if err != nil {
		return nil, err
	}
	out := &HostingAppsResponse{Team: account.Team(), ClosesOn: closesOn, AppLimit: appLimit, Apps: []HostingAppResponse{},
		InstallURL: "https://github.com/apps/" + s.settings.GitHubApp + "/installations/new"}
	if account.GitHub() {
		out.GitHubLogin = ptr(account.Login)
	}
	for i := range apps {
		sus, err := s.apps.Suspension(ctx, &apps[i])
		if err != nil {
			return nil, err
		}
		out.Apps = append(out.Apps, appResponse(&apps[i], sus))
	}
	if skipped != nil {
		out.SkippedPush = &SkippedPushResponse{App: skipped.App, CommandID: skipped.CommandID, Reason: skipped.Reason, At: skipped.At}
		if skipped.Repo != nil {
			out.SkippedPush.Repository = ptr(skipped.Repo.FullName)
		}
	}
	if out.Joined, err = s.apps.Allowed(ctx, account); err != nil {
		return nil, err
	}
	repos, err := s.apps.RepoList(ctx, account)
	if err != nil {
		return nil, err
	}
	if repos != nil && account.GitHub() {
		items := repos.Repos
		if items == nil {
			items = []HostingRepoItem{}
		}
		out.Installation = &HostingInstallationResponse{Allowed: repos.Allowed, Repositories: items}
	}
	return out, nil
}

// ===== 명령 =====

// allowedRepo 는 회원이 App 에 허용한 레포 가운데 이름이 같은 것이다 (Kotlin StartHostingAppService 의 확인).
func (s *Service) allowedRepo(ctx context.Context, account Identity, repository string) (*HostingRepoItem, error) {
	repos, err := s.apps.RepoList(ctx, account)
	if err != nil {
		return nil, err
	}
	if repos == nil {
		return nil, ErrRepositoryNotFound
	}
	if !repos.Allowed {
		return nil, ErrNotAllowed
	}
	for i := range repos.Repos {
		if strings.EqualFold(repos.Repos[i].FullName, repository) {
			return &repos.Repos[i], nil
		}
	}
	return nil, ErrRepositoryNotFound
}

// Start 는 회원이 GitHub App 에 허용한 레포 가운데 하나로 앱을 시작한다 (Kotlin StartHostingAppService).
func (s *Service) Start(ctx context.Context, userID uuid.UUID, repository string) (*HostingCommandResponse, error) {
	account, err := s.apps.AccountOf(ctx, userID)
	if err != nil {
		return nil, err
	}
	repo, err := s.allowedRepo(ctx, account, repository)
	if err != nil {
		return nil, err
	}
	return s.send(ctx, userID, deployCommand(account, repo.FullName), nil)
}

// Connect 는 업로드로 만든 앱에 회원이 허용한 레포를 잇는다. 레포 하나에는 앱 하나만 잇는다 (Kotlin ConnectHostingAppService).
func (s *Service) Connect(ctx context.Context, userID uuid.UUID, app, repository string) (*HostingCommandResponse, error) {
	owned, err := s.apps.RequireOwned(ctx, userID, app)
	if err != nil {
		return nil, err
	}
	if !owned.Uploaded() {
		return nil, ErrAppSourceMismatch
	}
	if err := s.apps.RequireNotSuspended(ctx, owned); err != nil {
		return nil, err
	}
	account, err := s.apps.AccountOf(ctx, userID)
	if err != nil {
		return nil, err
	}
	repo, err := s.allowedRepo(ctx, account, repository)
	if err != nil {
		return nil, err
	}
	apps, err := s.apps.OwnedBy(ctx, account)
	if err != nil {
		return nil, err
	}
	// 앱 파일의 레포 이름은 마지막 배포 때 것이라, 그 뒤 이름을 바꾼 레포는 id 로 가린다
	for _, a := range apps {
		if r := a.Repo; r != nil && ((repo.ID != nil && r.ID != nil && *r.ID == *repo.ID) || strings.EqualFold(r.FullName, repo.FullName)) {
			return nil, ErrRepositoryInUse
		}
	}
	return s.send(ctx, userID, connectCommand(account, owned, repo.FullName), nil)
}

const uploadGone = "마지막으로 올린 폴더는 하루만 보관해서 화면에서 다시 배포할 수 없어요. 코딩 에이전트로 다시 배포해 주세요."

// SendCommand 는 재배포·삭제다 (Kotlin SendHostingCommandService). 배포기는 누가 요청했는지 보지 않으므로 주인인지 여기서 확인한다.
// 업로드로 만든 앱의 재배포는 마지막 배포에 쓴 업로드를 다시 보낸다. 업로드는 하루만 보관해서 지났으면 다시 올리게 한다.
func (s *Service) SendCommand(ctx context.Context, userID uuid.UUID, app, typ string) (*HostingCommandResponse, error) {
	owned, err := s.apps.RequireOwned(ctx, userID, app)
	if err != nil {
		return nil, err
	}
	if err := s.apps.RequireNotSuspended(ctx, owned); err != nil {
		return nil, err
	}
	c := commandOf(typ, owned)
	if typ == cmdRedeploy && owned.Repo == nil {
		if !owned.Uploaded() {
			return nil, ErrAppSourceMismatch
		}
		if !uploadIDPattern.MatchString(owned.Latest.Commit.SHA) {
			return nil, withMessage(ErrUploadMissing, uploadGone)
		}
		c = reuploadCommand(owned)
		size, err := s.uploads.Size(ctx, c.Source.Key)
		if err != nil {
			return nil, err
		}
		if size == nil {
			return nil, withMessage(ErrUploadMissing, uploadGone)
		}
	}
	return s.send(ctx, userID, c, nil)
}

// Join 은 호스팅 사용 신청이다 (Kotlin JoinHostingService). 통과하면 배포기에 가입 명령을 보내고, 배포기가 계정의 팀을 만들면 가입된 것이다.
// 계정마다 1분에 한 번만 GitHub 에 묻는다: 거절돼도 대기 시간은 그대로 둔다.
func (s *Service) Join(ctx context.Context, userID uuid.UUID, agreed bool) (*HostingCommandResponse, error) {
	account, err := s.apps.AccountOf(ctx, userID)
	if err != nil {
		return nil, err
	}
	if !agreed {
		return nil, ErrNoticeNotAgreed
	}
	return s.send(ctx, userID, joinCommand(account), func() error {
		if !account.GitHub() {
			return nil
		}
		// 팀 이름은 계정명이다. 연결한 뒤 계정명을 바꿨으면 옛 이름은 이제 다른 계정의 것일 수 있다
		login, err := s.githubLogin(ctx, account.ID)
		if err != nil {
			return err
		}
		if !strings.EqualFold(login, account.Login) {
			return ErrGitHubLoginChanged
		}
		return nil
	})
}

// githubLogin 은 공개 프로필을 숫자 id 로 읽는다 (Kotlin RestGitHubAccountAge). 답하지 않거나 계정이 없으면 502.
func (s *Service) githubLogin(ctx context.Context, id int64) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(s.GitHubAPI, "/")+"/user/"+strconv.FormatInt(id, 10), nil)
	if err != nil {
		return "", err
	}
	req.SetBasicAuth(s.settings.GitHubClientID, s.settings.GitHubClientSecret)
	res, err := s.http.Do(req)
	if err != nil {
		s.logger.Warn("GitHub 계정을 읽지 못했습니다", "id", id, "cause", err.Error())
		return "", ErrUnavailable
	}
	defer func() { _ = res.Body.Close() }()
	var body struct {
		Login     *string    `json:"login"`
		CreatedAt *time.Time `json:"created_at"`
	}
	if res.StatusCode/100 != 2 || json.NewDecoder(res.Body).Decode(&body) != nil || body.Login == nil || body.CreatedAt == nil {
		s.logger.Warn("GitHub 계정을 읽지 못했습니다", "id", id, "status", res.StatusCode)
		return "", ErrUnavailable
	}
	return *body.Login, nil
}

// StartDBExport 는 팀 DB 를 pg_dump 로 내보내라고 배포기에 요청한다. 팀이 있는(가입한) 계정만, 팀마다 10분에 한 번.
func (s *Service) StartDBExport(ctx context.Context, userID uuid.UUID) (*HostingCommandResponse, error) {
	account, err := s.apps.AccountOf(ctx, userID)
	if err != nil {
		return nil, err
	}
	ok, err := s.apps.Allowed(ctx, account)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrNotAllowed
	}
	return s.send(ctx, userID, dbExportCommand(account, s.now()), nil)
}

// HostingDbExportsResponse 는 Kotlin HostingDbExportsResponse 다.
type HostingDbExportsResponse struct {
	Exports []HostingDbExportResponse `json:"exports" doc:"최신순, 10건까지"`
}

// HostingDbExportResponse 는 Kotlin HostingDbExportResponse 다.
type HostingDbExportResponse struct {
	ExportID    string           `json:"exportId"`
	Phase       string           `json:"phase" doc:"running, succeeded, failed"`
	Bytes       *int64           `json:"bytes"`
	Failure     *HostingFailure  `json:"failure"`
	StartedAt   jsontime.Instant `json:"startedAt"`
	UpdatedAt   jsontime.Instant `json:"updatedAt"`
	DownloadURL *string          `json:"downloadUrl" doc:"succeeded 일 때 .sql.gz 를 받는 주소. 10분 동안 쓸 수 있다"`
}

// DBExports 는 최근 내보내기 10건이다. 끝난 것에는 10분 동안 쓸 수 있는 내려받기 주소를 붙인다 (Kotlin GetHostingDbExportsService).
func (s *Service) DBExports(ctx context.Context, userID uuid.UUID) (*HostingDbExportsResponse, error) {
	account, err := s.apps.AccountOf(ctx, userID)
	if err != nil {
		return nil, err
	}
	exports, err := s.apps.DBExports(ctx, account)
	if err != nil {
		return nil, err
	}
	now := s.now()
	out := &HostingDbExportsResponse{Exports: []HostingDbExportResponse{}}
	for _, e := range exports {
		// 배포기가 내보내는 중에 재시작하면 running 으로 남는다
		if e.Phase == "running" && e.UpdatedAt.Before(now.Add(-30*time.Minute)) {
			e.Phase, e.Failure = "failed", &HostingFailure{Code: "stale", Message: "the deployer did not finish this export"}
		}
		r := HostingDbExportResponse{ExportID: e.ExportID, Phase: e.Phase, Bytes: e.Bytes, Failure: e.Failure, StartedAt: e.StartedAt, UpdatedAt: e.UpdatedAt}
		if e.Phase == "succeeded" {
			u, err := s.apps.DBExportDownloadURL(ctx, account, &e)
			if err != nil {
				return nil, err
			}
			r.DownloadURL = &u
		}
		out.Exports = append(out.Exports, r)
	}
	return out, nil
}

// ===== 로그·기록 =====

// BuildLog 는 지금 세대 배포의 빌드 로그다.
func (s *Service) BuildLog(ctx context.Context, userID uuid.UUID, app, deploymentID string) (string, error) {
	owned, err := s.apps.RequireOwned(ctx, userID, app)
	if err != nil {
		return "", err
	}
	l, err := s.apps.BuildLog(ctx, owned, deploymentID)
	if err != nil {
		return "", err
	}
	if l == nil {
		return "", ErrLogNotFound
	}
	return *l, nil
}

// PastBuildLog 는 지운 앱(또는 그 전 세대)의 빌드 로그다.
func (s *Service) PastBuildLog(ctx context.Context, userID uuid.UUID, app, generation, deploymentID string) (string, error) {
	account, err := s.apps.AccountOf(ctx, userID)
	if err != nil {
		return "", err
	}
	l, err := s.apps.PastBuildLog(ctx, account, app, generation, deploymentID)
	if err != nil {
		return "", err
	}
	if l == nil {
		return "", ErrLogNotFound
	}
	return *l, nil
}

// HostingHistoryResponse 는 Kotlin HostingHistoryResponse 다.
type HostingHistoryResponse struct {
	Apps []HostingPastAppResponse `json:"apps" doc:"지운 앱과, 지우고 같은 이름으로 다시 만든 앱의 그 전 세대. 최근 배포순, 20개까지"`
}

// HostingPastAppResponse 는 Kotlin HostingPastAppResponse 다.
type HostingPastAppResponse struct {
	App         string              `json:"app"`
	Generation  string              `json:"generation"`
	Repository  *string             `json:"repository"`
	Uploaded    bool                `json:"uploaded"`
	Deployments []HostingDeployment `json:"deployments"`
}

// History 는 지운 앱의 기록이다 (Kotlin GetHostingHistoryService).
func (s *Service) History(ctx context.Context, userID uuid.UUID) (*HostingHistoryResponse, error) {
	account, err := s.apps.AccountOf(ctx, userID)
	if err != nil {
		return nil, err
	}
	current, err := s.apps.OwnedBy(ctx, account)
	if err != nil {
		return nil, err
	}
	past, err := s.apps.PastApps(ctx, account, current)
	if err != nil {
		return nil, err
	}
	out := &HostingHistoryResponse{Apps: []HostingPastAppResponse{}}
	for _, p := range past {
		latest := p.Deployments[0]
		r := HostingPastAppResponse{App: p.App, Generation: p.Generation, Uploaded: latest.Source != nil && latest.Source.Type == sourceUpload, Deployments: p.Deployments}
		if latest.Repo != nil {
			r.Repository = ptr(latest.Repo.FullName)
		}
		out.Apps = append(out.Apps, r)
	}
	return out, nil
}

// HostingRuntimeResponse 는 Kotlin HostingRuntimeResponse 다.
type HostingRuntimeResponse struct {
	State    string           `json:"state" doc:"running, starting, crashing, sleeping. 모르는 값도 올 수 있다"`
	Replicas int              `json:"replicas"`
	Ready    int              `json:"ready"`
	Restarts int              `json:"restarts"`
	LastExit *HostingExit     `json:"lastExit"`
	Since    jsontime.Instant `json:"since"`
}

func runtimeResponse(r *HostingRuntime) *HostingRuntimeResponse {
	if r == nil {
		return nil
	}
	return &HostingRuntimeResponse{State: r.State, Replicas: r.Replicas, Ready: r.Ready, Restarts: r.Restarts, LastExit: r.LastExit, Since: r.Since}
}

// HostingAppRecordResponse 는 앱 기록 내려받기다 (Kotlin HostingAppRecordResponse).
type HostingAppRecordResponse struct {
	ExportedAt  jsontime.Instant        `json:"exportedAt"`
	App         HostingAppResponse      `json:"app"`
	Runtime     *HostingRuntimeResponse `json:"runtime"`
	Deployments []HostingDeployment     `json:"deployments"`
}

// Record 는 앱 정보, 지금 상태, 남아 있는 배포 기록 전부(30일)를 한 파일로 준다 (Kotlin ExportHostingAppRecordService).
func (s *Service) Record(ctx context.Context, userID uuid.UUID, app string) (*HostingAppRecordResponse, error) {
	owned, err := s.apps.RequireOwned(ctx, userID, app)
	if err != nil {
		return nil, err
	}
	sus, err := s.apps.Suspension(ctx, owned)
	if err != nil {
		return nil, err
	}
	rt, err := s.apps.Runtime(ctx, owned)
	if err != nil {
		return nil, err
	}
	ds, err := s.apps.AllDeployments(ctx, owned)
	if err != nil {
		return nil, err
	}
	return &HostingAppRecordResponse{ExportedAt: jsontime.InstantAt(s.now().Truncate(time.Second)), App: appResponse(owned, sus), Runtime: runtimeResponse(rt), Deployments: ds}, nil
}

const (
	logDefaultSpan = time.Hour
	logMaxSpan     = 31 * 24 * time.Hour
	logMaxFiles    = 3000
	logMaxBytes    = 10 * 1024 * 1024
	logCutNotice   = "(이 기간의 로그가 많아 앞부분을 뺐습니다. 기간을 좁혀 다시 받으세요)\n"
)

// RuntimeLog 는 앱이 실행 중에 찍은 로그(배포기가 1분마다 모은 것)를 기간으로 잘라 이어 붙인다 (Kotlin GetHostingRuntimeLogService).
// 기본은 최근 1시간이다. 너무 많으면 최근 쪽 10MB 만 주고 첫 줄에 알린다.
func (s *Service) RuntimeLog(ctx context.Context, userID uuid.UUID, app string, from, to *time.Time) (string, error) {
	owned, err := s.apps.RequireOwned(ctx, userID, app)
	if err != nil {
		return "", err
	}
	end := s.now()
	if to != nil {
		end = *to
	}
	start := end.Add(-logDefaultSpan)
	if from != nil {
		start = *from
	}
	if !start.Before(end) || end.Sub(start) > logMaxSpan {
		return "", ErrInvalidLogRange
	}
	keys, err := s.apps.RuntimeLogKeys(ctx, owned, start, end)
	if err != nil {
		return "", err
	}
	since := start
	if g := GenerationStart(owned); g.After(since) {
		since = g
	}
	cut := len(keys) > logMaxFiles
	if len(keys) > logMaxFiles {
		keys = keys[len(keys)-logMaxFiles:]
	}
	var chunks [][]string
	total := 0
	// 최근 것부터 읽어 상한에서 멈춘다
	for i := len(keys) - 1; i >= 0; i-- {
		text, err := s.apps.state.Read(ctx, keys[i])
		if err != nil {
			return "", err
		}
		var lines []string
		if text != nil {
			for _, l := range splitLines(*text) {
				if l != "" && within(l, since, end) {
					lines = append(lines, l)
				}
			}
		}
		if len(lines) == 0 {
			continue
		}
		size := len(strings.Join(lines, "\n")) + 1
		if total+size > logMaxBytes {
			cut = true
			break
		}
		chunks = append([][]string{lines}, chunks...)
		total += size
	}
	var b strings.Builder
	if cut {
		b.WriteString(logCutNotice)
	}
	// 다시 시작한 배포기는 살아 있는 Pod 를 처음부터 다시 읽는다. 시각이 붙은 같은 줄은 처음 것만 둔다
	seen := map[string]bool{}
	for _, lines := range chunks {
		for _, l := range lines {
			if _, ok := stampOf(l); ok {
				if seen[l] {
					continue
				}
				seen[l] = true
			}
			b.WriteString(l)
			b.WriteByte('\n')
		}
	}
	return b.String(), nil
}

// splitLines 는 Kotlin lineSequence 처럼 \n, \r\n, \r 로 나눈다.
func splitLines(s string) []string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.Split(strings.ReplaceAll(s, "\r", "\n"), "\n")
}

// within 은 줄 앞의 시각(Pod 가 여럿이면 "[pod] " 다음)이 기간 안인지다. 시각이 없는 줄(배포기의 안내)은 둔다.
func within(line string, start, end time.Time) bool {
	at, ok := stampOf(line)
	if !ok {
		return true
	}
	return !at.Before(start) && !at.After(end)
}

func stampOf(line string) (time.Time, bool) {
	rest := line
	if strings.HasPrefix(line, "[") {
		if i := strings.Index(line, "] "); i >= 0 {
			rest = line[i+2:]
		}
	}
	token, _, _ := strings.Cut(rest, " ")
	t, err := time.Parse(time.RFC3339Nano, token)
	return t, err == nil
}

// ===== 에이전트 로그인 =====

const (
	codeAlphabet         = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	codeLength           = 8
	loginTTL             = 10 * time.Minute
	decidedTTL           = 10 * time.Minute
	loginsPerMinute      = 120
	codeLookupsPerMinute = 20
)

// normalizeCode 는 사용자가 입력한 코드다: 대소문자와 하이픈·공백을 가리지 않는다.
func normalizeCode(code string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(code) {
		if strings.ContainsRune(codeAlphabet, r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// displayCode 는 화면에 보이는 ABCD-EFGH 모양이다.
func displayCode(code string) string {
	var parts []string
	for i := 0; i < len(code); i += codeLength / 2 {
		parts = append(parts, code[i:min(i+codeLength/2, len(code))])
	}
	return strings.Join(parts, "-")
}

// HostingAgentLoginResponse 는 Kotlin HostingAgentLoginResponse 다.
type HostingAgentLoginResponse struct {
	Code      string `json:"code" doc:"허용 화면에 보이는 코드"`
	LoginURL  string `json:"loginUrl" doc:"허용 화면 주소({WEB_APP_URL}/?go=agent&code=<code>)"`
	PollToken string `json:"pollToken" doc:"에이전트가 토큰을 받을 때 쓰는 값. 사용자에게 보여 주지 않는다"`
	ExpiresIn int64  `json:"expiresIn"`
}

// StartLogin 은 에이전트의 로그인을 시작한다 (Kotlin StartHostingAgentLoginService). ponytail: 서버 전체 1분 120번.
func (s *Service) StartLogin(ctx context.Context) (*HostingAgentLoginResponse, error) {
	ok, err := s.rate.TryAcquire(ctx, "login", loginsPerMinute, time.Minute)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrTooManyRequests
	}
	pollToken := "pt_" + randomURL(32)
	requestedAt := s.now().Truncate(time.Second)
	// 코드가 겹치면(2^40 가운데) 다시 뽑는다. 덮어쓰면 먼저 만든 코드의 허용이 남의 에이전트로 간다
	var code string
	for {
		code = newCode()
		created, err := s.logins.create(ctx, hashToken(pollToken), agentLogin{Code: code, Status: loginPending, RequestedAt: requestedAt}, loginTTL)
		if err != nil {
			return nil, err
		}
		if created {
			break
		}
	}
	return &HostingAgentLoginResponse{Code: displayCode(code), LoginURL: s.settings.WebAppURL + "/?go=agent&code=" + displayCode(code), PollToken: pollToken,
		ExpiresIn: int64(loginTTL / time.Second)}, nil
}

func newCode() string {
	b := make([]byte, codeLength)
	raw := make([]byte, codeLength)
	_, _ = rand.Read(raw)
	for i := range b {
		// 32 글자라 바이트의 아래 5비트로 고르면 고르게 나온다
		b[i] = codeAlphabet[int(raw[i])%len(codeAlphabet)]
	}
	return string(b)
}

// PollToken 은 허용되면 에이전트 키를, 아직이면 "" 를 준다 (Kotlin PollHostingAgentTokenService). 허용을 기다리며 최대 AgentPollWait 동안
// 붙잡는다. 키는 한 번만 준다: 허용된 로그인을 발급됨으로 바꾸는 쪽만 받는다.
func (s *Service) PollToken(ctx context.Context, pollToken string) (string, error) {
	return hold(s.polls, func() (string, error) {
		hash := hashToken(pollToken)
		deadline := s.now().Add(s.settings.AgentPollWait)
		for {
			l, err := s.logins.findByHash(ctx, hash)
			if err != nil {
				return "", err
			}
			if l == nil {
				return "", ErrAgentExpired
			}
			switch l.Status {
			case loginApproved:
				return s.issue(ctx, hash, *l)
			case loginDenied:
				return "", ErrAgentDenied
			case loginNotAllowed:
				return "", ErrNotAllowed
			case loginIssued:
				return "", ErrAgentExpired
			default:
				if !s.now().Before(deadline) {
					return "", nil
				}
			}
			if err := sleep(ctx, s.pollInterval); err != nil {
				return "", err
			}
		}
	})
}

func (s *Service) issue(ctx context.Context, hash string, l agentLogin) (string, error) {
	issued := l
	issued.Status = loginIssued
	ok, err := s.logins.transition(ctx, hash, loginApproved, issued, decidedTTL)
	if err != nil {
		return "", err
	}
	if !ok || l.UserID == nil {
		return "", ErrAgentExpired
	}
	return s.keys.Issue(ctx, *l.UserID)
}

// pending 은 회원이 입력한 코드의 대기 중인 요청이다. 코드를 넣어 보며 맞히지 못하게 회원마다 1분에 20번까지 찾는다.
func (s *Service) pending(ctx context.Context, userID uuid.UUID, code string) (string, *agentLogin, error) {
	ok, err := s.rate.TryAcquire(ctx, "code:"+userID.String(), codeLookupsPerMinute, time.Minute)
	if err != nil {
		return "", nil, err
	}
	if !ok {
		return "", nil, ErrTooManyRequests
	}
	hash, err := s.logins.hashByCode(ctx, normalizeCode(code))
	if err != nil {
		return "", nil, err
	}
	if hash == "" {
		return "", nil, ErrAgentExpired
	}
	l, err := s.logins.findByHash(ctx, hash)
	if err != nil {
		return "", nil, err
	}
	if l == nil || l.Status != loginPending {
		return "", nil, ErrAgentExpired
	}
	return hash, l, nil
}

// decide 는 대기 중일 때만 결정을 적는다. 그사이 다른 결정이 먼저 적혔으면 만료로 답한다.
func (s *Service) decide(ctx context.Context, hash string, l agentLogin) error {
	ok, err := s.logins.transition(ctx, hash, loginPending, l, decidedTTL)
	if err != nil {
		return err
	}
	if !ok {
		return ErrAgentExpired
	}
	return nil
}

// HostingAgentLoginRequestResponse 는 Kotlin HostingAgentLoginRequestResponse 다.
type HostingAgentLoginRequestResponse struct {
	Code        string           `json:"code"`
	RequestedAt jsontime.Instant `json:"requestedAt" doc:"에이전트가 로그인을 시작한 시각. 지금 요청한 것이 아니면 남에게 받은 코드일 수 있다"`
}

// GetLogin 은 허용 화면이 보여 줄 요청이다.
func (s *Service) GetLogin(ctx context.Context, userID uuid.UUID, code string) (*HostingAgentLoginRequestResponse, error) {
	_, l, err := s.pending(ctx, userID, code)
	if err != nil {
		return nil, err
	}
	return &HostingAgentLoginRequestResponse{Code: displayCode(l.Code), RequestedAt: jsontime.InstantAt(l.RequestedAt)}, nil
}

// Approve 는 배포기가 받아 주는 계정일 때만 허용한다. 받아 주지 않으면 에이전트도 그렇게 알아 기다리지 않는다.
func (s *Service) Approve(ctx context.Context, userID uuid.UUID, code string) error {
	hash, l, err := s.pending(ctx, userID, code)
	if err != nil {
		return err
	}
	account, err := s.apps.AccountOf(ctx, userID)
	if err != nil {
		return err
	}
	ok, err := s.apps.Allowed(ctx, account)
	if err != nil {
		return err
	}
	if !ok {
		denied := *l
		denied.Status = loginNotAllowed
		if err := s.decide(ctx, hash, denied); err != nil {
			return err
		}
		return ErrNotAllowed
	}
	approved := *l
	approved.Status, approved.UserID = loginApproved, &userID
	return s.decide(ctx, hash, approved)
}

// Deny 는 거부를 적는다.
func (s *Service) Deny(ctx context.Context, userID uuid.UUID, code string) error {
	hash, l, err := s.pending(ctx, userID, code)
	if err != nil {
		return err
	}
	denied := *l
	denied.Status = loginDenied
	return s.decide(ctx, hash, denied)
}

// ===== 탈퇴 =====

// Withdrawn 은 탈퇴한 회원의 앱마다 삭제 명령을 보낸다 (Kotlin HostingWithdrawalListener). 탈퇴 트랜잭션이 커밋된 뒤에 부른다.
// 실패해도 탈퇴는 되돌리지 않는다 — 그 앱은 남으므로 로그를 보고 사람이 지운다. 방금 회원이 직접 보낸 삭제와 겹쳐도 되므로 재요청 막기를 거치지 않는다.
func (s *Service) Withdrawn(ctx context.Context, userID uuid.UUID, githubID *int64, githubLogin *string) {
	if !s.settings.Enabled {
		return
	}
	account := IdentityOf(userID, githubID, githubLogin)
	apps, err := s.apps.OwnedBy(ctx, account)
	if err != nil {
		s.logger.Error("탈퇴한 회원의 호스팅 앱을 읽지 못했다 — 앱이 남는다", "user", userID, "team", account.Team(), "error", err)
		return
	}
	for i := range apps {
		c := commandOf(cmdDelete, &apps[i])
		if err := s.queue.Send(ctx, c); err != nil {
			s.logger.Error("탈퇴한 회원의 호스팅 앱 삭제 명령을 보내지 못했다 — 앱이 남는다", "user", userID, "app", apps[i].Team+"/"+apps[i].App, "error", err)
			continue
		}
		s.logger.Info("탈퇴한 회원의 호스팅 앱 삭제 명령을 보냈습니다", "user", userID, "app", apps[i].Team+"/"+apps[i].App, "command", c.CommandID)
	}
}
