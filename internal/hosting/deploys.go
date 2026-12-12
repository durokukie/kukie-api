package hosting

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	goredis "github.com/redis/go-redis/v9"

	"github.com/durokukie/kukie-api/internal/jsontime"
)

// AgentDeploy 는 코딩 에이전트의 배포 한 번이다 (Kotlin HostingAgentDeploy). id 는 무작위 소문자 hex 40자로, 배포기가 커밋 sha 자리에 쓴다.
// commandId 는 시작한 뒤에, deploymentId·generation 은 배포기가 그 명령으로 배포를 시작한 것을 본 뒤에 생긴다.
type AgentDeploy struct {
	ID           string
	UserID       uuid.UUID
	OwnerID      int64
	Login, Team  string
	App          string
	Bytes        int64
	CreatedAt    time.Time
	CommandID    *string
	StartedAt    *time.Time
	DeploymentID *string
	Generation   *string
}

// Key 는 업로드 키다.
func (d *AgentDeploy) Key() string { return uploadKey(d.Team, d.App, d.ID) }

const (
	// 업로드가 지워지는 때(수명 규칙 1일)와 맞춘다
	deployRecordTTL = 24 * time.Hour
	// 배포기가 업로드 명령을 받아 주는 동안(2시간)과 서버가 대기를 응답 없음으로 끝내는 때를 덮는다
	activeTTL = 3 * time.Hour
	// 정하고 기록하기까지는 Redis 호출 한 번 사이다. 이보다 오래 기록이 없으면 정한 쪽이 멈춘 것이다
	staleStart     = time.Minute
	maxUploadBytes = 50 * 1024 * 1024
	deploysPerHour = 10
	uploadURLTTL   = 10 * time.Minute
	maxAppName     = 30
	maxTeamApp     = 50
)

var (
	deployIDPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)
	// 배포기의 앱 이름 규칙: 영소문자로 시작, 영소문자·숫자·하이픈, 하이픈 연속 금지
	agentAppName = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)
	nonAlnum     = regexp.MustCompile(`[^a-z0-9]+`)
)

// validName: 30자 이하, 2자가 아님(주소 <앱>--<팀> 의 3·4번째가 "--" 가 되어 IDNA 가 punycode 로 읽는다), 팀 이름과 합쳐 50자 이하.
func validName(team, app string) bool {
	n := utf16Len(app)
	return agentAppName.MatchString(app) && n != 2 && n <= maxAppName && utf16Len(team)+n <= maxTeamApp
}

// suggest 는 폴더 이름을 앱 이름으로 바꾼다 (Kotlin HostingAgentDeploys.suggest). 못 만들면 "".
func suggest(name, team string) string {
	app := strings.Trim(nonAlnum.ReplaceAllString(strings.ToLower(name), "-"), "-")
	if (app != "" && app[0] >= '0' && app[0] <= '9') || utf16Len(app) == 2 {
		app = "app-" + app
	}
	if app == "" {
		app = "app"
	}
	if limit := min(maxAppName, maxTeamApp-utf16Len(team)); limit >= 0 && len(app) > limit {
		app = app[:limit]
	} else if limit < 0 {
		app = ""
	}
	app = strings.TrimRight(app, "-")
	if !validName(team, app) {
		return ""
	}
	return app
}

// ===== Redis (Kotlin RedisHostingAgentDeployRepository) =====

func deployKey(id string) string   { return "hosting:agent:deploy:" + id }
func startKey(id string) string    { return "hosting:agent:start:" + id }
func activeKey(team string) string { return "hosting:agent:active:" + team }
func optString(s *string) string   { return deref(s) }
func optTime(t *time.Time) string {
	if t == nil {
		return ""
	}
	return instantString(*t)
}

var (
	setOrGetScript = goredis.NewScript(`if redis.call('SET', KEYS[1], ARGV[1], 'NX', 'PX', ARGV[2]) then return ARGV[1] end return redis.call('GET', KEYS[1])`)
	deleteIfScript = goredis.NewScript(`if redis.call('GET', KEYS[1]) == ARGV[1] then return redis.call('DEL', KEYS[1]) end return 0`)
)

// saveDeploy 는 배포 하나를 문자열 값 하나로 둔다(SET EX 한 번). 이름·계정에는 "|" 가 들어갈 수 없다.
func (s *Service) saveDeploy(ctx context.Context, d *AgentDeploy) error {
	v := strings.Join([]string{d.UserID.String(), strconv.FormatInt(d.OwnerID, 10), d.Login, d.Team, d.App, strconv.FormatInt(d.Bytes, 10),
		instantString(d.CreatedAt), optString(d.CommandID), optTime(d.StartedAt), optString(d.DeploymentID), optString(d.Generation)}, "|")
	return s.redis.Set(ctx, deployKey(d.ID), v, deployRecordTTL).Err()
}

