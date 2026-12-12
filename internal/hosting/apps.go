package hosting

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/durokukie/kukie-api/internal/store"
)

// 경로에서 받은 값을 버킷 키에 넣기 전에 배포기가 만드는 이름 모양인지 본다.
var (
	appNamePattern      = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	deploymentIDPattern = regexp.MustCompile(`^\d{8}T\d{6}Z-[0-9a-f]{7}$`)
	generationPattern   = regexp.MustCompile(`^\d{8}T\d{6}Z$`)
	uploadIDPattern     = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

const (
	maxDeployments = 20
	maxDBExports   = 10
	maxPastApps    = 20
	downloadTTL    = 10 * time.Minute
	// 배포기가 1분마다 모은다: 파일 시각보다 1분 남짓 앞선 줄까지 들어 있다
	runtimeLogSpan = 2 * time.Minute
)

// 앱이 배포돼도 풀리지 않는 거절
var unresolvedByDeploys = []string{"source_mismatch", "repository_in_use"}

// Apps 는 배포기가 적은 상태 파일에서 회원의 앱을 읽는다 (Kotlin HostingApps). 앱의 주인은 계정명이 아니라 숫자 id 로 가린다.
type Apps struct {
	enabled bool
	state   StateStore
	q       *store.Queries
	logger  *slog.Logger
}

// NewApps 를 만든다. enabled 가 false 면 accountOf 가 503 HOSTING_DISABLED 다.
func NewApps(enabled bool, state StateStore, q *store.Queries, logger *slog.Logger) *Apps {
	return &Apps{enabled: enabled, state: state, q: q, logger: logger}
}

// AccountOf 는 GitHub 를 연결했으면 그 계정, 아니면 회원의 Kukie 계정이다.
func (a *Apps) AccountOf(ctx context.Context, userID uuid.UUID) (Identity, error) {
	if !a.enabled {
		return Identity{}, ErrDisabled
	}
	u, err := a.q.GetUserByID(ctx, userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return Identity{}, errUserNotFound
	}
	if err != nil {
		return Identity{}, err
	}
	return IdentityOf(userID, u.GithubID, u.GithubLogin), nil
}

// read 는 파일 하나를 v 로 읽는다. 없거나, 읽지 못하거나, 모르는 버전이면 false (Kotlin read).
func read[T interface{ version() int }](ctx context.Context, a *Apps, key string, v T) (bool, error) {
	body, err := a.state.Read(ctx, key)
	if err != nil || body == nil {
		return false, err
	}
	if err := json.Unmarshal([]byte(*body), v); err != nil {
		a.logger.Warn("호스팅 상태 파일을 읽지 못했습니다", "key", key, "cause", err.Error())
		return false, nil
	}
	if v.version() != fileVersion {
		a.logger.Warn("모르는 버전의 호스팅 상태 파일입니다", "key", key, "version", v.version())
		return false, nil
	}
	return true, nil
}

func (a *Apps) app(ctx context.Context, key string) (*HostingApp, error) {
	v := &HostingApp{}
	ok, err := read(ctx, a, key, v)
	if !ok {
		return nil, err
	}
	return v, nil
}

func (a *Apps) deploymentFile(ctx context.Context, key string) (*HostingDeployment, error) {
	v := &HostingDeployment{}
	ok, err := read(ctx, a, key, v)
	if !ok {
		return nil, err
	}
	return v, nil
}

// OwnedBy 는 계정의 앱이다 (팀 폴더의 앱 가운데 주인 id 가 계정인 것).
func (a *Apps) OwnedBy(ctx context.Context, account Identity) ([]HostingApp, error) {
	keys, err := a.state.List(ctx, "apps/"+account.Team()+"/")
	if err != nil {
		return nil, err
	}
	out := []HostingApp{}
	for _, k := range keys {
		if !strings.HasSuffix(k, ".json") {
			continue
		}
		app, err := a.app(ctx, k)
		if err != nil {
			return nil, err
		}
		if app != nil && app.Owner.ID == account.ID {
			out = append(out, *app)
		}
	}
	return out, nil
}

// AppInTeam 은 팀 폴더에 있는 앱 파일, 주인이 누구든. 계정명을 다른 사람이 다시 쓴 경우를 가리는 데 쓴다.
func (a *Apps) AppInTeam(ctx context.Context, account Identity, app string) (*HostingApp, error) {
	if !appNamePattern.MatchString(app) {
		return nil, nil
	}
	return a.app(ctx, "apps/"+account.Team()+"/"+app+".json")
}

// AppOf 는 계정의 앱이다. 없거나 주인이 다르면 nil.
func (a *Apps) AppOf(ctx context.Context, account Identity, app string) (*HostingApp, error) {
	found, err := a.AppInTeam(ctx, account, app)
	if err != nil || found == nil || found.Owner.ID != account.ID {
		return nil, err
	}
	return found, nil
}

// HostingDeployment 는 지금 세대의 배포 기록 하나다. 30일이 지났으면 nil.
func (a *Apps) Deployment(ctx context.Context, app *HostingApp, deploymentID string) (*HostingDeployment, error) {
	if !deploymentIDPattern.MatchString(deploymentID) {
		return nil, nil
	}
	return a.deploymentFile(ctx, app.deploymentPrefix()+deploymentID+".json")
}

// LastSkipped 는 거절한 마지막 push 나 명령(가리지 않은 그대로)이다.
func (a *Apps) LastSkipped(ctx context.Context, account Identity) (*HostingSkippedPush, error) {
	v := &HostingSkippedPush{}
	ok, err := read(ctx, a, "apps/_skipped/"+account.Team()+".json", v)
	if !ok || v.Sender.ID != account.ID {
		return nil, err
	}
	return v, nil
}

// RequireOwned 는 회원의 앱이다. 없거나 주인이 다르면 404 HOSTING_APP_NOT_FOUND.
func (a *Apps) RequireOwned(ctx context.Context, userID uuid.UUID, app string) (*HostingApp, error) {
	account, err := a.AccountOf(ctx, userID)
	if err != nil {
		return nil, err
	}
	if !appNamePattern.MatchString(app) {
		return nil, ErrAppNotFound
	}
	found, err := a.app(ctx, "apps/"+account.Team()+"/"+app+".json")
	if err != nil {
		return nil, err
	}
	if found == nil || found.Owner.ID != account.ID {
		return nil, ErrAppNotFound
	}
	return found, nil
}

// HostingSuspension 은 앱이 정지돼 있으면 그 기록이다. 주인 확인을 거친 앱에만 쓴다.
func (a *Apps) Suspension(ctx context.Context, app *HostingApp) (*HostingSuspension, error) {
	v := &HostingSuspension{}
	ok, err := read(ctx, a, "apps/_suspended/"+app.Team+"/"+app.App+".json", v)
	if !ok || v.Team != app.Team || v.App != app.App {
		return nil, err
	}
	return v, nil
}

// RequireNotSuspended 는 정지된 앱이면 409 다. 배포기가 배포도 삭제도 거부하므로 명령을 보내기 전에 여기서 막는다.
func (a *Apps) RequireNotSuspended(ctx context.Context, app *HostingApp) error {
	s, err := a.Suspension(ctx, app)
	if err != nil {
		return err
	}
	if s != nil {
		return ErrAppSuspended
	}
	return nil
}

// Allowed 는 배포기가 받아 주는 계정인지다: 가입했거나(apps/_members/<id>.json) 운영자가 넣어 준 계정(apps/_allowed.json).
// 둘 다 없으면 App 을 설치한 계정의 레포 목록에 적힌 값.
func (a *Apps) Allowed(ctx context.Context, account Identity) (bool, error) {
	m := &HostingMember{}
	ok, err := read(ctx, a, "apps/_members/"+strconv.FormatInt(account.ID, 10)+".json", m)
	if err != nil {
		return false, err
	}
	if ok && m.Owner.ID == account.ID {
		return true, nil
	}
	list := &HostingAllowedList{}
	ok, err = read(ctx, a, "apps/_allowed.json", list)
	if err != nil {
		return false, err
	}
	if !ok {
		repos, err := a.RepoList(ctx, account)
		return repos != nil && repos.Allowed, err
	}
	// ids 가 있으면 id 로만 본다(login 은 다른 계정이 가져갈 수 있다). 옛 배포기의 파일(logins 만)이면 계정명으로 본다
	if list.IDs != nil {
		return slices.Contains(list.IDs, account.ID), nil
	}
	for _, l := range list.Logins {
		if strings.EqualFold(l, account.Team()) {
			return true, nil
		}
	}
	return false, nil
}

// HostingRepoList 는 계정이 GitHub App 에 허용한 레포다. App 을 설치하지 않았으면 nil.
func (a *Apps) RepoList(ctx context.Context, account Identity) (*HostingRepoList, error) {
	v := &HostingRepoList{}
	ok, err := read(ctx, a, "apps/_repos/"+account.Team()+".json", v)
	if !ok || v.Owner.ID != account.ID {
		return nil, err
	}
	return v, nil
}

// SkippedPushOf 는 배포를 시작하지 못한 마지막 push 나 명령이다. 그 뒤 같은 레포(업로드 명령이면 같은 이름)의 앱이 배포됐으면
// 지난 일이라 주지 않는다. 출처가 맞지 않거나 레포를 이미 다른 앱이 써서 거절한 것은 가리지 않는다.
func (a *Apps) SkippedPushOf(ctx context.Context, account Identity, apps []HostingApp) (*HostingSkippedPush, error) {
	s, err := a.LastSkipped(ctx, account)
	if err != nil || s == nil {
		return nil, err
	}
	if slices.Contains(unresolvedByDeploys, s.Reason) {
		return s, nil
	}
	for i := range apps {
		if isFor(&apps[i], s) && apps[i].Latest.At.After(s.At.Time) {
			return nil, nil
		}
	}
	return s, nil
}

func isFor(app *HostingApp, s *HostingSkippedPush) bool {
	if s.Repo == nil {
		return s.App != nil && *s.App == app.App
	}
	return app.Repo != nil && strings.EqualFold(app.Repo.FullName, s.Repo.FullName)
}

// jsonKeys 는 .json 으로 끝나는 키만 남긴다.
func jsonKeys(keys []string) []string {
	out := keys[:0:0]
	for _, k := range keys {
		if strings.HasSuffix(k, ".json") {
			out = append(out, k)
		}
	}
	return out
}

// lastReversed 는 끝 n 개를 거꾸로 (최신순) 준다. n < 0 이면 전부.
func lastReversed(keys []string, n int) []string {
	if n >= 0 && len(keys) > n {
		keys = keys[len(keys)-n:]
	}
	out := slices.Clone(keys)
	slices.Reverse(out)
	return out
}

func (a *Apps) readDeployments(ctx context.Context, prefix string, n int) ([]HostingDeployment, error) {
	keys, err := a.state.List(ctx, prefix)
	if err != nil {
		return nil, err
	}
	out := []HostingDeployment{}
	// 배포 id 가 시각으로 시작해서 키 순서가 곧 시간 순서다
	for _, k := range lastReversed(jsonKeys(keys), n) {
		d, err := a.deploymentFile(ctx, k)
		if err != nil {
			return nil, err
		}
		if d != nil {
			out = append(out, *d)
		}
	}
	return out, nil
}

// Deployments 는 지금 세대의 배포를 최신순으로 20건까지 준다. 기록은 30일 뒤 지워지므로 비어 있을 수 있다.
func (a *Apps) Deployments(ctx context.Context, app *HostingApp) ([]HostingDeployment, error) {
	return a.readDeployments(ctx, app.deploymentPrefix(), maxDeployments)
}

// AllDeployments 는 지금 세대의 배포 전부(최신순)다.
func (a *Apps) AllDeployments(ctx context.Context, app *HostingApp) ([]HostingDeployment, error) {
	return a.readDeployments(ctx, app.deploymentPrefix(), -1)
}

// BuildLogTail 은 빌드 로그의 끝 bytes 바이트다.
func (a *Apps) BuildLogTail(ctx context.Context, app *HostingApp, deploymentID string, bytes int) (*string, error) {
	if !deploymentIDPattern.MatchString(deploymentID) {
		return nil, nil
	}
	return a.state.ReadTail(ctx, app.deploymentPrefix()+deploymentID+".log", bytes)
}

// BuildLog 는 빌드 로그 전체다.
func (a *Apps) BuildLog(ctx context.Context, app *HostingApp, deploymentID string) (*string, error) {
	if !deploymentIDPattern.MatchString(deploymentID) {
		return nil, nil
	}
	return a.state.Read(ctx, app.deploymentPrefix()+deploymentID+".log")
}

func lastSegment(folder string) string {
	f := strings.TrimSuffix(folder, "/")
	return f[strings.LastIndex(f, "/")+1:]
}

// PastApps 는 지금 앱이 아닌 세대의 배포 기록이다: 지운 앱과, 지우고 같은 이름으로 다시 만든 앱의 그 전 세대. 최근 배포순, 20개까지.
// 팀 이름은 다른 계정에게 갈 수 있어 배포 파일의 주인 id 로 거른다.
func (a *Apps) PastApps(ctx context.Context, account Identity, current []HostingApp) ([]HostingPastApp, error) {
	live := map[string]bool{}
	for _, c := range current {
		live[c.App+"\x00"+c.Generation] = true
	}
	team := "deployments/" + account.Team() + "/"
	apps, err := a.state.ListFolders(ctx, team)
	if err != nil {
		return nil, err
	}
	out := []HostingPastApp{}
	for _, folder := range apps {
		app := lastSegment(folder)
		if !appNamePattern.MatchString(app) {
			continue
		}
		gens, err := a.state.ListFolders(ctx, team+app+"/")
		if err != nil {
			return nil, err
		}
		for _, g := range gens {
			gen := lastSegment(g)
			if !generationPattern.MatchString(gen) || live[app+"\x00"+gen] {
				continue
			}
			past, err := a.pastApp(ctx, account, app, gen)
			if err != nil {
				return nil, err
			}
			if past != nil {
				out = append(out, *past)
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].Deployments[0].StartedAt.After(out[j].Deployments[0].StartedAt.Time)
	})
	if len(out) > maxPastApps {
		out = out[:maxPastApps]
	}
	return out, nil
}

// PastBuildLog 는 지금 앱이 아닌 세대의 빌드 로그다. 그 배포 기록의 주인이 계정이 아니면 nil.
func (a *Apps) PastBuildLog(ctx context.Context, account Identity, app, generation, deploymentID string) (*string, error) {
	if !appNamePattern.MatchString(app) || !generationPattern.MatchString(generation) || !deploymentIDPattern.MatchString(deploymentID) {
		return nil, nil
	}
	prefix := "deployments/" + account.Team() + "/" + app + "/" + generation + "/"
	d, err := a.deploymentFile(ctx, prefix+deploymentID+".json")
	if err != nil || d == nil || !d.HasLog {
		return nil, err
	}
	past, err := a.pastApp(ctx, account, app, generation)
	if err != nil || past == nil {
		return nil, err
	}
	return a.state.Read(ctx, prefix+deploymentID+".log")
}

func (a *Apps) pastApp(ctx context.Context, account Identity, app, generation string) (*HostingPastApp, error) {
	ds, err := a.readDeployments(ctx, "deployments/"+account.Team()+"/"+app+"/"+generation+"/", maxDeployments)
	if err != nil || len(ds) == 0 || !ownedBy(account, ds) {
		return nil, err
	}
	return &HostingPastApp{App: app, Generation: generation, Deployments: ds}, nil
}

// ownedBy: 한 세대는 한 앱이라 주인이 하나다. 주인이 적히기 전 기록뿐이면 Kukie 계정 팀(회원 id 에서 나와 남에게 가지 않는다)일 때만 믿는다.
func ownedBy(account Identity, ds []HostingDeployment) bool {
	owners := map[int64]bool{}
	for _, d := range ds {
		if d.Owner != nil {
			owners[d.Owner.ID] = true
		}
	}
	if len(owners) == 0 {
		return !account.GitHub()
	}
	return len(owners) == 1 && owners[account.ID]
}

// HostingRuntime 은 앱이 지금 실행 중인지, 잠들었는지다. 배포기가 아직 보지 않았으면 nil.
func (a *Apps) Runtime(ctx context.Context, app *HostingApp) (*HostingRuntime, error) {
	v := &HostingRuntime{}
	ok, err := read(ctx, a, "apps/_runtime/"+app.Team+"/"+app.App+".json", v)
	if !ok || v.Team != app.Team || v.App != app.App {
		return nil, err
	}
	return v, nil
}

// RuntimeLogKeys 는 실행 로그 파일 키(오래된 순)다. 지우고 다시 만든 같은 이름 앱의 로그가 섞이지 않게 지금 세대부터 준다.
func (a *Apps) RuntimeLogKeys(ctx context.Context, app *HostingApp, from, to time.Time) ([]string, error) {
	prefix := "deployments/" + app.Team + "/" + app.App + "/_logs/"
	start := from
	if g := GenerationStart(app); g.After(start) {
		start = g
	}
	if start.After(to) {
		return []string{}, nil
	}
	keys, err := a.state.ListBetween(ctx, prefix, prefix+stamp(start), prefix+stamp(to.Add(runtimeLogSpan))+"~")
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, k := range keys {
		if strings.HasSuffix(k, ".log") {
			out = append(out, k)
		}
	}
	return out, nil
}

// DBExports 는 계정의 팀 DB 내보내기(최신순, 10건)다. 팀 이름은 다른 계정에게 갈 수 있어 요청한 회원 id 로 거른다.
func (a *Apps) DBExports(ctx context.Context, account Identity) ([]HostingDbExport, error) {
	keys, err := a.state.List(ctx, dbExportPrefix(account))
	if err != nil {
		return nil, err
	}
	out := []HostingDbExport{}
	for _, k := range lastReversed(jsonKeys(keys), maxDBExports) {
		v := &HostingDbExport{}
		ok, err := read(ctx, a, k, v)
		if err != nil {
			return nil, err
		}
		if ok && v.Owner.ID == account.ID {
			out = append(out, *v)
		}
	}
	return out, nil
}

// DBExportDownloadURL 은 10분 동안 쓸 수 있는 내려받기 주소다.
func (a *Apps) DBExportDownloadURL(ctx context.Context, account Identity, e *HostingDbExport) (string, error) {
	return a.state.PresignGet(ctx, dbExportPrefix(account)+e.ExportID+".sql.gz", downloadTTL,
		"kukie-db-"+account.Team()+"-"+e.ExportID+".sql.gz")
}

func dbExportPrefix(account Identity) string { return "deployments/" + account.Team() + "/_db/" }

// GenerationStart 는 지금 세대의 앱을 만든 시각이다. 그 전 줄은 지우기 전 같은 이름 앱의 것이다.
func GenerationStart(app *HostingApp) time.Time {
	t, err := time.Parse(stampLayout, app.Generation)
	if err != nil {
		return time.Unix(0, 0).UTC()
	}
	return t
}

func itoa(n int) string { return strconv.Itoa(n) }

// utf8String 은 Java asUtf8String 처럼 깨진 바이트를 하나마다 U+FFFD 로 읽는다.
func utf8String(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	var sb strings.Builder
	for len(b) > 0 {
		r, size := utf8.DecodeRune(b)
		sb.WriteRune(r)
		b = b[size:]
	}
	return sb.String()
}
