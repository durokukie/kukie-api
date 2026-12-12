package compare

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/durokukie/kukie-api/internal/hosting"
)

// DaveID 는 GitHub 를 연결한 회원이다 (호스팅 레포 배포). GitHub id·계정명은 Kotlin 호스팅 시험의 값과 같다.
const DaveID = "01900000-0000-7000-8000-0000000000d1"

func init() { Users["dave"] = DaveID }

// 호스팅 시험 값 (Kotlin HostingIntegrationTest 의 상수와 같다)
const (
	hostingGeneration = "20261101T031500Z"
	hostingDeployment = "20261110T011744Z-0123456"
	hostingUploadID   = "0123456789abcdef0123456789abcdef01234567"
	daveGitHubID      = 127021195
)

// kukieTeam 은 GitHub 를 연결하지 않은 회원의 호스팅 팀 이름과 id 다.
func kukieTeam(userID string) (string, string) {
	k := hosting.Kukie(uuid.MustParse(userID))
	return k.Team(), strconv.FormatInt(k.ID, 10)
}

func hostingAppJSON(team, app string, ownerID string, repo bool, sha string) string {
	source := `"repo": { "id": 987654321, "fullName": "Recklehs/` + app + `" },`
	if !repo {
		source = `"source": { "type": "upload" },`
	}
	return `{"version": 1, "owner": { "id": ` + ownerID + `, "login": "Recklehs", "type": "User" }, ` + source + `
 "team": "` + team + `", "app": "` + app + `", "generation": "` + hostingGeneration + `",
 "url": "https://` + app + `--` + team + `.apps.dev.durokukie.com", "config": { "port": 3000, "size": "S", "source": "default" },
 "latest": { "deploymentId": "` + hostingDeployment + `", "commandId": null, "phase": "succeeded", "commit": { "sha": "` + sha + `", "message": "feat: 첫 화면" },
 "at": "2026-11-10T01:19:36Z" }, "addedLater": true}`
}

func hostingDeploymentJSON(id, phase, owner string, extra string) string {
	return `{"version": 1, "deploymentId": "` + id + `", "phase": "` + phase + `", "trigger": "push", "commit": { "sha": "0123456789abcdef" },
 "config": { "port": 3000, "size": "S", "source": "default", "start": "npm start" }, "build": { "method": "auto", "providers": ["node"], "versions": {"node": "22"}, "start": "npm start" },
 "imageReused": false, "hasLog": true, "failure": null, "startedAt": "2026-11-10T01:17:44.120Z", "updatedAt": "2026-11-10T01:17:51Z"` + owner + extra + `}`
}

