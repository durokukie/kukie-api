package app

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/durokukie/kukie-api/internal/testsupport"
)

// Kotlin HostingAgentDeployIntegrationTest·HostingAgentKeyIntegrationTest·HostingIntegrationTest(AI 분석·앱 상세) 의 경우를 옮겼다.
// AI 는 가짜 오픈소스 모델(testsupport.FakeLLM)이다.

type deployEnv struct {
	*hostingEnv
	llm   *testsupport.FakeLLM
	agent []string
}

func newDeployEnv(t *testing.T) *deployEnv {
	llm := testsupport.StartFakeLLM(`{"cause": "포트를 듣지 않음", "fixes": ["PORT 를 읽게"]}`)
	t.Cleanup(llm.Close)
	e := newHostingEnv(t, map[string]string{"OSS_LLM_BASE_URL": llm.URL + "/v1", "OSS_LLM_MODEL": "m", "HOSTING_AGENTDEPLOYWAIT": "1s"})
	e.fake.Put("apps/_allowed.json", `{ "version": 1, "ids": [127021195] }`)
	tok, err := e.tokens.HostingAgent(e.ghID)
	require.NoError(t, err)
	return &deployEnv{hostingEnv: e, llm: llm, agent: []string{"Authorization", "Bearer " + tok}}
}

