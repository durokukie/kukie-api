package hosting

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// HostingAgentDeployIntegrationTest 의 이름 경우와 HostingCommandTest 의 업로드 명령.
func TestAgentAppNames(t *testing.T) {
	assert.True(t, validName("recklehs", "my-shop"))
	for _, bad := range []string{"My Shop", "2048-game", "go", "a--b", "-a", strings.Repeat("a", 31)} {
		assert.False(t, validName("recklehs", bad), bad)
	}
	assert.Equal(t, "my-shop", suggest("My Shop", "recklehs"))
	assert.Equal(t, "app-2048-game", suggest("2048-game", "recklehs"))
	assert.Equal(t, "app-go", suggest("go", "recklehs"))
	login := "a-very-long-github-login-name"
	name := "shop-" + strings.Repeat("x", 25)
	assert.Equal(t, name[:50-len(login)], suggest(name, login))
	assert.Equal(t, "app", suggest("!!!", "recklehs"))
	assert.Empty(t, suggest("shop", strings.Repeat("t", 50)), "계정 이름이 길면 만들 수 없다")
}

func TestUploadCommand(t *testing.T) {
	d := &AgentDeploy{ID: "3f9a1c0e7b2d4a6f8c1e5b9d0a2c4e6f8b1d3a5c", Team: "recklehs", App: "my-shop"}
	c := commandJSON(t, uploadCommand(Identity{ID: 127021195, Login: "Recklehs"}, d))
	assert.Equal(t, "upload", c["type"])
	assert.Equal(t, "Recklehs", c["owner"].(map[string]any)["login"])
	assert.Equal(t, "my-shop", c["app"])
	assert.Equal(t, map[string]any{"key": "uploads/recklehs/my-shop/" + d.ID + ".tar.gz", "sha": d.ID}, c["source"])
	assert.NotContains(t, c, "repo")
	assert.NotContains(t, c, "generation")

	app := &HostingApp{Version: 1, Owner: HostingAccount{ID: 1, Login: ptr("Recklehs"), Type: ptr("User")}, Source: &HostingSource{Type: "upload"},
		Team: "recklehs", App: "my-shop", Generation: "20261113T021500Z"}
	dep := &HostingDeployment{DeploymentID: "20261113T021500Z-0123456", Commit: HostingCommit{SHA: d.ID}}
	r := commandJSON(t, retryCommand(app, dep, "node server.js"))
	assert.Equal(t, "upload", r["type"])
	assert.Equal(t, "node server.js", r["start"])
	assert.Equal(t, dep.DeploymentID, r["retryOf"])
	assert.NotContains(t, r, "generation")
	assert.Equal(t, map[string]any{"id": float64(1), "login": "Recklehs", "type": nil}, r["owner"], "재시도는 계정 종류를 싣지 않는다")
}

// AnalyzeHostingFailureServiceTest 의 답 읽기.
func TestParseAnalysis(t *testing.T) {
	got := parseAnalysis("분석입니다\n{\"cause\": \" 포트를 듣지 않음 \", \"fixes\": [\"PORT 를 읽게\", \" \", 3, \"a\", \"b\", \"c\", \"d\", \"e\"]} 끝")
	assert.Equal(t, "포트를 듣지 않음", got.Cause)
	assert.Equal(t, []string{"PORT 를 읽게", "a", "b", "c", "d"}, got.Fixes)
	broken := parseAnalysis("  JSON 이 아닌 답  ")
	assert.Equal(t, "JSON 이 아닌 답", broken.Cause)
	assert.Empty(t, broken.Fixes)
	raw, err := json.Marshal(broken)
	require.NoError(t, err)
	assert.JSONEq(t, `{"cause":"JSON 이 아닌 답","fixes":[],"cached":false}`, string(raw))
	assert.Len(t, []rune(parseAnalysis(strings.Repeat("가", 3000)).Cause), 2000)
}