// hostingFiles 는 두 가짜 버킷에 똑같이 넣는 상태 파일이다.
func hostingFiles() map[string]string {
	gh := strconv.Itoa(daveGitHubID)
	carolTeam, carolID := kukieTeam(CarolID)
	_, adminID := kukieTeam(AdminID)
	daveOwner := `, "owner": { "id": ` + gh + `, "login": "Recklehs" }, "repo": { "id": 1, "fullName": "Recklehs/gone" }`
	return map[string]string{
		"apps/recklehs/shop.json":                               hostingAppJSON("recklehs", "shop", gh, true, "0123456789abcdef"),
		"apps/recklehs/stolen.json":                             hostingAppJSON("recklehs", "stolen", "999", true, "0123456789abcdef"),
		"apps/recklehs/next.json":                               strings.Replace(hostingAppJSON("recklehs", "next", gh, true, "0123456789abcdef"), `"version": 1`, `"version": 2`, 1),
		"apps/recklehs/broken.json":                             "{",
		"apps/recklehs/notes.json":                              hostingAppJSON("recklehs", "notes", gh, false, hostingUploadID),
		"apps/recklehs/old.json":                                hostingAppJSON("recklehs", "old", gh, false, "0123456789abcdef"),
		"apps/recklehs/frozen.json":                             hostingAppJSON("recklehs", "frozen", gh, true, "0123456789abcdef"),
		"apps/_suspended/recklehs/frozen.json":                  `{ "version": 1, "team": "recklehs", "app": "frozen", "code": "abuse_mining", "at": "2026-11-17T03:00:00Z" }`,
		"uploads/recklehs/notes/" + hostingUploadID + ".tar.gz": "gzip",
		"apps/_repos/recklehs.json": `{ "version": 1, "owner": { "id": ` + gh + `, "login": "Recklehs", "type": "User" }, "allowed": true,
 "repos": [{ "id": 1, "fullName": "Recklehs/shop", "private": true }, { "id": 2, "fullName": "Recklehs/fourth", "private": false },
 { "id": 3, "fullName": "Recklehs/shop-frontend", "private": true }], "at": "2026-11-12T01:17:44Z" }`,
		"apps/_skipped/recklehs.json": `{ "version": 1, "sender": { "id": ` + gh + `, "login": "Recklehs" }, "repo": { "id": 2, "fullName": "Recklehs/fourth" },
 "commandId": "cmd-1", "app": null, "reason": "app_limit", "at": "2026-11-10T02:00:00Z" }`,
		"apps/_runtime/recklehs/shop.json": `{ "version": 1, "team": "recklehs", "app": "shop", "state": "crashing", "replicas": 1, "ready": 0, "restarts": 4,
 "lastExit": { "reason": "OOMKilled", "exitCode": 137, "at": "2026-11-10T02:10:00Z" }, "since": "2026-11-10T02:05:00Z" }`,
		"deployments/recklehs/shop/" + hostingGeneration + "/" + hostingDeployment + ".json": hostingDeploymentJSON(hostingDeployment, "succeeded", "", ""),
		"deployments/recklehs/shop/" + hostingGeneration + "/" + hostingDeployment + ".log":  "=== build ===\nnpm ci\n=== app ===\nlistening 3000\n",
		"deployments/recklehs/shop/" + hostingGeneration + "/20261110T021744Z-0abcdef.json":  hostingDeploymentJSON("20261110T021744Z-0abcdef", "failed", "", `, "commandId": "c-2"`),
		"deployments/recklehs/shop/_logs/20261110T020100Z.log": "2026-11-10T01:59:58Z before\n[web-1] 2026-11-10T02:00:01Z hello\n배포기 안내\n" +
			"[web-1] 2026-11-10T02:00:30Z 두 번째\n2026-10-01T00:00:00Z 옛 세대\n",
		"deployments/recklehs/shop/_logs/20261110T020200Z.log": "[web-1] 2026-11-10T02:00:30Z 두 번째\n2026-11-10T02:01:10Z later\n",
		"deployments/recklehs/shop/_logs/20261110T030000Z.log": "2026-11-10T02:59:00Z far\n",
		// 지운 앱: 주인이 적힌 기록과, 남의 기록
		"deployments/recklehs/gone/20261020T000000Z/20261020T000000Z-abcdef0.json": hostingDeploymentJSON("20261020T000000Z-abcdef0", "succeeded", daveOwner, ""),
		"deployments/recklehs/gone/20261020T000000Z/20261020T000000Z-abcdef0.log":  "gone build\n",
		"deployments/recklehs/other/20261021T000000Z/20261021T000000Z-abcdef1.json": hostingDeploymentJSON("20261021T000000Z-abcdef1", "failed",
			`, "owner": { "id": 999 }`, ""),
		"deployments/recklehs/shop/20261001T000000Z/20261001T000000Z-abcdef2.json": hostingDeploymentJSON("20261001T000000Z-abcdef2", "succeeded", daveOwner, ""),
		// 팀 DB 내보내기: 끝난 것, 멈춘 것, 남의 것
		"deployments/recklehs/_db/20261110T000000Z-0a1b2c3d.json": `{ "version": 1, "exportId": "20261110T000000Z-0a1b2c3d", "owner": { "id": ` + gh + ` },
 "phase": "succeeded", "bytes": 2048, "failure": null, "startedAt": "2026-11-10T00:00:00Z", "updatedAt": "2026-11-10T00:01:00Z" }`,
		"deployments/recklehs/_db/20261111T000000Z-0a1b2c3e.json": `{ "version": 1, "exportId": "20261111T000000Z-0a1b2c3e", "owner": { "id": ` + gh + ` },
 "phase": "running", "startedAt": "2026-11-11T00:00:00Z", "updatedAt": "2026-11-11T00:01:00Z" }`,
		"deployments/recklehs/_db/20261112T000000Z-0a1b2c3f.json": `{ "version": 1, "exportId": "20261112T000000Z-0a1b2c3f", "owner": { "id": 999 },
 "phase": "succeeded", "startedAt": "2026-11-12T00:00:00Z", "updatedAt": "2026-11-12T00:01:00Z" }`,
		// 관리자는 가입한 Kukie 계정, carol 은 업로드 앱이 하나 있는 Kukie 계정 (탈퇴하면 지운다)
		"apps/_members/" + adminID + ".json":        `{ "version": 1, "owner": { "id": ` + adminID + ` } }`,
		"apps/" + carolTeam + "/memo.json":          strings.ReplaceAll(hostingAppJSON(carolTeam, "memo", carolID, false, hostingUploadID), "Recklehs", carolTeam),
		"apps/" + carolTeam + "/memo-copy.json.bak": "{}",
	}
}