func (e *deployEnv) create(name string, bytes int64) (int, map[string]any) {
	e.t.Helper()
	rec := e.do("POST", "/hosting/agent/deploys", "name="+url.QueryEscape(name)+"&bytes="+strconv.FormatInt(bytes, 10),
		append([]string{"Content-Type", "application/x-www-form-urlencoded"}, e.agent...)...)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

// uploaded 는 배포를 만들고 받은 주소로 진짜 PUT 해 올린다.
func (e *deployEnv) uploaded(name string) string {
	e.t.Helper()
	st, body := e.create(name, 4)
	require.Equal(e.t, 201, st, body)
	upload := body["upload"].(map[string]any)
	req, err := http.NewRequestWithContext(e.t.Context(), http.MethodPut, upload["url"].(string), strings.NewReader("gzip"))
	require.NoError(e.t, err)
	req.Header.Set("Content-Type", upload["contentType"].(string))
	res, err := http.DefaultClient.Do(req)
	require.NoError(e.t, err)
	_ = res.Body.Close()
	return body["deployId"].(string)
}

func (e *deployEnv) wait(id string) map[string]any {
	e.t.Helper()
	_, body := e.json("GET", "/hosting/agent/deploys/"+id+"/wait?timeout=0", "", e.agent)
	return body
}

func uploadApp(app, commandID, deploymentID, phase, at string) string {
	return `{"version": 1, "owner": { "id": 127021195, "login": "Recklehs" }, "source": { "type": "upload" }, "team": "recklehs", "app": "` + app +
		`", "generation": "` + hostingGen + `", "url": "https://` + app + `--recklehs.apps.dev.durokukie.com", "config": { "port": 3000, "size": "S", "source": "default" },
 "latest": { "deploymentId": "` + deploymentID + `", "commandId": "` + commandID + `", "phase": "` + phase + `", "commit": { "sha": "x" }, "at": "` + at + `" }}`
}

func deployment(id, commandID, phase, failure, build string, updated time.Time) string {
	return `{"version": 1, "deploymentId": "` + id + `", "phase": "` + phase + `", "trigger": "upload", "commandId": "` + commandID + `",
 "commit": { "sha": "` + hostingUpload + `" }, "config": { "port": 3000, "size": "S", "source": "default" }, "build": ` + build + `,
 "imageReused": false, "hasLog": true, "failure": ` + failure + `, "startedAt": "2026-11-10T01:17:44Z", "updatedAt": "` + updated.UTC().Format(time.RFC3339) + `"}`
}

func TestHostingAgentDeployCreate(t *testing.T) {
	e := newDeployEnv(t)
	st, body := e.create("My Shop", 1234)
	assert.Equal(t, 400, st)
	assert.Equal(t, "HOSTING_INVALID_APP_NAME", body["code"])
	assert.True(t, strings.HasSuffix(body["message"].(string), "예: my-shop"))
	st, body = e.create("my-shop", 50*1024*1024+1)
	assert.Equal(t, [2]any{413, "HOSTING_UPLOAD_TOO_LARGE"}, [2]any{st, body["code"]})
	st, body = e.create("my-shop", 0)
	assert.Equal(t, [2]any{400, "must be greater than 0"}, [2]any{st, body["message"]})
	e.putApp("shop")
	st, body = e.create("shop", 10)
	assert.Equal(t, [2]any{409, "HOSTING_APP_SOURCE_MISMATCH"}, [2]any{st, body["code"]})
	assert.Contains(t, body["message"], "레포 Recklehs/shop 에 연결돼")
	e.fake.Put("apps/recklehs/taken.json", hostingApp("taken", 999, true, "x"))
	_, body = e.create("taken", 10)
	assert.Equal(t, "이 이름은 쓸 수 없습니다. 다른 이름으로 배포해 주세요.", body["message"])
	e.putUploadApp("notes", hostingUpload)
	e.putUploadApp("memo", hostingUpload)
	st, body = e.create("fourth", 10)
	assert.Equal(t, [2]any{409, "HOSTING_APP_LIMIT"}, [2]any{st, body["code"]}, "넷째 앱")

	st, body = e.create("notes", 10)
	require.Equal(t, 201, st, body)
	assert.Equal(t, true, body["existing"])
	assert.Equal(t, "2026-11-10T01:19:36Z", body["lastDeployedAt"])
	assert.Regexp(t, `^[0-9a-f]{40}$`, body["deployId"])
	upload := body["upload"].(map[string]any)
	assert.Equal(t, "application/gzip", upload["contentType"])
	assert.EqualValues(t, 600, upload["expiresIn"])
	assert.Contains(t, upload["url"], "/uploads/recklehs/notes/"+body["deployId"].(string)+".tar.gz?")

	// 에이전트 토큰은 다른 호스팅 API 에서 받지 않는다
	st, code := e.errCode("GET", "/hosting/apps", "", e.agent)
	assert.Equal(t, [2]any{401, "INVALID_TOKEN"}, [2]any{st, code})
	// 시작하지 않은 배포는 기다릴 수 없고, 남의 배포는 없는 것과 같다
	_, other := e.user(t, "남", "other@example.com")
	st, code = e.errCode("GET", "/hosting/agent/deploys/"+body["deployId"].(string)+"/wait", "", other)
	assert.Equal(t, [2]any{404, "HOSTING_DEPLOY_NOT_FOUND"}, [2]any{st, code})
	st, code = e.errCode("GET", "/hosting/agent/deploys/"+body["deployId"].(string)+"/wait?timeout=0", "", e.agent)
	assert.Equal(t, [2]any{409, "HOSTING_DEPLOY_NOT_STARTED"}, [2]any{st, code})
}

func TestHostingAgentDeployFlow(t *testing.T) {
	e := newDeployEnv(t)
	id := e.uploaded("my-shop")
	st, code := e.errCode("POST", "/hosting/agent/deploys/"+id+"/start", "", e.agent)
	require.Equal(t, 202, st, code)
	_, body := e.json("POST", "/hosting/agent/deploys/"+id+"/start", "", e.agent)
	msgs := e.fake.TakeMessages()
	require.Len(t, msgs, 1, "명령은 한 번만")
	commandID := msgs[0]["commandId"].(string)
	assert.Equal(t, commandID, body["commandId"])
	assert.Equal(t, "upload", msgs[0]["type"])
	assert.Equal(t, map[string]any{"key": "uploads/recklehs/my-shop/" + id + ".tar.gz", "sha": id}, msgs[0]["source"])

	// 진행 중인 배포가 있으면 새 배포를 만들지 않는다
	st, created := e.create("other", 10)
	assert.Equal(t, [2]any{409, "HOSTING_DEPLOY_IN_PROGRESS"}, [2]any{st, created["code"]})
	assert.Contains(t, created["message"], id)

	queued := e.wait(id)
	assert.Equal(t, [2]any{false, "queued"}, [2]any{queued["done"], queued["status"]})
	assert.NotContains(t, queued, "hint", "NON_NULL")
	now := time.Now().UTC()
	dep := "20261212T000000Z-0123456"
	e.fake.Put("apps/recklehs/my-shop.json", uploadApp("my-shop", commandID, dep, "building", now.Format(time.RFC3339)))
	e.fake.Put("deployments/recklehs/my-shop/"+hostingGen+"/"+dep+".json", deployment(dep, commandID, "building", "null", "null", now))
	assert.Equal(t, "building", e.wait(id)["status"])
	e.fake.Put("deployments/recklehs/my-shop/"+hostingGen+"/"+dep+".json", deployment(dep, commandID, "succeeded", "null",
		`{"method": "auto", "start": "python main.py", "corrected": "python app.py"}`, now))
	done := e.wait(id)
	assert.Equal(t, true, done["done"])
	assert.Equal(t, "https://my-shop--recklehs.apps.dev.durokukie.com", done["url"])
	assert.Contains(t, done["hint"], "'python app.py' 가 가리키는 모듈이 없어 'python main.py' 로 바꿔")
	assert.Equal(t, "GitHub 레포를 연결하면 기본 브랜치에 push 할 때마다 자동으로 배포돼요: http://localhost:5173/?go=hosting", done["next"])
	assert.NotContains(t, done, "failure")

	// 끝났으니 다음 배포를 막지 않는다
	next := e.uploaded("my-shop")
	assert.Equal(t, 202, e.do("POST", "/hosting/agent/deploys/"+next+"/start", "", e.agent...).Code)
	nextCmd := e.fake.TakeMessages()[0]["commandId"].(string)
	// 배포기가 거절했으면 그 이유로 실패를 준다
	e.fake.Put("apps/_skipped/recklehs.json", `{ "version": 1, "sender": { "id": 127021195 }, "commandId": "`+nextCmd+`", "app": "my-shop", "reason": "suspended", "at": "2026-12-12T00:00:00Z" }`)
	refused := e.wait(next)
	assert.Equal(t, map[string]any{"code": "suspended", "message": "the deployer refused the upload"}, refused["failure"])
	assert.Equal(t, "이 앱은 정지돼 있어 배포할 수 없습니다. 다시 시도하지 말고, 사용자에게 Kukie 에 문의하라고 전하세요.", refused["hint"])

	// 올라오지 않았거나 크기가 다르면 시작하지 않는다
	_, c := e.create("small", 99)
	st, code = e.errCode("POST", "/hosting/agent/deploys/"+c["deployId"].(string)+"/start", "", e.agent)
	assert.Equal(t, [2]any{409, "HOSTING_UPLOAD_MISSING"}, [2]any{st, code})
}

func TestHostingAgentDeployFailures(t *testing.T) {
	e := newDeployEnv(t)
	id := e.uploaded("my-shop")
	require.Equal(t, 202, e.do("POST", "/hosting/agent/deploys/"+id+"/start", "", e.agent...).Code)
	commandID := e.fake.TakeMessages()[0]["commandId"].(string)
	now := time.Now().UTC()
	dep := "20261212T000000Z-0123456"
	prefix := "deployments/recklehs/my-shop/" + hostingGen + "/"
	e.fake.Put("apps/recklehs/my-shop.json", uploadApp("my-shop", commandID, dep, "failed", now.Format(time.RFC3339)))
	// 실패하면 까닭과 안내와 로그 끝을 준다
	e.fake.Put(prefix+dep+".json", deployment(dep, commandID, "failed", `{"code": "build_failed", "message": "npm ERR"}`, `{"method": "dockerfile"}`, now))
	e.fake.Put(prefix+dep+".log", strings.Repeat("x", 9000)+"끝")
	failed := e.wait(id)
	assert.Equal(t, "빌드가 실패했습니다. logTail 의 오류를 보고 코드를 고친 뒤 새 배포를 만드세요.", failed["hint"])
	assert.True(t, strings.HasSuffix(failed["logTail"].(string), "끝"))
	// 로그를 받지 못한 빌드 실패는 다시 해 볼 길을 안내한다
	e.fake.Delete(prefix + dep + ".log")
	assert.Contains(t, e.wait(id)["hint"], "로그를 받지 못했습니다")

	// 시작하지 못한 자동 감지 빌드는 AI 가 고른 명령으로 한 번 더 배포한다
	e.fake.Put(prefix+dep+".json", deployment(dep, commandID, "failed", `{"code": "start_failed", "message": "no port"}`,
		`{"method": "auto", "start": "npm start", "files": ["server.js"]}`, now))
	e.llm.SetAnswer(`{"start": "node server.js", "confident": true, "reason": "server.js 가 서버다"}`)
	assert.Contains(t, []any{"retrying"}, e.wait(id)["status"])
	var retry map[string]any
	require.Eventually(t, func() bool {
		_, detail := e.json("GET", "/hosting/apps/my-shop", "", e.gh)
		retry, _ = detail["startRetries"].(map[string]any)[dep].(map[string]any)
		return retry != nil && retry["status"] == "sent"
	}, 10*time.Second, 100*time.Millisecond)
	assert.Equal(t, "node server.js", retry["start"])
	msgs := e.fake.TakeMessages()
	require.Len(t, msgs, 1)
	assert.Equal(t, "node server.js", msgs[0]["start"])
	assert.Equal(t, dep, msgs[0]["retryOf"])
	assert.Equal(t, "retrying", e.wait(id)["status"], "배포기가 받기 전")
	// 배포기가 재시도를 받으면 그 배포를 따라간다
	again := "20261212T000100Z-0abcdef"
	e.fake.Put("apps/recklehs/my-shop.json", uploadApp("my-shop", msgs[0]["commandId"].(string), again, "failed", now.Add(time.Minute).Format(time.RFC3339)))
	e.fake.Put(prefix+again+".json", strings.Replace(deployment(again, msgs[0]["commandId"].(string), "failed", `{"code": "start_failed", "message": "no port"}`,
		`{"method": "auto", "start": "node server.js", "retried": true}`, now), `"imageReused"`, `"retry": {"of": "`+dep+`", "start": "node server.js"}, "imageReused"`, 1))
	last := e.wait(id)
	assert.Equal(t, true, last["done"])
	assert.Contains(t, last["hint"], "알아낸 시작 명령 'npm start' 로 시작하지 못했어요. AI 가 고른 'node server.js' 로 한 번 더 배포했지만 그것도 시작하지 못했어요.")
}

func TestHostingAnalysis(t *testing.T) {
	e := newDeployEnv(t)
	e.putApp("shop")
	prefix := "deployments/recklehs/shop/" + hostingGen + "/"
	now := time.Now().UTC()
	e.fake.Put(prefix+"20261110T011744Z-0123456.json", deployment("20261110T011744Z-0123456", "c", "failed", `{"code": "build_failed", "message": "npm ERR token=abcdefghijklmnop1234"}`, `{"method": "dockerfile"}`, now))
	e.fake.Put(prefix+"20261110T011744Z-0123456.log", "npm ERR")
	e.fake.Put(prefix+"20261110T011744Z-0aaaaaa.json", deployment("20261110T011744Z-0aaaaaa", "c", "failed", `{"code": "suspended", "message": "x"}`, "null", now))

	path := "/hosting/apps/shop/deployments/20261110T011744Z-0123456/analysis"
	_, body := e.json("POST", path, "", e.gh)
	assert.Equal(t, map[string]any{"cause": "포트를 듣지 않음", "fixes": []any{"PORT 를 읽게"}, "cached": false}, body)
	reqs := e.llm.Take()
	require.Len(t, reqs, 1)
	user := reqs[0]["messages"].([]any)[1].(map[string]any)["content"].(string)
	assert.Contains(t, user, "실패 코드: build_failed\n")
	assert.NotContains(t, user, "abcdefghijklmnop1234", "비밀은 가린다")
	_, body = e.json("POST", path, "", e.gh)
	assert.Equal(t, true, body["cached"])
	assert.Empty(t, e.llm.Take(), "같은 배포는 저장한 답")

	for _, c := range []struct{ path, code string }{
		{"/hosting/apps/shop/deployments/20261110T011744Z-0aaaaaa/analysis", "HOSTING_ANALYSIS_NOT_AVAILABLE"},
		{"/hosting/apps/shop/deployments/20261110T011744Z-7777777/analysis", "HOSTING_DEPLOYMENT_NOT_FOUND"},
		{"/hosting/apps/nope/deployments/20261110T011744Z-0123456/analysis", "HOSTING_APP_NOT_FOUND"},
	} {
		_, code := e.errCode("POST", c.path, "", e.gh)
		assert.Equal(t, c.code, code, c.path)
	}
	_, detail := e.json("GET", "/hosting/apps/shop", "", e.gh)
	assert.Equal(t, true, detail["analysisEnabled"])
	assert.Len(t, detail["deployments"], 2)
	assert.Equal(t, map[string]any{}, detail["startRetries"])

	// 분석할 모델이 없는 서버
	plain := newHostingEnv(t)
	plain.putApp("shop")
	st, code := plain.errCode("POST", path, "", plain.gh)
	assert.Equal(t, [2]any{503, "HOSTING_ANALYSIS_DISABLED"}, [2]any{st, code})
}

func TestHostingAgentKeyAuth(t *testing.T) {
	e := newDeployEnv(t)
	key, err := e.Hosting.Keys().Issue(t.Context(), e.ghID)
	require.NoError(t, err)
	h := []string{"Authorization", "Bearer " + key}
	st, code := e.errCode("GET", "/hosting/agent/deploys/"+strings.Repeat("a", 40)+"/wait", "", h)
	assert.Equal(t, [2]any{404, "HOSTING_DEPLOY_NOT_FOUND"}, [2]any{st, code}, "에이전트 키로 에이전트 API 를 부를 수 있다")
	st, code = e.errCode("GET", "/hosting/agent/deploys/x/wait", "", []string{"Authorization", "Bearer hk_unknown"})
	assert.Equal(t, [2]any{401, "INVALID_TOKEN"}, [2]any{st, code})
	// 1분 넘게 지난 사용 시각은 다시 적는다
	_, err = e.pool.Exec(t.Context(), `update tbl_hosting_agent_key set last_used_at = now() - interval '10 minutes'`)
	require.NoError(t, err)
	e.do("GET", "/hosting/agent/deploys/x/wait", "", h...)
	var recent bool
	require.NoError(t, e.pool.QueryRow(t.Context(), `select last_used_at > now() at time zone 'utc' - interval '1 minute' from tbl_hosting_agent_key`).Scan(&recent))
	assert.True(t, recent)
	// 30일 쓰지 않은 키는 401 이고 지워진다
	_, err = e.pool.Exec(t.Context(), `update tbl_hosting_agent_key set last_used_at = last_used_at - interval '31 days'`)
	require.NoError(t, err)
	st, code = e.errCode("GET", "/hosting/agent/deploys/x/wait", "", h)
	assert.Equal(t, [2]any{401, "INVALID_TOKEN"}, [2]any{st, code})
	var n int
	require.NoError(t, e.pool.QueryRow(t.Context(), `select count(*) from tbl_hosting_agent_key`).Scan(&n))
	assert.Zero(t, n)
}