func (s *Service) findDeploy(ctx context.Context, id string) (*AgentDeploy, error) {
	v, err := s.redis.Get(ctx, deployKey(id)).Result()
	if errors.Is(err, goredis.Nil) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	f := strings.Split(v, "|")
	if len(f) != 11 {
		return nil, errors.New("호스팅 에이전트 배포 값을 읽지 못했습니다")
	}
	opt := func(i int) *string {
		if f[i] == "" {
			return nil
		}
		return &f[i]
	}
	d := &AgentDeploy{ID: id, Login: f[2], Team: f[3], App: f[4], CommandID: opt(7), DeploymentID: opt(9), Generation: opt(10)}
	if d.UserID, err = uuid.Parse(f[0]); err != nil {
		return nil, err
	}
	if d.OwnerID, err = strconv.ParseInt(f[1], 10, 64); err != nil {
		return nil, err
	}
	if d.Bytes, err = strconv.ParseInt(f[5], 10, 64); err != nil {
		return nil, err
	}
	if d.CreatedAt, err = time.Parse(time.RFC3339Nano, f[6]); err != nil {
		return nil, err
	}
	if f[8] != "" {
		t, err := time.Parse(time.RFC3339Nano, f[8])
		if err != nil {
			return nil, err
		}
		d.StartedAt = &t
	}
	return d, nil
}

func (s *Service) activeOfTeam(ctx context.Context, team string) (string, error) {
	v, err := s.redis.Get(ctx, activeKey(team)).Result()
	if errors.Is(err, goredis.Nil) {
		return "", nil
	}
	return v, err
}

// claimActive 는 계정의 진행 중 배포 자리를 잡는다. 비어 있거나 이미 id 의 자리면 true.
func (s *Service) claimActive(ctx context.Context, team, id string) (bool, error) {
	ok, err := s.redis.SetNX(ctx, activeKey(team), id, activeTTL).Result()
	if err != nil || ok {
		return ok, err
	}
	cur, err := s.activeOfTeam(ctx, team)
	return cur == id, err
}

func (s *Service) clearActive(ctx context.Context, team, id string) error {
	return deleteIfScript.Run(ctx, s.redis, []string{activeKey(team)}, id).Err()
}

// claimStart 는 배포의 명령을 정한다. 먼저 정한 쪽의 commandId 를 준다(같은 배포의 시작이 겹쳐도 명령은 하나).
func (s *Service) claimStart(ctx context.Context, id, commandID string) (string, error) {
	return setOrGetScript.Run(ctx, s.redis, []string{startKey(id)}, commandID, int64(deployRecordTTL/time.Millisecond)).Text()
}

func (s *Service) releaseStart(ctx context.Context, id, commandID string) error {
	return deleteIfScript.Run(ctx, s.redis, []string{startKey(id)}, commandID).Err()
}

// startClaimAge 는 시작 표시가 정해진 지 얼마나 됐는지다. 표시가 없으면 0, false.
func (s *Service) startClaimAge(ctx context.Context, id string) (time.Duration, bool, error) {
	left, err := s.redis.PTTL(ctx, startKey(id)).Result()
	if err != nil || left < 0 {
		return 0, false, err
	}
	return deployRecordTTL - left, true, nil
}

// requireDeploy 는 회원의 배포다. 남의 배포는 없는 것과 같다: id 를 추측해도 남의 결과나 로그를 볼 수 없다.
func (s *Service) requireDeploy(ctx context.Context, userID uuid.UUID, id string) (*AgentDeploy, error) {
	if !deployIDPattern.MatchString(id) {
		return nil, ErrDeployNotFound
	}
	d, err := s.findDeploy(ctx, id)
	if err != nil {
		return nil, err
	}
	if d == nil || d.UserID != userID {
		return nil, ErrDeployNotFound
	}
	return d, nil
}

// activeOf 는 계정의 진행 중 배포다. 다른 회원의 것(GitHub 계정을 옮긴 경우)은 이 회원이 끝낼 수 없으니 없는 것으로 본다.
func (s *Service) activeOf(ctx context.Context, userID uuid.UUID, team string) (string, error) {
	id, err := s.activeOfTeam(ctx, team)
	if err != nil || id == "" {
		return "", err
	}
	d, err := s.findDeploy(ctx, id)
	if err != nil || d == nil || d.UserID != userID {
		return "", err
	}
	return id, nil
}

// ===== 만들기·시작 =====

// HostingAgentUploadResponse 는 Kotlin 같은 이름이다.
type HostingAgentUploadResponse struct {
	URL         string `json:"url" doc:"PUT 으로 올린다. 크기가 bytes 와 다르면 S3 가 거부한다"`
	ContentType string `json:"contentType"`
	ExpiresIn   int64  `json:"expiresIn"`
}