// takeCommands 는 그 서버가 큐에 넣은 명령이다 (Inspect 용).
func takeCommands(t *Target) any { return t.Hosting.TakeMessages() }

// HostingScenario 는 호스팅 단계다. 탈퇴 단계 앞에 둔다.
func HostingScenario() []Step {
	return []Step{
		{Name: "호스팅: 회원·상태 파일", Hook: func(ctx context.Context, t *Target) error {
			for k, v := range hostingFiles() {
				t.Hosting.Put(k, v)
			}
			_, err := t.DB.Exec(ctx, `insert into tbl_user (id, name, email, github_id, github_login, created_at, updated_at)
				values ('`+DaveID+`', 'Dave', 'dave@example.com', `+strconv.Itoa(daveGitHubID)+`, 'Recklehs', now(), now())`)
			return err
		}},
		// 목록
		{Name: "호스팅 앱 목록 (GitHub 계정)", As: "dave", Method: "GET", Path: "/hosting/apps"},
		{Name: "호스팅 앱 목록 (가입한 Kukie 계정)", As: "admin", Method: "GET", Path: "/hosting/apps"},
		{Name: "호스팅 앱 목록 (가입 안 함)", As: "bob", Method: "GET", Path: "/hosting/apps"},
		{Name: "호스팅 앱 목록: 로그인 안 함", Method: "GET", Path: "/hosting/apps"},
		// 배포 시작
		{Name: "호스팅 배포 시작", As: "dave", Method: "POST", Path: "/hosting/apps", Body: `{"repository":"recklehs/SHOP"}`},
		{Name: "호스팅 배포 시작: 곧바로 다시", As: "dave", Method: "POST", Path: "/hosting/apps", Body: `{"repository":"Recklehs/fourth"}`},
		{Name: "호스팅 배포 시작: 허용하지 않은 레포", As: "dave", Method: "POST", Path: "/hosting/apps", Body: `{"repository":"Recklehs/nope"}`},
		{Name: "호스팅 배포 시작: 레포 공백", As: "dave", Method: "POST", Path: "/hosting/apps", Body: `{"repository":"  "}`},
		{Name: "호스팅 배포 시작: 레포 없음", As: "dave", Method: "POST", Path: "/hosting/apps", Body: `{}`},
		{Name: "호스팅 배포 시작: App 설치 안 함", As: "bob", Method: "POST", Path: "/hosting/apps", Body: `{"repository":"Recklehs/shop"}`},
		{Name: "호스팅 배포 시작 명령", Inspect: takeCommands},
		// 재배포·삭제·연결
		{Name: "호스팅 삭제: 남의 앱", As: "dave", Method: "DELETE", Path: "/hosting/apps/stolen"},
		{Name: "호스팅 삭제: 이름 모양 아님", As: "dave", Method: "DELETE", Path: "/hosting/apps/Bad_Name"},
		{Name: "호스팅 삭제: 정지된 앱", As: "dave", Method: "DELETE", Path: "/hosting/apps/frozen"},
		{Name: "호스팅 삭제", As: "dave", Method: "DELETE", Path: "/hosting/apps/shop"},
		{Name: "호스팅 삭제: 곧바로 다시", As: "dave", Method: "DELETE", Path: "/hosting/apps/shop"},
		{Name: "호스팅 재배포", As: "dave", Method: "POST", Path: "/hosting/apps/shop/redeploy"},
		{Name: "호스팅 재배포 (업로드 앱은 마지막 업로드를 다시)", As: "dave", Method: "POST", Path: "/hosting/apps/notes/redeploy"},
		{Name: "호스팅 재배포: 업로드가 지워진 앱", As: "dave", Method: "POST", Path: "/hosting/apps/old/redeploy"},
		{Name: "호스팅 연결: 다른 앱이 쓰는 레포", As: "dave", Method: "POST", Path: "/hosting/apps/notes/connect", Body: `{"repository":"recklehs/shop"}`},
		{Name: "호스팅 연결: 레포 앱", As: "dave", Method: "POST", Path: "/hosting/apps/shop/connect", Body: `{"repository":"Recklehs/shop-frontend"}`},
		{Name: "호스팅 연결: 레포 공백", As: "dave", Method: "POST", Path: "/hosting/apps/notes/connect", Body: `{"repository":""}`},
		{Name: "호스팅 연결", As: "dave", Method: "POST", Path: "/hosting/apps/notes/connect", Body: `{"repository":"Recklehs/shop-frontend"}`},
		{Name: "호스팅 재배포·삭제·연결 명령", Inspect: takeCommands},
		// 로그·기록
		{Name: "호스팅 빌드 로그", As: "dave", Method: "GET", Path: "/hosting/apps/shop/deployments/" + hostingDeployment + "/log"},
		{Name: "호스팅 빌드 로그: 없음", As: "dave", Method: "GET", Path: "/hosting/apps/shop/deployments/20261110T021744Z-0abcdef/log"},
		{Name: "호스팅 빌드 로그: id 모양 아님", As: "dave", Method: "GET", Path: "/hosting/apps/shop/deployments/x/log"},
		{Name: "호스팅 빌드 로그: 남의 앱", As: "dave", Method: "GET", Path: "/hosting/apps/stolen/deployments/" + hostingDeployment + "/log"},
		{Name: "호스팅 실행 로그", As: "dave", Method: "GET", Path: "/hosting/apps/shop/logs?from=2026-11-10T02:00:00Z&to=2026-11-10T02:02:00Z"},
		{Name: "호스팅 실행 로그: 기간 거꾸로", As: "dave", Method: "GET", Path: "/hosting/apps/shop/logs?from=2026-11-10T03:00:00Z&to=2026-11-10T02:00:00Z"},
		{Name: "호스팅 실행 로그: 31일 넘음", As: "dave", Method: "GET", Path: "/hosting/apps/shop/logs?from=2026-09-01T00:00:00Z&to=2026-11-10T02:00:00Z"},
		{Name: "호스팅 실행 로그: 시각 모양 아님", As: "dave", Method: "GET", Path: "/hosting/apps/shop/logs?from=yesterday"},
		{Name: "호스팅 실행 로그: 기본 1시간", As: "dave", Method: "GET", Path: "/hosting/apps/shop/logs"},
		{Name: "호스팅 앱 기록", As: "dave", Method: "GET", Path: "/hosting/apps/shop/record"},
		{Name: "호스팅 앱 기록: 남의 앱", As: "dave", Method: "GET", Path: "/hosting/apps/stolen/record"},
		{Name: "호스팅 지운 앱 기록", As: "dave", Method: "GET", Path: "/hosting/history"},
		{Name: "호스팅 지운 앱 기록 (Kukie 계정)", As: "bob", Method: "GET", Path: "/hosting/history"},
		{Name: "호스팅 지운 앱 빌드 로그", As: "dave", Method: "GET", Path: "/hosting/history/gone/20261020T000000Z/deployments/20261020T000000Z-abcdef0/log"},
		{Name: "호스팅 지운 앱 빌드 로그: 남의 기록", As: "dave", Method: "GET", Path: "/hosting/history/other/20261021T000000Z/deployments/20261021T000000Z-abcdef1/log"},
		// 팀 DB 내보내기
		{Name: "호스팅 DB 내보내기 목록", As: "dave", Method: "GET", Path: "/hosting/db/exports"},
		{Name: "호스팅 DB 내보내기 요청", As: "dave", Method: "POST", Path: "/hosting/db/exports"},
		{Name: "호스팅 DB 내보내기 요청: 곧바로 다시", As: "dave", Method: "POST", Path: "/hosting/db/exports"},
		{Name: "호스팅 DB 내보내기 요청: 가입 안 함", As: "bob", Method: "POST", Path: "/hosting/db/exports"},
		// 사용 신청 (Kukie 계정은 GitHub 에 묻지 않는다)
		{Name: "호스팅 신청: 동의 안 함", As: "bob", Method: "POST", Path: "/hosting/membership", Body: `{"agreed":false}`},
		{Name: "호스팅 신청: 동의 칸 없음", As: "bob", Method: "POST", Path: "/hosting/membership", Body: `{}`},
		{Name: "호스팅 신청", As: "bob", Method: "POST", Path: "/hosting/membership", Body: `{"agreed":true}`},
		{Name: "호스팅 신청: 곧바로 다시", As: "bob", Method: "POST", Path: "/hosting/membership", Body: `{"agreed":true}`},
		{Name: "호스팅 내보내기·신청 명령", Inspect: takeCommands},
		// 코딩 에이전트 로그인
		{Name: "에이전트 로그인 시작", Method: "POST", Path: "/hosting/agent/login", Save: map[string]string{"code1": "code", "poll1": "pollToken"}},
		{Name: "에이전트 로그인 요청 보기", As: "admin", Method: "GET", Path: "/hosting/agent/login/{{code1}}"},
		{Name: "에이전트 로그인 요청 보기: 모르는 코드", As: "admin", Method: "GET", Path: "/hosting/agent/login/zzzz-zzzz"},
		{Name: "에이전트 토큰: 아직", Method: "POST", Path: "/hosting/agent/token", Form: true, Body: "pollToken={{poll1}}"},
		{Name: "에이전트 토큰: pollToken 없음", Method: "POST", Path: "/hosting/agent/token", Form: true, Body: "other=1"},
		{Name: "에이전트 토큰: 모르는 pollToken", Method: "POST", Path: "/hosting/agent/token", Form: true, Body: "pollToken=pt_nope"},
		{Name: "에이전트 로그인 허용: 가입 안 한 계정", As: "bob", Method: "POST", Path: "/hosting/agent/login/{{code1}}/approve"},
		{Name: "에이전트 토큰: 허용 안 된 계정", Method: "POST", Path: "/hosting/agent/token", Form: true, Body: "pollToken={{poll1}}"},
		{Name: "에이전트 로그인 허용: 이미 처리", As: "admin", Method: "POST", Path: "/hosting/agent/login/{{code1}}/approve"},
		{Name: "에이전트 로그인 다시 시작", Method: "POST", Path: "/hosting/agent/login", Save: map[string]string{"code2": "code", "poll2": "pollToken"}},
		{Name: "에이전트 로그인 허용", As: "admin", Method: "POST", Path: "/hosting/agent/login/{{code2}}/approve"},
		{Name: "에이전트 토큰 받기", Method: "POST", Path: "/hosting/agent/token", Form: true, Body: "pollToken={{poll2}}", Save: map[string]string{"agentKey": "~bearer"}},
		{Name: "에이전트 토큰: 한 번만", Method: "POST", Path: "/hosting/agent/token", Form: true, Body: "pollToken={{poll2}}"},
		{Name: "에이전트 로그인 세 번째", Method: "POST", Path: "/hosting/agent/login", Save: map[string]string{"code3": "code", "poll3": "pollToken"}},
		{Name: "에이전트 로그인 거부", As: "admin", Method: "POST", Path: "/hosting/agent/login/{{code3}}/deny"},
		{Name: "에이전트 토큰: 거부됨", Method: "POST", Path: "/hosting/agent/token", Form: true, Body: "pollToken={{poll3}}"},
		{Name: "에이전트 로그인: 로그인 안 함", Method: "GET", Path: "/hosting/agent/login/{{code3}}"},
		// 에이전트 키
		{Name: "연결한 에이전트", As: "admin", Method: "GET", Path: "/hosting/agent-keys", Save: map[string]string{"agentKeyID": "0.id"}},
		{Name: "에이전트 키로 앱 목록 (받지 않음)", As: "key:agentKey", Method: "GET", Path: "/hosting/apps"},
		{Name: "에이전트 키로 키 목록 (받지 않음)", As: "key:agentKey", Method: "GET", Path: "/hosting/agent-keys"},
		{Name: "에이전트 끊기: 남의 키", As: "bob", Method: "DELETE", Path: "/hosting/agent-keys/{{agentKeyID}}"},
		{Name: "연결한 에이전트 (남이 끊지 못함)", As: "admin", Method: "GET", Path: "/hosting/agent-keys"},
		{Name: "에이전트 끊기: id 모양 아님", As: "admin", Method: "DELETE", Path: "/hosting/agent-keys/nope"},
		{Name: "에이전트 끊기", As: "admin", Method: "DELETE", Path: "/hosting/agent-keys/{{agentKeyID}}"},
		{Name: "연결한 에이전트 (끊은 뒤)", As: "admin", Method: "GET", Path: "/hosting/agent-keys"},
	}
}

