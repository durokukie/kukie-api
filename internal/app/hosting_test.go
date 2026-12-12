package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/durokukie/kukie-api/internal/hosting"
	"github.com/durokukie/kukie-api/internal/testsupport"
)

// Kotlin HostingIntegrationTest·HostingDataIntegrationTest·HostingHistoryIntegrationTest·HostingAgentLoginIntegrationTest 의 경우를 옮겼다.
// Kotlin 은 가짜 상태 저장소·큐를 끼우지만, 여기서는 진짜 AWS SDK 호출을 가짜 S3·SQS(testsupport.FakeHostingAWS)로 보낸다.

const (
	hostingGen    = "20261101T031500Z"
	hostingDeploy = "20261110T011744Z-0123456"
	hostingUpload = "0123456789abcdef0123456789abcdef01234567"
	githubID      = 127021195
)

type hostingEnv struct {
	testApp
	t     *testing.T
	fake  *testsupport.FakeHostingAWS
	gh    []string // GitHub(Recklehs) 를 연결한 회원
	ghID  uuid.UUID
	login string // GitHub 이 지금 알려 주는 계정명
}

func newHostingEnv(t *testing.T, extra ...map[string]string) *hostingEnv {
	t.Setenv("AWS_ACCESS_KEY_ID", "test")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "test")
	fake := testsupport.StartFakeHostingAWS()
	t.Cleanup(fake.Close)
	env := map[string]string{"HOSTING_STATE_BUCKET": "kukie-hosting-state", "HOSTING_COMMANDS_QUEUE_URL": fake.QueueURL(),
		"AWS_ENDPOINT_URL_S3": fake.URL, "AWS_ENDPOINT_URL_SQS": fake.URL, "HOSTING_GITHUBAPP": "kukie-hosting-test", "HOSTING_AGENTPOLLWAIT": "2s"}
	for _, m := range extra {
		for k, v := range m {
			env[k] = v
		}
	}
	a := newTestApp(t, env)
	e := &hostingEnv{testApp: a, t: t, fake: fake, login: "Recklehs"}
	// 가짜 GitHub: 계정 id 로 지금 계정명을 준다
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if e.login == "" {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = w.Write([]byte(`{"login":"` + e.login + `","created_at":"2020-01-01T00:00:00Z"}`))
	}))
	t.Cleanup(gh.Close)
	a.Hosting.GitHubAPI = gh.URL
	e.ghID, e.gh = a.user(t, "Recklehs", "recklehs@example.com")
	_, err := a.pool.Exec(t.Context(), `update tbl_user set github_id = $2, github_login = 'Recklehs' where id = $1`, e.ghID, githubID)
	require.NoError(t, err)
	return e
}

func hostingApp(app string, ownerID int64, uploaded bool, sha string) string {
	source := `"repo": { "id": 987654321, "fullName": "Recklehs/` + app + `" },`
	if uploaded {
		source = `"source": { "type": "upload" },`
	}
	return `{"version": 1, "owner": { "id": ` + strconv.FormatInt(ownerID, 10) + `, "login": "Recklehs", "type": "User" }, ` + source + `
 "team": "recklehs", "app": "` + app + `", "generation": "` + hostingGen + `", "url": "https://` + app + `-recklehs.apps.dev.durokukie.com",
 "config": { "port": 3000, "size": "S", "source": "default" },
 "latest": { "deploymentId": "` + hostingDeploy + `", "phase": "succeeded", "commit": { "sha": "` + sha + `", "message": "feat: 첫 화면" }, "at": "2026-11-10T01:19:36Z" },
 "addedLater": true}`
}

func (e *hostingEnv) putApp(app string) {
	e.fake.Put("apps/recklehs/"+app+".json", hostingApp(app, githubID, false, "0123456789abcdef"))
}

func (e *hostingEnv) putUploadApp(app, sha string) {
	e.fake.Put("apps/recklehs/"+app+".json", hostingApp(app, githubID, true, sha))
}

func (e *hostingEnv) putRepos(allowed bool, repos ...string) {
	var items []string
	for i, r := range repos {
		items = append(items, `{ "id": `+strconv.Itoa(i+1)+`, "fullName": "`+r+`", "private": true }`)
	}
	e.fake.Put("apps/_repos/recklehs.json", `{ "version": 1, "owner": { "id": 127021195, "login": "Recklehs", "type": "User" }, "allowed": `+
		strconv.FormatBool(allowed)+`, "repos": [`+strings.Join(items, ",")+`], "at": "2026-11-12T01:17:44Z" }`)
}