// HostingAgentDeployResponse 는 Kotlin 같은 이름이다.
type HostingAgentDeployResponse struct {
	DeployID       string                     `json:"deployId" doc:"이 배포의 id. 시작·결과 대기에 쓴다"`
	App            string                     `json:"app"`
	Existing       bool                       `json:"existing" doc:"같은 이름의 업로드 앱이 이미 있다. 덮어쓸지 먼저 묻는다"`
	LastDeployedAt *jsontime.Instant          `json:"lastDeployedAt"`
	Upload         HostingAgentUploadResponse `json:"upload"`
}

// CreateDeploy 는 에이전트가 폴더를 올릴 주소를 준다 (Kotlin CreateHostingAgentDeployService). 업로드 키는 서버가 정한다.
// 같은 이름의 업로드 앱이 있으면 그 앱의 새 버전이 된다.
func (s *Service) CreateDeploy(ctx context.Context, userID uuid.UUID, name string, bytes int64) (*HostingAgentDeployResponse, error) {
	account, err := s.apps.AccountOf(ctx, userID)
	if err != nil {
		return nil, err
	}
	allowed, err := s.apps.Allowed(ctx, account)
	if err != nil {
		return nil, err
	}
	if !allowed {
		return nil, ErrNotAllowed
	}
	team := account.Team()
	if !validName(team, name) {
		sg := suggest(name, team)
		if sg == "" {
			return nil, withMessage(ErrInvalidAppName, "계정 이름이 길어 앱을 만들 수 없습니다.")
		}
		return nil, withMessage(ErrInvalidAppName, "앱 이름이 규칙에 맞지 않거나 계정 이름과 합쳐 너무 깁니다. 예: "+sg)
	}
	if bytes > maxUploadBytes {
		return nil, ErrUploadTooLarge
	}
	// 계정명을 다른 사람이 다시 쓰면 그 폴더에 옛 주인의 앱이 남아 있다. 그 주소를 덮지 않는다
	if inTeam, err := s.apps.AppInTeam(ctx, account, name); err != nil {
		return nil, err
	} else if inTeam != nil && inTeam.Owner.ID != account.ID {
		return nil, withMessage(ErrInvalidAppName, "이 이름은 쓸 수 없습니다. 다른 이름으로 배포해 주세요.")
	}
	apps, err := s.apps.OwnedBy(ctx, account)
	if err != nil {
		return nil, err
	}
	var existing *HostingApp
	for i := range apps {
		if apps[i].App == name {
			existing = &apps[i]
			break
		}
	}
	if existing != nil && existing.Repo != nil {
		return nil, withMessage(ErrAppSourceMismatch, "이 이름의 앱은 레포 "+existing.Repo.FullName+" 에 연결돼 있습니다. 그 레포에 push 하면 배포됩니다.")
	}
	if existing == nil && len(apps) >= appLimit {
		return nil, ErrAppLimit
	}
	if existing != nil {
		if err := s.apps.RequireNotSuspended(ctx, existing); err != nil {
			return nil, err
		}
	}
	if err := s.settleActive(ctx, userID, team); err != nil {
		return nil, err
	}
	if active, err := s.activeOf(ctx, userID, team); err != nil {
		return nil, err
	} else if active != "" {
		return nil, withMessage(ErrDeployInProgress, "진행 중인 배포가 있습니다: "+active+". 그 배포가 끝난 뒤 다시 시도해 주세요.")
	}
	if ok, err := s.rate.TryAcquire(ctx, "deploys:"+team, deploysPerHour, time.Hour); err != nil {
		return nil, err
	} else if !ok {
		return nil, ErrTooManyDeploys
	}
	raw := make([]byte, 20)
	_, _ = rand.Read(raw)
	d := &AgentDeploy{ID: hex.EncodeToString(raw), UserID: userID, OwnerID: account.ID, Login: account.Login, Team: team, App: name, Bytes: bytes,
		CreatedAt: s.now().Truncate(time.Second)}
	if err := s.saveDeploy(ctx, d); err != nil {
		return nil, err
	}
	url, err := s.uploads.PresignPut(ctx, d.Key(), d.Bytes, uploadURLTTL)
	if err != nil {
		return nil, err
	}
	s.logger.Info("에이전트 배포를 만들었습니다", "user", userID, "app", team+"/"+d.App, "deploy", d.ID)
	out := &HostingAgentDeployResponse{DeployID: d.ID, App: d.App, Existing: existing != nil,
		Upload: HostingAgentUploadResponse{URL: url, ContentType: uploadContentType, ExpiresIn: int64(uploadURLTTL / time.Second)}}
	if existing != nil {
		out.LastDeployedAt = &existing.Latest.At
	}
	return out, nil
}