// HostingWithdrawalSteps 는 carol 이 탈퇴한 뒤 그 Kukie 계정의 앱에 보낸 삭제 명령이다.
func HostingWithdrawalSteps() []Step {
	return []Step{{Name: "탈퇴한 회원의 호스팅 앱 삭제 명령", Inspect: takeCommands}}
}

// hostingAnalysisAnswer 는 배포 실패 분석 단계에서 가짜 오픈소스 모델이 주는 답이다. 끝나면 LLMAnswer 로 되돌린다.
const hostingAnalysisAnswer = `{"cause": " 앱이 PORT 를 듣지 않음 ", "fixes": ["PORT 환경변수를 읽게 고친다", " "]}`

// agentAppFile 은 관리자(가입한 Kukie 계정)의 업로드 앱 파일이다. latest.commandId 는 그 서버가 보낸 업로드 명령이다.
func agentAppFile(t *Target, phase string) (string, string) {
	team, id := kukieTeam(AdminID)
	app := strings.ReplaceAll(hostingAppJSON(team, "notes2", id, false, t.Vars["dep1"]), `"commandId": null`, `"commandId": "`+t.Vars["agentCmd"]+`"`)
	app = strings.Replace(app, `"phase": "succeeded"`, `"phase": "`+phase+`"`, 1)
	return "apps/" + team + "/notes2.json", strings.ReplaceAll(app, "Recklehs", team)
}

