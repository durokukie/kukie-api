package hosting

import (
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/durokukie/kukie-api/internal/jsontime"
)

// 명령 종류 (Kotlin HostingCommand 의 상수).
const (
	cmdDeploy   = "deploy"
	cmdRedeploy = "redeploy"
	cmdDelete   = "delete"
	cmdConnect  = "connect"
	cmdUpload   = "upload"
	cmdJoin     = "join"
	cmdDBExport = "db_export"
	// 앱 이름은 밑줄로 시작할 수 없어 겹치지 않는다
	newAppTarget = "_new"
)

// HostingCommandAccount 는 명령의 owner 다. NON_NULL 은 명령 자체의 칸에만 걸려 owner·repo 안의 null 은 쓴다 (Kotlin 과 같다).
type HostingCommandAccount struct {
	ID    int64   `json:"id"`
	Login *string `json:"login"`
	Type  *string `json:"type"`
}

// HostingCommandRepo 는 명령의 repo 다.
type HostingCommandRepo struct {
	ID       *int64 `json:"id"`
	FullName string `json:"fullName"`
}

// HostingCommandSource 는 업로드 명령에만: 서버가 받아 둔 폴더의 키와 업로드 id(커밋 sha 자리).
type HostingCommandSource struct {
	Key string `json:"key"`
	SHA string `json:"sha"`
}

// HostingCommand 는 배포기에 보내는 명령이다 (Kotlin HostingCommand, @JsonInclude(NON_NULL)).
type HostingCommand struct {
	Version    int                   `json:"version"`
	CommandID  string                `json:"commandId"`
	Type       string                `json:"type"`
	At         jsontime.Instant      `json:"at"`
	Owner      HostingCommandAccount `json:"owner"`
	Repo       *HostingCommandRepo   `json:"repo,omitempty"`
	Team       string                `json:"team"`
	App        *string               `json:"app,omitempty"`
	Generation *string               `json:"generation,omitempty"`
	Source     *HostingCommandSource `json:"source,omitempty"`
	Start      *string               `json:"start,omitempty"`
	RetryOf    *string               `json:"retryOf,omitempty"`
	Redeploy   *bool                 `json:"redeploy,omitempty"`
}

// Target 은 같은 요청을 연달아 보냈는지 가릴 때 쓰는 이름이다. 배포 시작은 계정에 하나다.
func (c HostingCommand) Target() string {
	if c.App != nil {
		return *c.App
	}
	return newAppTarget
}

func nowSeconds() jsontime.Instant { return jsontime.InstantAt(time.Now().Truncate(time.Second)) }

func ptr[T any](v T) *T { return &v }

func ownerOf(i Identity) HostingCommandAccount {
	return HostingCommandAccount{ID: i.ID, Login: ptr(i.Login)}
}

func newCommand(typ string, owner HostingCommandAccount, team string) HostingCommand {
	return HostingCommand{Version: fileVersion, CommandID: uuid.NewString(), Type: typ, At: nowSeconds(), Owner: owner, Team: team}
}

// dbExportCommand 는 팀 DB 내보내기다. commandId 가 내보내기 id 이고, 시각으로 시작해 키 순서가 곧 시간 순서다.
func dbExportCommand(account Identity, now time.Time) HostingCommand {
	c := newCommand(cmdDBExport, ownerOf(account), account.Team())
	c.CommandID = stamp(now) + "-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:8]
	c.At = jsontime.InstantAt(now.Truncate(time.Second))
	return c
}

// joinCommand 는 가입이다. 배포기가 이 계정의 팀을 만든다.
func joinCommand(account Identity) HostingCommand {
	return newCommand(cmdJoin, ownerOf(account), account.Team())
}

// commandOf 는 앱 하나에 대한 명령이다 (Kotlin HostingCommand.of). 앱 파일의 owner 를 그대로 싣는다.
func commandOf(typ string, app *HostingApp) HostingCommand {
	c := newCommand(typ, HostingCommandAccount{ID: app.Owner.ID, Login: app.Owner.Login, Type: app.Owner.Type}, app.Team)
	if app.Repo != nil {
		c.Repo = &HostingCommandRepo{FullName: app.Repo.FullName}
	}
	c.App, c.Generation = ptr(app.App), ptr(app.Generation)
	return c
}

func deployCommand(account Identity, repository string) HostingCommand {
	c := newCommand(cmdDeploy, ownerOf(account), account.Team())
	c.Repo = &HostingCommandRepo{FullName: repository}
	return c
}

func uploadKey(team, app, id string) string {
	return "uploads/" + team + "/" + app + "/" + id + ".tar.gz"
}

// reuploadCommand 는 업로드 앱의 마지막 배포에 쓴 업로드를 다시 보낸다.
func reuploadCommand(app *HostingApp) HostingCommand {
	id := app.Latest.Commit.SHA
	c := commandOf(cmdUpload, app)
	c.Owner = HostingCommandAccount{ID: app.Owner.ID, Login: app.Owner.Login}
	c.Generation = nil
	c.Source = &HostingCommandSource{Key: uploadKey(app.Team, app.App, id), SHA: id}
	c.Redeploy = ptr(true)
	return c
}

// connectCommand 는 업로드로 만든 앱에 레포를 잇는다. 세대는 그사이 지웠다 다시 만든 앱이 아닌지 배포기가 확인하는 데 쓴다.
func connectCommand(account Identity, app *HostingApp, repository string) HostingCommand {
	c := newCommand(cmdConnect, ownerOf(account), app.Team)
	c.Repo = &HostingCommandRepo{FullName: repository}
	c.App, c.Generation = ptr(app.App), ptr(app.Generation)
	return c
}