// HostingStartRetriesTest 의 답 읽기.
func TestParseChoice(t *testing.T) {
	c := parseChoice(`{"start": " node server.js ", "confident": true, "reason": " 맞는 파일 "}`)
	assert.Equal(t, "node server.js", *c.start)
	assert.True(t, c.confident)
	assert.Equal(t, "맞는 파일", *c.reason)
	c = parseChoice(`{"start": "a\nb", "confident": "yes", "reason": ""}`)
	assert.Nil(t, c.start)
	assert.False(t, c.confident)
	assert.Nil(t, c.reason)
	assert.Nil(t, parseChoice(`{"start": "`+strings.Repeat("x", 501)+`"}`).start)
	assert.Nil(t, parseChoice("답 없음").reason)
}

func TestStartFlow(t *testing.T) {
	assert.Equal(t, `처음 시작 명령 'npm start' 로는 앱이 뜨지 않아, AI 가 고른 'node "a".js' 로 한 번 더 배포해 떴어요. `+
		`다음 배포에도 이 명령을 쓰려면 루트의 kukie.json 에 {"start": "node \"a\".js"} 를 넣으세요.`, startFlowSucceeded(ptr("npm start"), `node "a".js`))
	first := &HostingDeployment{Build: &HostingBuild{Method: "auto", Start: ptr("python main.py"), Corrected: ptr("python app.py")}}
	again := &HostingDeployment{Retry: &HostingRetryRef{Of: "x", Start: "gunicorn app:app"}}
	assert.Equal(t, "알아낸 시작 명령 'python app.py' 를 규칙으로 'python main.py' 로 고쳐 배포했지만 시작하지 못했어요. "+
		"AI 가 고른 'gunicorn app:app' 로 한 번 더 배포했지만 그것도 시작하지 못했어요.", *startFlowFailed(first, again, nil))
	skipped := &HostingStartRetry{Status: retrySkipped, Reason: ptr("코드 오류")}
	assert.Equal(t, "kukie.json 의 시작 명령 'x' 로 시작하지 못했어요. 다시 배포하지 않은 까닭: 코드 오류",
		*startFlowFailed(&HostingDeployment{Config: HostingConfig{Start: ptr("x")}}, nil, skipped))
	assert.Nil(t, startFlowFailed(&HostingDeployment{}, nil, nil))
	b := &HostingBuild{Start: ptr(`a\b`), Corrected: ptr("c")}
	assert.Equal(t, `시작 명령 'c' 가 가리키는 모듈이 없어 'a\b' 로 바꿔 배포했어요. 다음에도 이 명령으로 배포하려면 루트의 kukie.json 에 {"start": "a\\b"} 를 넣으세요.`,
		*b.CorrectionNotice())
}

func TestPrompts(t *testing.T) {
	var d HostingDeployment
	require.NoError(t, json.Unmarshal([]byte(`{"version":1,"deploymentId":"20261110T011744Z-0123456","phase":"failed","trigger":"push",
		"commit":{"sha":"x"},"config":{"port":3000,"size":"S","source":"default"},
		"build":{"method":"auto","providers":["node","python"],"versions":{"python":"3.12","node":"22"},"start":"npm start","files":["package.json","src/"]},
		"imageReused":false,"hasLog":true,"failure":{"code":"start_failed","message":"token=abcdefghijklmnop1234"},
		"startedAt":"2026-11-10T01:17:44Z","updatedAt":"2026-11-10T01:17:51Z"}`), &d))
	p := failureAnalysisPrompt(&d, "log")
	assert.Contains(t, p, "실패 코드: start_failed\n")
	assert.Contains(t, p, "알아낸 언어: node, python\n버전: python 3.12, node 22\n", "배포기가 쓴 순서")
	assert.Contains(t, p, "프로젝트 파일(루트와 한 단계 아래): package.json, src/\n설정된 포트: 3000")
	assert.True(t, strings.HasSuffix(p, "\n\n빌드·실행 로그의 끝:\n<log>\nlog\n</log>"))
	s := startCommandPrompt(&d, "")
	assert.Contains(t, s, "설정된 포트(PORT): 3000\n프로젝트 파일(루트와 한 단계 아래):\npackage.json\nsrc/")
	raw, err := json.Marshal(d.Build)
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"versions":{"python":"3.12","node":"22"}`)
}