// uploadCommand 는 에이전트 배포의 업로드 명령이다.
func uploadCommand(account Identity, d *AgentDeploy) HostingCommand {
	c := newCommand(cmdUpload, ownerOf(account), d.Team)
	c.App = ptr(d.App)
	c.Source = &HostingCommandSource{Key: d.Key(), SHA: d.ID}
	return c
}

// StartDeploy 는 올라온 폴더로 배포하라고 배포기에 보낸다 (Kotlin StartHostingAgentDeployService). 배포 하나에 명령은 하나다:
// 겹쳐 불러도 먼저 정한 commandId 를 준다. 실패한 배포를 다시 하려면 새 배포를 만든다.
func (s *Service) StartDeploy(ctx context.Context, userID uuid.UUID, id string) (*HostingCommandResponse, error) {
	d, err := s.requireDeploy(ctx, userID, id)
	if err != nil {
		return nil, err
	}
	if d.CommandID != nil {
		return &HostingCommandResponse{CommandID: *d.CommandID}, nil
	}
	// 배포를 만든 뒤 GitHub 계정 연결이 바뀌었으면(다른 팀이 됨) 저장해 둔 계정으로 보내지 않는다
	account, err := s.apps.AccountOf(ctx, userID)
	if err != nil {
		return nil, err
	}
	if account.ID != d.OwnerID || account.Team() != d.Team {
		return nil, ErrAccountChanged
	}
	size, err := s.uploads.Size(ctx, d.Key())
	if err != nil {
		return nil, err
	}
	if size == nil || *size != d.Bytes {
		return nil, ErrUploadMissing
	}
	if err := s.settleActive(ctx, userID, d.Team); err != nil {
		return nil, err
	}
	// 다른 회원의 진행 중 표시(GitHub 계정을 옮긴 경우)는 이 회원이 끝낼 수 없으니 치운다
	if cur, err := s.activeOfTeam(ctx, d.Team); err != nil {
		return nil, err
	} else if cur != "" && cur != d.ID {
		mine, err := s.activeOf(ctx, userID, d.Team)
		if err != nil {
			return nil, err
		}
		if mine == "" {
			if err := s.clearActive(ctx, d.Team, cur); err != nil {
				return nil, err
			}
		}
	}
	if ok, err := s.claimActive(ctx, d.Team, d.ID); err != nil {
		return nil, err
	} else if !ok {
		cur, _ := s.activeOfTeam(ctx, d.Team)
		if cur == "" {
			cur = "null"
		}
		return nil, withMessage(ErrDeployInProgress, "진행 중인 배포가 있습니다: "+cur+". 그 배포가 끝난 뒤 다시 시도해 주세요.")
	}
	c := uploadCommand(Identity{ID: d.OwnerID, Login: d.Login}, d)
	commandID, err := s.claimStart(ctx, d.ID, c.CommandID)
	if err != nil {
		return nil, err
	}
	// 먼저 정한 쪽이 기록하기 전에 멈췄으면(정한 지 오래됐는데 기록에 commandId 가 없음) 그 표시를 풀고 다시 정한다
	if commandID != c.CommandID {
		again, err := s.requireDeploy(ctx, userID, id)
		if err != nil {
			return nil, err
		}
		age, _, err := s.startClaimAge(ctx, d.ID)
		if err != nil {
			return nil, err
		}
		if again.CommandID == nil && age > staleStart {
			if err := s.releaseStart(ctx, d.ID, commandID); err != nil {
				return nil, err
			}
			if commandID, err = s.claimStart(ctx, d.ID, c.CommandID); err != nil {
				return nil, err
			}
		}
	}
	// 겹쳐 부른 쪽은 먼저 정한 명령을 받는다. 기록하고 보내는 것은 먼저 정한 쪽이 한다
	if commandID != c.CommandID {
		return &HostingCommandResponse{CommandID: commandID}, nil
	}
	// 보내기 전에 기록한다. 기록하거나 보내지 못하면 기록과 표시를 되돌려 다시 시작할 수 있게 한다
	started := *d
	now := s.now().Truncate(time.Second)
	started.CommandID, started.StartedAt = &commandID, &now
	err = s.saveDeploy(ctx, &started)
	if err == nil {
		err = s.queue.Send(ctx, c)
	}
	if err != nil {
		bg := context.WithoutCancel(ctx)
		_ = s.saveDeploy(bg, d)
		_ = s.releaseStart(bg, d.ID, commandID)
		_ = s.clearActive(bg, d.Team, d.ID)
		return nil, err
	}
	s.logger.Info("에이전트 배포를 시작했습니다", "user", userID, "app", d.Team+"/"+d.App, "deploy", d.ID, "command", commandID)
	return &HostingCommandResponse{CommandID: commandID}, nil
}