func (e *hostingEnv) json(method, path, body string, h []string) (int, map[string]any) {
	e.t.Helper()
	rec := e.do(method, path, body, h...)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func TestHostingDisabled(t *testing.T) {
	a := newTestApp(t, nil)
	_, h := a.user(t, "회원", "member@example.com")
	for _, p := range []string{"/hosting/apps", "/hosting/history", "/hosting/db/exports"} {
		st, code := a.errCode("GET", p, "", h)
		assert.Equal(t, [2]any{503, "HOSTING_DISABLED"}, [2]any{st, code}, p)
	}
	st, code := a.errCode("POST", "/hosting/membership", `{"agreed":true}`, h)
	assert.Equal(t, [2]any{503, "HOSTING_DISABLED"}, [2]any{st, code})
	// Kotlin DeleteAccountHostingDisabledIntegrationTest: 꺼진 서버에서 탈퇴해도 명령을 보내지 않는다 (보낼 곳이 없어 보냈다면 로그만 남는다)
	assert.Equal(t, 204, a.do("DELETE", "/users/me", "", h...).Code)
}

func TestHostingAppList(t *testing.T) {
	e := newHostingEnv(t)
	e.putApp("shop")
	e.fake.Put("apps/recklehs/stolen.json", hostingApp("stolen", 999, false, "0123456789abcdef"))
	e.fake.Put("apps/recklehs/next.json", strings.Replace(hostingApp("next", githubID, false, "x"), `"version": 1`, `"version": 2`, 1))
	e.fake.Put("apps/recklehs/broken.json", "{")
	e.fake.Put("apps/_suspended/recklehs/shop.json", `{ "version": 1, "team": "recklehs", "app": "shop", "code": "admin", "at": "2026-11-17T03:00:00Z" }`)
	e.fake.Put("apps/_skipped/recklehs.json", `{ "version": 1, "sender": { "id": 127021195, "login": "Recklehs" }, "repo": { "id": 1, "fullName": "Recklehs/fourth" }, "reason": "app_limit", "at": "2026-11-10T02:00:00Z" }`)
	e.putRepos(true, "Recklehs/shop")

	st, body := e.json("GET", "/hosting/apps", "", e.gh)
	require.Equal(t, 200, st, body)
	assert.Equal(t, "Recklehs", body["githubLogin"])
	assert.Equal(t, "recklehs", body["team"])
	assert.Equal(t, "2026-12-12", body["closesOn"])
	assert.EqualValues(t, 3, body["appLimit"])
	assert.Equal(t, "https://github.com/apps/kukie-hosting-test/installations/new", body["installUrl"])
	assert.Equal(t, true, body["joined"], "레포 목록의 allowed")
	apps := body["apps"].([]any)
	require.Len(t, apps, 1, "남의 앱·모르는 버전·깨진 파일은 뺀다")
	app := apps[0].(map[string]any)
	assert.Equal(t, "shop", app["app"])
	assert.Equal(t, "Recklehs/shop", app["repository"])
	assert.Equal(t, "2026-11-10T01:19:36Z", app["latest"].(map[string]any)["at"])
	assert.Equal(t, map[string]any{"code": "admin", "at": "2026-11-17T03:00:00Z"}, app["suspended"])
	assert.Nil(t, app["owner"])
	assert.Equal(t, "Recklehs/fourth", body["skippedPush"].(map[string]any)["repository"])
	assert.Equal(t, map[string]any{"allowed": true, "repositories": []any{map[string]any{"id": float64(1), "fullName": "Recklehs/shop", "private": true}}}, body["installation"])

	// 그 뒤에 같은 레포가 배포됐으면 지난 push 는 알리지 않는다
	e.fake.Put("apps/_skipped/recklehs.json", `{ "version": 1, "sender": { "id": 127021195 }, "repo": { "fullName": "recklehs/SHOP" }, "reason": "app_limit", "at": "2026-11-10T01:00:00Z" }`)
	_, body = e.json("GET", "/hosting/apps", "", e.gh)
	assert.Nil(t, body["skippedPush"])
	// 레포를 이미 다른 앱이 써서 거절한 것은 가리지 않는다
	e.fake.Put("apps/_skipped/recklehs.json", `{ "version": 1, "sender": { "id": 127021195 }, "repo": { "fullName": "Recklehs/shop" }, "reason": "repository_in_use", "at": "2026-11-10T01:00:00Z" }`)
	_, body = e.json("GET", "/hosting/apps", "", e.gh)
	assert.Equal(t, "repository_in_use", body["skippedPush"].(map[string]any)["reason"])

	// GitHub 를 연결하지 않은 회원은 Kukie 계정의 앱만 본다
	memberID, member := e.user(t, "회원", "member@example.com")
	k := hosting.Kukie(memberID)
	e.fake.Put("apps/"+k.Team()+"/notes.json", strings.ReplaceAll(hostingApp("notes", k.ID, true, hostingUpload), "recklehs", k.Team()))
	_, body = e.json("GET", "/hosting/apps", "", member)
	assert.Nil(t, body["githubLogin"])
	assert.Equal(t, k.Team(), body["team"])
	assert.Equal(t, false, body["joined"])
	assert.Nil(t, body["installation"])
	require.Len(t, body["apps"], 1)
	assert.Equal(t, true, body["apps"].([]any)[0].(map[string]any)["uploaded"])

	// 상태 버킷을 읽지 못하면 잠시 뒤 다시 시도하라고 한다
	e.fake.Do(func(f *testsupport.FakeHostingAWS) { f.FailS3 = true })
	st, code := e.errCode("GET", "/hosting/apps", "", e.gh)
	assert.Equal(t, [2]any{502, "HOSTING_UNAVAILABLE"}, [2]any{st, code})
	e.fake.Do(func(f *testsupport.FakeHostingAWS) { f.FailS3 = false })
	st, code = e.errCode("GET", "/hosting/apps", "", nil)
	assert.Equal(t, [2]any{401, "UNAUTHORIZED"}, [2]any{st, code})
}

func TestHostingCommands(t *testing.T) {
	e := newHostingEnv(t)
	e.putApp("shop")
	e.putUploadApp("notes", hostingUpload)
	e.putUploadApp("old", "0123456789abcdef")
	e.fake.Put("apps/recklehs/stolen.json", hostingApp("stolen", 999, false, "x"))
	e.putApp("frozen")
	e.fake.Put("apps/_suspended/recklehs/frozen.json", `{ "version": 1, "team": "recklehs", "app": "frozen", "code": "admin", "at": "2026-11-17T03:00:00Z" }`)
	e.fake.Put("uploads/recklehs/notes/"+hostingUpload+".tar.gz", "gz")

	// 배포 시작: App 설치 전, 허용하지 않은 레포, 쓸 수 없는 계정
	st, code := e.errCode("POST", "/hosting/apps", `{"repository":"Recklehs/shop"}`, e.gh)
	assert.Equal(t, [2]any{404, "HOSTING_REPOSITORY_NOT_FOUND"}, [2]any{st, code})
	e.putRepos(false, "Recklehs/shop")
	st, code = e.errCode("POST", "/hosting/apps", `{"repository":"Recklehs/shop"}`, e.gh)
	assert.Equal(t, [2]any{403, "HOSTING_NOT_ALLOWED"}, [2]any{st, code})
	e.putRepos(true, "Recklehs/shop", "Recklehs/shop-frontend")
	st, code = e.errCode("POST", "/hosting/apps", `{"repository":"Recklehs/nope"}`, e.gh)
	assert.Equal(t, [2]any{404, "HOSTING_REPOSITORY_NOT_FOUND"}, [2]any{st, code})
	st, body := e.json("POST", "/hosting/apps", `{"repository":"  "}`, e.gh)
	assert.Equal(t, 400, st)
	assert.Equal(t, "must not be blank", body["message"])

	// 명령을 보내지 못했으면 곧바로 다시 보낼 수 있다
	e.fake.Do(func(f *testsupport.FakeHostingAWS) { f.FailSQS = true })
	st, code = e.errCode("POST", "/hosting/apps", `{"repository":"recklehs/SHOP"}`, e.gh)
	assert.Equal(t, [2]any{502, "HOSTING_UNAVAILABLE"}, [2]any{st, code})
	e.fake.Do(func(f *testsupport.FakeHostingAWS) { f.FailSQS = false })
	st, body = e.json("POST", "/hosting/apps", `{"repository":"recklehs/SHOP"}`, e.gh)
	require.Equal(t, 202, st, body)
	msgs := e.fake.TakeMessages()
	require.Len(t, msgs, 1)
	assert.Equal(t, body["commandId"], msgs[0]["commandId"])
	assert.Equal(t, "deploy", msgs[0]["type"])
	assert.Equal(t, map[string]any{"id": nil, "fullName": "Recklehs/shop"}, msgs[0]["repo"], "목록의 이름으로 보낸다")
	assert.NotContains(t, msgs[0], "app")
	// 배포 시작은 계정마다 곧바로 다시 보낼 수 없다
	st, code = e.errCode("POST", "/hosting/apps", `{"repository":"Recklehs/shop-frontend"}`, e.gh)
	assert.Equal(t, [2]any{429, "HOSTING_COMMAND_TOO_SOON"}, [2]any{st, code})

	// 삭제·재배포
	for _, c := range []struct {
		method, path, code string
		status             int
	}{
		{"DELETE", "/hosting/apps/stolen", "HOSTING_APP_NOT_FOUND", 404},
		{"DELETE", "/hosting/apps/Bad_Name", "HOSTING_APP_NOT_FOUND", 404},
		{"DELETE", "/hosting/apps/frozen", "HOSTING_APP_SUSPENDED", 409},
		{"POST", "/hosting/apps/frozen/redeploy", "HOSTING_APP_SUSPENDED", 409},
		{"POST", "/hosting/apps/old/redeploy", "HOSTING_UPLOAD_MISSING", 409},
	} {
		st, code := e.errCode(c.method, c.path, "", e.gh)
		assert.Equal(t, [2]any{c.status, c.code}, [2]any{st, code}, c.path)
	}
	assert.Equal(t, 202, e.do("DELETE", "/hosting/apps/shop", "", e.gh...).Code)
	st, code = e.errCode("DELETE", "/hosting/apps/shop", "", e.gh)
	assert.Equal(t, [2]any{429, "HOSTING_COMMAND_TOO_SOON"}, [2]any{st, code}, "같은 앱에 같은 명령")
	assert.Equal(t, 202, e.do("POST", "/hosting/apps/shop/redeploy", "", e.gh...).Code)
	assert.Equal(t, 202, e.do("POST", "/hosting/apps/notes/redeploy", "", e.gh...).Code)
	assert.Equal(t, 202, e.do("DELETE", "/hosting/apps/notes", "", e.gh...).Code)
	msgs = e.fake.TakeMessages()
	require.Len(t, msgs, 4)
	assert.Equal(t, "delete", msgs[0]["type"])
	assert.Equal(t, hostingGen, msgs[0]["generation"])
	assert.Equal(t, "redeploy", msgs[1]["type"])
	assert.Equal(t, "upload", msgs[2]["type"], "업로드 앱의 재배포는 마지막 업로드를 다시 보낸다")
	assert.Equal(t, map[string]any{"key": "uploads/recklehs/notes/" + hostingUpload + ".tar.gz", "sha": hostingUpload}, msgs[2]["source"])
	assert.Equal(t, true, msgs[2]["redeploy"])
	assert.NotContains(t, msgs[2], "generation")
	assert.NotContains(t, msgs[3], "repo", "업로드 앱의 삭제 명령에는 레포가 없다")
	// 하루가 지나 업로드가 지워졌으면 다시 올리게 한다
	e.fake.Delete("uploads/recklehs/notes/" + hostingUpload + ".tar.gz")
	e.fake.Do(func(f *testsupport.FakeHostingAWS) {})
	_, body = e.json("POST", "/hosting/apps/notes/redeploy", "", e.gh)
	assert.Equal(t, "HOSTING_UPLOAD_MISSING", body["code"])
	assert.Contains(t, body["message"], "하루만 보관")

	// 연결
	for _, c := range []struct {
		app, repo, code string
		status          int
	}{
		{"shop", "Recklehs/shop-frontend", "HOSTING_APP_SOURCE_MISMATCH", 409},
		{"notes", "recklehs/shop", "HOSTING_REPOSITORY_IN_USE", 409},
		{"notes", "Recklehs/other", "HOSTING_REPOSITORY_NOT_FOUND", 404},
		{"stolen", "Recklehs/shop-frontend", "HOSTING_APP_NOT_FOUND", 404},
	} {
		st, code := e.errCode("POST", "/hosting/apps/"+c.app+"/connect", `{"repository":"`+c.repo+`"}`, e.gh)
		assert.Equal(t, [2]any{c.status, c.code}, [2]any{st, code}, c.app+" "+c.repo)
	}
	assert.Equal(t, 202, e.do("POST", "/hosting/apps/notes/connect", `{"repository":"Recklehs/shop-frontend"}`, e.gh...).Code)
	st, code = e.errCode("POST", "/hosting/apps/notes/connect", `{"repository":"Recklehs/shop-frontend"}`, e.gh)
	assert.Equal(t, [2]any{429, "HOSTING_COMMAND_TOO_SOON"}, [2]any{st, code})
	msgs = e.fake.TakeMessages()
	require.Len(t, msgs, 1)
	assert.Equal(t, "connect", msgs[0]["type"])
	assert.Equal(t, "Recklehs", msgs[0]["owner"].(map[string]any)["login"])
	assert.Equal(t, hostingGen, msgs[0]["generation"])
}

func TestHostingJoin(t *testing.T) {
	e := newHostingEnv(t)
	st, code := e.errCode("POST", "/hosting/membership", `{"agreed":false}`, e.gh)
	assert.Equal(t, [2]any{400, "HOSTING_NOTICE_NOT_AGREED"}, [2]any{st, code})
	st, code = e.errCode("POST", "/hosting/membership", `{}`, e.gh)
	assert.Equal(t, [2]any{400, "BAD_REQUEST"}, [2]any{st, code}, "빠진 Boolean 은 본문을 읽지 못한 것")

	// 연결한 뒤 GitHub 계정 이름을 바꿨으면 신청할 수 없다. 거절돼도 대기 시간은 그대로다
	e.login = "renamed"
	st, code = e.errCode("POST", "/hosting/membership", `{"agreed":true}`, e.gh)
	assert.Equal(t, [2]any{409, "HOSTING_GITHUB_LOGIN_CHANGED"}, [2]any{st, code})
	st, code = e.errCode("POST", "/hosting/membership", `{"agreed":true}`, e.gh)
	assert.Equal(t, [2]any{429, "HOSTING_COMMAND_TOO_SOON"}, [2]any{st, code})
	require.NoError(t, e.rdb.Client.FlushDB(t.Context()).Err())
	// GitHub 이 답하지 않으면 신청할 수 없다
	e.login = ""
	st, code = e.errCode("POST", "/hosting/membership", `{"agreed":true}`, e.gh)
	assert.Equal(t, [2]any{502, "HOSTING_UNAVAILABLE"}, [2]any{st, code})
	require.NoError(t, e.rdb.Client.FlushDB(t.Context()).Err())
	e.login = "recklehs"
	assert.Equal(t, 202, e.do("POST", "/hosting/membership", `{"agreed":true}`, e.gh...).Code)
	msgs := e.fake.TakeMessages()
	require.Len(t, msgs, 1)
	assert.Equal(t, "join", msgs[0]["type"])
	assert.Equal(t, "recklehs", msgs[0]["team"])
	assert.NotContains(t, msgs[0], "app")

	// GitHub 계정을 연결하지 않은 회원은 Kukie 계정으로 신청한다 (GitHub 에 묻지 않는다)
	memberID, member := e.user(t, "회원", "member@example.com")
	e.login = ""
	assert.Equal(t, 202, e.do("POST", "/hosting/membership", `{"agreed":true}`, member...).Code)
	msgs = e.fake.TakeMessages()
	require.Len(t, msgs, 1)
	assert.Equal(t, hosting.Kukie(memberID).Team(), msgs[0]["team"])

	// 운영자가 넣어 준 계정은 신청하지 않아도 가입된 계정이다 (ids 가 있으면 id 로만)
	e.fake.Put("apps/_allowed.json", `{ "version": 1, "ids": [127021195], "logins": ["someone"] }`)
	_, body := e.json("GET", "/hosting/apps", "", e.gh)
	assert.Equal(t, true, body["joined"])
	e.fake.Put("apps/_allowed.json", `{ "version": 1, "ids": [1], "logins": ["recklehs"] }`)
	_, body = e.json("GET", "/hosting/apps", "", e.gh)
	assert.Equal(t, false, body["joined"])
	e.fake.Put("apps/_allowed.json", `{ "version": 1, "logins": ["RECKLEHS"] }`)
	_, body = e.json("GET", "/hosting/apps", "", e.gh)
	assert.Equal(t, true, body["joined"], "옛 배포기의 계정명 목록")
	// 다른 계정의 회원 파일로는 가입된 계정이 되지 않는다
	e.fake.Delete("apps/_allowed.json")
	e.fake.Put("apps/_members/127021195.json", `{ "version": 1, "owner": { "id": 999 } }`)
	_, body = e.json("GET", "/hosting/apps", "", e.gh)
	assert.Equal(t, false, body["joined"])
	e.fake.Put("apps/_members/127021195.json", `{ "version": 1, "owner": { "id": 127021195 } }`)
	_, body = e.json("GET", "/hosting/apps", "", e.gh)
	assert.Equal(t, true, body["joined"])
}

func TestHostingData(t *testing.T) {
	e := newHostingEnv(t)
	e.putApp("shop")
	e.fake.Put("apps/recklehs/stolen.json", hostingApp("stolen", 999, false, "x"))
	prefix := "deployments/recklehs/shop/" + hostingGen + "/"
	dep := func(id, phase string) string {
		return `{"version": 1, "deploymentId": "` + id + `", "phase": "` + phase + `", "trigger": "push", "commit": { "sha": "0123456789abcdef" },
 "config": { "port": 3000, "size": "S", "source": "default" }, "imageReused": false, "hasLog": true, "failure": null,
 "startedAt": "2026-11-10T01:17:44Z", "updatedAt": "2026-11-10T01:17:51Z"}`
	}
	for i := range 22 {
		id := "20261110T0" + strconv.Itoa(10+i) + "000Z-0123456"
		e.fake.Put(prefix+id+".json", dep(id, "succeeded"))
	}
	e.fake.Put(prefix+hostingDeploy+".log", "빌드 로그\n")

	// 빌드 로그
	rec := e.do("GET", "/hosting/apps/shop/deployments/"+hostingDeploy+"/log", "", e.gh...)
	require.Equal(t, 200, rec.Code)
	assert.Equal(t, "text/plain;charset=UTF-8", rec.Header().Get("Content-Type"))
	assert.Equal(t, "빌드 로그\n", rec.Body.String())
	for _, p := range []string{"/hosting/apps/shop/deployments/20261110T011744Z-7777777/log", "/hosting/apps/shop/deployments/x/log",
		"/hosting/apps/stolen/deployments/" + hostingDeploy + "/log"} {
		st, code := e.errCode("GET", p, "", e.gh)
		assert.Contains(t, []string{"HOSTING_LOG_NOT_FOUND", "HOSTING_APP_NOT_FOUND"}, code, p)
		assert.Equal(t, 404, st, p)
	}

	// 실행 상태와 앱 기록 (배포 이력 전부)
	e.fake.Put("apps/_runtime/recklehs/shop.json", `{ "version": 1, "team": "recklehs", "app": "shop", "state": "sleeping", "replicas": 0, "ready": 0, "restarts": 0, "since": "2026-11-10T02:05:00Z" }`)
	rec = e.do("GET", "/hosting/apps/shop/record", "", e.gh...)
	require.Equal(t, 200, rec.Code, rec.Body.String())
	assert.Equal(t, `attachment; filename="kukie-app-shop.json"`, rec.Header().Get("Content-Disposition"))
	record := decode[map[string]any](t, rec)
	assert.Len(t, record["deployments"], 22)
	assert.Equal(t, "sleeping", record["runtime"].(map[string]any)["state"])
	assert.Nil(t, record["runtime"].(map[string]any)["lastExit"])
	st, code := e.errCode("GET", "/hosting/apps/stolen/record", "", e.gh)
	assert.Equal(t, [2]any{404, "HOSTING_APP_NOT_FOUND"}, [2]any{st, code})

	// 실행 로그: 기간 안의 줄만, 다시 읽은 줄은 한 번만, 지우고 다시 만든 앱의 전 세대 줄은 빼고
	logs := "deployments/recklehs/shop/_logs/"
	e.fake.Put(logs+"20261031T235900Z.log", "2026-10-31T23:58:00Z 옛 앱\n")
	e.fake.Put(logs+"20261110T020100Z.log", "2026-11-10T01:59:58Z before\n[web-1] 2026-11-10T02:00:01Z hello\n안내\n[web-1] 2026-11-10T02:00:30Z 두 번째\n")
	e.fake.Put(logs+"20261110T020200Z.log", "[web-1] 2026-11-10T02:00:30Z 두 번째\r\n2026-11-10T02:01:10Z later\n")
	rec = e.do("GET", "/hosting/apps/shop/logs?from=2026-11-10T02:00:00Z&to=2026-11-10T02:02:00Z", "", e.gh...)
	require.Equal(t, 200, rec.Code, rec.Body.String())
	assert.Equal(t, "[web-1] 2026-11-10T02:00:01Z hello\n안내\n[web-1] 2026-11-10T02:00:30Z 두 번째\n2026-11-10T02:01:10Z later\n", rec.Body.String())
	rec = e.do("GET", "/hosting/apps/shop/logs?from=2026-10-31T00:00:00Z&to=2026-11-01T04:00:00Z", "", e.gh...)
	assert.Empty(t, rec.Body.String(), "지금 세대 전 로그는 주지 않는다")
	for _, q := range []string{"from=2026-11-10T03:00:00Z&to=2026-11-10T02:00:00Z", "from=2026-09-01T00:00:00Z&to=2026-11-10T02:00:00Z"} {
		st, code := e.errCode("GET", "/hosting/apps/shop/logs?"+q, "", e.gh)
		assert.Equal(t, [2]any{400, "HOSTING_INVALID_LOG_RANGE"}, [2]any{st, code}, q)
	}
	st, code = e.errCode("GET", "/hosting/apps/shop/logs?from=yesterday", "", e.gh)
	assert.Equal(t, [2]any{400, "BAD_REQUEST"}, [2]any{st, code})

	// 팀 DB 내보내기
	e.fake.Put("deployments/recklehs/_db/20261110T000000Z-0a1b2c3d.json", `{ "version": 1, "exportId": "20261110T000000Z-0a1b2c3d", "owner": { "id": 127021195 }, "phase": "succeeded", "bytes": 10, "startedAt": "2026-11-10T00:00:00Z", "updatedAt": "2026-11-10T00:01:00Z" }`)
	e.fake.Put("deployments/recklehs/_db/20261111T000000Z-0a1b2c3e.json", `{ "version": 1, "exportId": "20261111T000000Z-0a1b2c3e", "owner": { "id": 127021195 }, "phase": "running", "startedAt": "2026-11-11T00:00:00Z", "updatedAt": "2026-11-11T00:01:00Z" }`)
	e.fake.Put("deployments/recklehs/_db/20261112T000000Z-0a1b2c3f.json", `{ "version": 1, "exportId": "20261112T000000Z-0a1b2c3f", "owner": { "id": 999 }, "phase": "succeeded", "startedAt": "2026-11-12T00:00:00Z", "updatedAt": "2026-11-12T00:01:00Z" }`)
	_, body := e.json("GET", "/hosting/db/exports", "", e.gh)
	exports := body["exports"].([]any)
	require.Len(t, exports, 2, "남의 것은 뺀다")
	stale := exports[0].(map[string]any)
	assert.Equal(t, "failed", stale["phase"])
	assert.Equal(t, map[string]any{"code": "stale", "message": "the deployer did not finish this export"}, stale["failure"])
	assert.Nil(t, stale["downloadUrl"])
	done := exports[1].(map[string]any)
	assert.Contains(t, done["downloadUrl"], "/kukie-hosting-state/deployments/recklehs/_db/20261110T000000Z-0a1b2c3d.sql.gz?")
	st, code = e.errCode("POST", "/hosting/db/exports", "", e.gh)
	assert.Equal(t, [2]any{403, "HOSTING_NOT_ALLOWED"}, [2]any{st, code}, "사용 신청을 하지 않은 계정")
	e.putRepos(true)
	assert.Equal(t, 202, e.do("POST", "/hosting/db/exports", "", e.gh...).Code)
	st, code = e.errCode("POST", "/hosting/db/exports", "", e.gh)
	assert.Equal(t, [2]any{429, "HOSTING_COMMAND_TOO_SOON"}, [2]any{st, code})
	msgs := e.fake.TakeMessages()
	require.Len(t, msgs, 1)
	assert.Equal(t, "db_export", msgs[0]["type"])
	assert.Regexp(t, `^\d{8}T\d{6}Z-[0-9a-f]{8}$`, msgs[0]["commandId"])
	ttl, err := e.rdb.Client.TTL(t.Context(), "hosting:command:recklehs:_new:db_export").Result()
	require.NoError(t, err)
	assert.Greater(t, ttl, 9*time.Minute, "10분 동안 다시 보내지 않는다")
}

func TestHostingHistory(t *testing.T) {
	e := newHostingEnv(t)
	e.putApp("shop")
	dep := func(id, owner string) string {
		return `{"version": 1, "deploymentId": "` + id + `", "phase": "succeeded", "trigger": "push", "commit": { "sha": "0123456789abcdef" },
 "config": { "port": 3000, "size": "S", "source": "default" }, "imageReused": false, "hasLog": true, "startedAt": "` +
			id[0:4] + "-" + id[4:6] + "-" + id[6:8] + `T00:00:00Z", "updatedAt": "2026-11-10T01:17:51Z"` + owner + `}`
	}
	mine := `, "owner": { "id": 127021195 }, "repo": { "fullName": "Recklehs/gone" }`
	e.fake.Put("deployments/recklehs/gone/20261020T000000Z/20261020T000000Z-abcdef0.json", dep("20261020T000000Z-abcdef0", mine))
	e.fake.Put("deployments/recklehs/gone/20261020T000000Z/20261020T000000Z-abcdef0.log", "gone build\n")
	e.fake.Put("deployments/recklehs/shop/20261021T000000Z/20261021T000000Z-abcdef1.json", dep("20261021T000000Z-abcdef1", mine))
	e.fake.Put("deployments/recklehs/shop/"+hostingGen+"/"+hostingDeploy+".json", dep(hostingDeploy, mine))
	e.fake.Put("deployments/recklehs/other/20261022T000000Z/20261022T000000Z-abcdef2.json", dep("20261022T000000Z-abcdef2", `, "owner": { "id": 999 }`))
	e.fake.Put("deployments/recklehs/other/20261022T000000Z/20261022T000000Z-abcdef2.log", "남의 로그\n")
	e.fake.Put("deployments/recklehs/old/20261023T000000Z/20261023T000000Z-abcdef3.json", dep("20261023T000000Z-abcdef3", ""))

	_, body := e.json("GET", "/hosting/history", "", e.gh)
	apps := body["apps"].([]any)
	require.Len(t, apps, 2, "지금 세대·남의 기록·주인이 적히지 않은 옛 기록(GitHub 팀)은 뺀다")
	assert.Equal(t, "shop", apps[0].(map[string]any)["app"], "최근 배포순")
	assert.Equal(t, "20261021T000000Z", apps[0].(map[string]any)["generation"])
	assert.Equal(t, "Recklehs/gone", apps[1].(map[string]any)["repository"])
	assert.Equal(t, false, apps[1].(map[string]any)["uploaded"])

	rec := e.do("GET", "/hosting/history/gone/20261020T000000Z/deployments/20261020T000000Z-abcdef0/log", "", e.gh...)
	assert.Equal(t, "gone build\n", rec.Body.String())
	st, code := e.errCode("GET", "/hosting/history/other/20261022T000000Z/deployments/20261022T000000Z-abcdef2/log", "", e.gh)
	assert.Equal(t, [2]any{404, "HOSTING_LOG_NOT_FOUND"}, [2]any{st, code})

	// Kukie 계정 팀은 주인이 적히지 않은 옛 기록도 준다
	memberID, member := e.user(t, "회원", "member@example.com")
	team := hosting.Kukie(memberID).Team()
	e.fake.Put("deployments/"+team+"/memo/20261023T000000Z/20261023T000000Z-abcdef3.json", dep("20261023T000000Z-abcdef3", ""))
	_, body = e.json("GET", "/hosting/history", "", member)
	assert.Len(t, body["apps"], 1)
}

func TestHostingAgentLogin(t *testing.T) {
	e := newHostingEnv(t)
	form := func(body string) *httptest.ResponseRecorder {
		return e.do("POST", "/hosting/agent/token", body, "Content-Type", "application/x-www-form-urlencoded")
	}
	start := func() map[string]any {
		rec := e.do("POST", "/hosting/agent/login", "")
		require.Equal(t, 200, rec.Code, rec.Body.String())
		assert.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
		return decode[map[string]any](t, rec)
	}
	login := start()
	assert.Regexp(t, `^[A-HJ-NP-Z2-9]{4}-[A-HJ-NP-Z2-9]{4}$`, login["code"])
	assert.Equal(t, "http://localhost:5173/?go=agent&code="+login["code"].(string), login["loginUrl"])
	assert.EqualValues(t, 600, login["expiresIn"])
	code, poll := login["code"].(string), login["pollToken"].(string)

	// 허용 전에는 기다렸다가 아직이라고 답하고, 모르는 값은 만료로 답한다
	rec := form("pollToken=" + poll)
	assert.Equal(t, 202, rec.Code)
	assert.JSONEq(t, `{"status":"pending"}`, rec.Body.String())
	assert.Equal(t, 410, form("pollToken=nope").Code)
	assert.Equal(t, 400, form("other=1").Code)

	// 허용 화면은 코드로 요청 시각을 보여 준다 (대소문자·하이픈 무시)
	_, body := e.json("GET", "/hosting/agent/login/"+strings.ToLower(strings.ReplaceAll(code, "-", "")), "", e.gh)
	assert.Equal(t, code, body["code"])
	assert.NotEmpty(t, body["requestedAt"])

	// 허용 목록 밖 계정은 허용할 수 없고 에이전트도 그렇게 안다
	st, c := e.errCode("POST", "/hosting/agent/login/"+code+"/approve", "", e.gh)
	assert.Equal(t, [2]any{403, "HOSTING_NOT_ALLOWED"}, [2]any{st, c})
	assert.Equal(t, 403, form("pollToken="+poll).Code)
	st, c = e.errCode("POST", "/hosting/agent/login/"+code+"/approve", "", e.gh)
	assert.Equal(t, [2]any{410, "HOSTING_AGENT_EXPIRED"}, [2]any{st, c}, "처리한 요청")

	// 허용하면 에이전트는 키를 한 번 받는다. 기다리는 중에 허용돼도 그 요청이 받는다
	e.putRepos(true)
	login = start()
	code, poll = login["code"].(string), login["pollToken"].(string)
	done := make(chan *httptest.ResponseRecorder)
	go func() { done <- form("pollToken=" + poll) }()
	time.Sleep(300 * time.Millisecond)
	require.Equal(t, 204, e.do("POST", "/hosting/agent/login/"+code+"/approve", "", e.gh...).Code)
	rec = <-done
	require.Equal(t, 200, rec.Code, rec.Body.String())
	assert.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
	assert.Regexp(t, `^Authorization: Bearer hk_[A-Za-z0-9_-]{43}\n$`, rec.Body.String())
	key := strings.TrimSpace(strings.TrimPrefix(rec.Body.String(), "Authorization: Bearer "))
	assert.Equal(t, 410, form("pollToken="+poll).Code, "한 번만")

	// 에이전트 키로는 다른 호스팅 API 도 키 목록도 부를 수 없다
	for _, p := range []string{"/hosting/apps", "/hosting/agent-keys", "/hosting/agent/login/" + code} {
		st, c := e.errCode("GET", p, "", []string{"Authorization", "Bearer " + key})
		assert.Equal(t, [2]any{401, "INVALID_TOKEN"}, [2]any{st, c}, p)
	}
	keys := decode[[]map[string]any](t, e.do("GET", "/hosting/agent-keys", "", e.gh...))
	require.Len(t, keys, 1)
	_, other := e.user(t, "남", "other@example.com")
	assert.Equal(t, 204, e.do("DELETE", "/hosting/agent-keys/"+keys[0]["id"].(string), "", other...).Code, "남의 키도 같은 답")
	assert.Len(t, decode[[]map[string]any](t, e.do("GET", "/hosting/agent-keys", "", e.gh...)), 1)
	assert.Equal(t, 204, e.do("DELETE", "/hosting/agent-keys/"+keys[0]["id"].(string), "", e.gh...).Code)
	assert.Empty(t, decode[[]map[string]any](t, e.do("GET", "/hosting/agent-keys", "", e.gh...)))

	// 거부하면 에이전트는 거부됐다는 답을 받는다
	login = start()
	require.Equal(t, 204, e.do("POST", "/hosting/agent/login/"+login["code"].(string)+"/deny", "", e.gh...).Code)
	rec = form("pollToken=" + login["pollToken"].(string))
	assert.Equal(t, 403, rec.Code)
	assert.Contains(t, rec.Body.String(), "HOSTING_AGENT_DENIED")

	// 코드 조회는 회원마다 1분에 20번까지다
	for range 17 {
		e.do("GET", "/hosting/agent/login/AAAA-AAAA", "", e.gh...)
	}
	st, c = e.errCode("GET", "/hosting/agent/login/AAAA-AAAA", "", e.gh)
	assert.Equal(t, [2]any{429, "HOSTING_TOO_MANY_REQUESTS"}, [2]any{st, c})
}

func TestHostingKeysPerUser(t *testing.T) {
	e := newHostingEnv(t)
	// 회원마다 키는 10개까지이고 가장 오래 쓰지 않은 키부터 지운다
	var first string
	for i := range 11 {
		key, err := e.Hosting.Keys().Issue(t.Context(), e.ghID)
		require.NoError(t, err)
		if i == 0 {
			first = key
			_, err = e.pool.Exec(t.Context(), `update tbl_hosting_agent_key set last_used_at = last_used_at - interval '1 hour'`)
			require.NoError(t, err)
		}
	}
	var n int
	require.NoError(t, e.pool.QueryRow(t.Context(), `select count(*) from tbl_hosting_agent_key where user_id = $1`, e.ghID).Scan(&n))
	assert.Equal(t, 10, n)
	_, ok, err := e.Hosting.Keys().UserIDOf(t.Context(), first)
	require.NoError(t, err)
	assert.False(t, ok, "가장 오래 쓰지 않은 키")
}

func TestWithdrawHosting(t *testing.T) {
	e := newHostingEnv(t)
	memberID, member := e.user(t, "회원", "member@example.com")
	k := hosting.Kukie(memberID)
	e.fake.Put("apps/"+k.Team()+"/memo.json", strings.ReplaceAll(hostingApp("memo", k.ID, true, hostingUpload), "recklehs", k.Team()))
	e.fake.Put("apps/"+k.Team()+"/other.json", strings.ReplaceAll(hostingApp("other", 999, true, hostingUpload), "recklehs", k.Team()))
	require.Equal(t, 204, e.do("DELETE", "/users/me", "", member...).Code)
	msgs := e.fake.TakeMessages()
	require.Len(t, msgs, 1, "회원의 앱만")
	assert.Equal(t, "delete", msgs[0]["type"])
	assert.Equal(t, "memo", msgs[0]["app"])

	// GitHub 를 연결한 회원은 탈퇴 전 GitHub 계정의 앱을 지운다
	e.putApp("shop")
	require.Equal(t, 204, e.do("DELETE", "/users/me", "", e.gh...).Code)
	msgs = e.fake.TakeMessages()
	require.Len(t, msgs, 1)
	assert.Equal(t, "recklehs", msgs[0]["team"])
}