func putAgentDeploy(phase string) func(context.Context, *Target) error {
	return func(_ context.Context, t *Target) error {
		key, body := agentAppFile(t, phase)
		t.Hosting.Put(key, body)
		team, _ := kukieTeam(AdminID)
		t.Hosting.Put("deployments/"+team+"/notes2/"+hostingGeneration+"/"+hostingDeployment+".json",
			strings.Replace(hostingDeploymentJSON(hostingDeployment, phase, "", `, "commandId": "`+t.Vars["agentCmd"]+`"`), `"updatedAt": "2026-11-10T01:17:51Z"`,
				`"updatedAt": "`+time.Now().UTC().Format(time.RFC3339)+`"`, 1))
		return nil
	}
}

// HostingDeployScenario 는 앱 상세·AI 분석·코딩 에이전트 배포 단계다. HostingScenario 뒤에 둔다.
func HostingDeployScenario() []Step {
	failed := "20261110T031744Z-0bbbbbb"
	return []Step{
		{Name: "호스팅: 빌드 실패 배포·분석 답", Hook: func(_ context.Context, t *Target) error {
			t.Hosting.Put("deployments/recklehs/shop/"+hostingGeneration+"/"+failed+".json", hostingDeploymentJSON(failed, "failed", "",
				`, "failure": {"code": "build_failed", "message": "npm ERR! token=abcdefghijklmnop1234"}`))
			t.Hosting.Put("deployments/recklehs/shop/"+hostingGeneration+"/"+failed+".log", "=== build ===\nnpm ERR! missing script\nAuthorization: Bearer abc.def\n")
			t.LLM.SetAnswer(hostingAnalysisAnswer)
			return nil
		}},
		{Name: "호스팅 앱 상세", As: "dave", Method: "GET", Path: "/hosting/apps/shop"},
		{Name: "호스팅 앱 상세: 정지된 앱", As: "dave", Method: "GET", Path: "/hosting/apps/frozen"},
		{Name: "호스팅 앱 상세: 남의 앱", As: "dave", Method: "GET", Path: "/hosting/apps/stolen"},
		{Name: "호스팅 AI 분석", As: "dave", Method: "POST", Path: "/hosting/apps/shop/deployments/" + failed + "/analysis"},
		{Name: "호스팅 AI 분석: AI 가 받은 물음", Inspect: llmRequests},
		{Name: "호스팅 AI 분석: 저장한 답", As: "dave", Method: "POST", Path: "/hosting/apps/shop/deployments/" + failed + "/analysis"},
		{Name: "호스팅 AI 분석: 분석할 수 없는 배포", As: "dave", Method: "POST", Path: "/hosting/apps/shop/deployments/20261110T021744Z-0abcdef/analysis"},
		{Name: "호스팅 AI 분석: 성공한 배포", As: "dave", Method: "POST", Path: "/hosting/apps/shop/deployments/" + hostingDeployment + "/analysis"},
		{Name: "호스팅 AI 분석: 없는 배포", As: "dave", Method: "POST", Path: "/hosting/apps/shop/deployments/20261110T011744Z-7777777/analysis"},
		{Name: "호스팅 AI 분석: 남의 앱", As: "dave", Method: "POST", Path: "/hosting/apps/stolen/deployments/" + failed + "/analysis"},
		{Name: "호스팅: 분석 답 되돌리기", Hook: func(_ context.Context, t *Target) error { t.LLM.SetAnswer(LLMAnswer); return nil }},
		// 코딩 에이전트 배포 (관리자: 가입한 Kukie 계정)
		{Name: "에이전트 배포용 로그인", Method: "POST", Path: "/hosting/agent/login", Save: map[string]string{"code4": "code", "poll4": "pollToken"}},
		{Name: "에이전트 배포용 허용", As: "admin", Method: "POST", Path: "/hosting/agent/login/{{code4}}/approve"},
		{Name: "에이전트 배포용 키", Method: "POST", Path: "/hosting/agent/token", Form: true, Body: "pollToken={{poll4}}", Save: map[string]string{"agentKey2": "~bearer"}},
		{Name: "에이전트 배포 만들기: 이름 규칙", As: "key:agentKey2", Method: "POST", Path: "/hosting/agent/deploys", Form: true, Body: "name=My+Shop&bytes=4"},
		{Name: "에이전트 배포 만들기: 숫자로 시작", As: "key:agentKey2", Method: "POST", Path: "/hosting/agent/deploys", Form: true, Body: "name=2048-game&bytes=4"},
		{Name: "에이전트 배포 만들기: 크기 0", As: "key:agentKey2", Method: "POST", Path: "/hosting/agent/deploys", Form: true, Body: "name=notes2&bytes=0"},
		{Name: "에이전트 배포 만들기: 크기 없음", As: "key:agentKey2", Method: "POST", Path: "/hosting/agent/deploys", Form: true, Body: "name=notes2"},
		{Name: "에이전트 배포 만들기: 이름 없음", As: "key:agentKey2", Method: "POST", Path: "/hosting/agent/deploys", Form: true, Body: "bytes=4"},
		{Name: "에이전트 배포 만들기: 50MB 넘음", As: "key:agentKey2", Method: "POST", Path: "/hosting/agent/deploys", Form: true, Body: "name=notes2&bytes=52428801"},
		{Name: "에이전트 배포 만들기: 가입 안 한 계정", As: "bob", Method: "POST", Path: "/hosting/agent/deploys", Form: true, Body: "name=notes2&bytes=4"},
		{Name: "에이전트 배포 만들기: 로그인 안 함", Method: "POST", Path: "/hosting/agent/deploys", Form: true, Body: "name=notes2&bytes=4"},
		{Name: "에이전트 배포 만들기", As: "key:agentKey2", Method: "POST", Path: "/hosting/agent/deploys", Form: true, Body: "name=notes2&bytes=4",
			Save: map[string]string{"dep1": "deployId"}},
		{Name: "에이전트 배포 시작: 올리기 전", As: "key:agentKey2", Method: "POST", Path: "/hosting/agent/deploys/{{dep1}}/start"},
		{Name: "에이전트 배포 기다리기: 시작 전", As: "key:agentKey2", Method: "GET", Path: "/hosting/agent/deploys/{{dep1}}/wait?timeout=0"},
		{Name: "에이전트 배포: 올리기", Hook: func(_ context.Context, t *Target) error {
			team, _ := kukieTeam(AdminID)
			t.Hosting.Put("uploads/"+team+"/notes2/"+t.Vars["dep1"]+".tar.gz", "gzip")
			return nil
		}},
		{Name: "에이전트 배포 시작", As: "key:agentKey2", Method: "POST", Path: "/hosting/agent/deploys/{{dep1}}/start", Save: map[string]string{"agentCmd": "commandId"}},
		{Name: "에이전트 배포 시작: 다시 불러도 같은 명령", As: "key:agentKey2", Method: "POST", Path: "/hosting/agent/deploys/{{dep1}}/start"},
		{Name: "에이전트 배포 명령", Inspect: takeCommands},
		{Name: "에이전트 배포 만들기: 진행 중", As: "key:agentKey2", Method: "POST", Path: "/hosting/agent/deploys", Form: true, Body: "name=other&bytes=4"},
		{Name: "에이전트 배포 기다리기: 대기", As: "key:agentKey2", Method: "GET", Path: "/hosting/agent/deploys/{{dep1}}/wait?timeout=0", Ignore: []string{"elapsed"}},
		{Name: "에이전트 배포 기다리기: timeout 숫자 아님", As: "key:agentKey2", Method: "GET", Path: "/hosting/agent/deploys/{{dep1}}/wait?timeout=abc"},
		{Name: "에이전트 배포 기다리기: 남의 배포", As: "admin", Method: "GET", Path: "/hosting/agent/deploys/" + strings.Repeat("a", 40) + "/wait?timeout=0"},
		{Name: "에이전트 배포: 빌드 중", Hook: putAgentDeploy("building")},
		{Name: "에이전트 배포 기다리기: 빌드 중", As: "key:agentKey2", Method: "GET", Path: "/hosting/agent/deploys/{{dep1}}/wait?timeout=0", Ignore: []string{"elapsed"}},
		{Name: "에이전트 배포: 끝남", Hook: putAgentDeploy("succeeded")},
		{Name: "에이전트 배포 기다리기: 끝남", As: "key:agentKey2", Method: "GET", Path: "/hosting/agent/deploys/{{dep1}}/wait", Ignore: []string{"elapsed"}},
		{Name: "에이전트 배포 기다리기: 에이전트 토큰 없이 (접근 토큰)", As: "admin", Method: "GET", Path: "/hosting/agent/deploys/{{dep1}}/wait?timeout=0", Ignore: []string{"elapsed"}},
	}
}
