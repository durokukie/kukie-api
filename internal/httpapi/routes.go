package httpapi

import "github.com/danielgtaylor/huma/v2"

// domain 은 Kotlin 서버의 패키지 하나(com.duro.kukie.<name>)에 해당하는 경로 묶음이다.
//
// 경로는 Caddy 가 /api 를 뗀 뒤의 모양이다 (화면은 /api/teams 를 부르고 서버는 /teams 를 받는다).
// 아직 옮기지 않은 도메인은 register 가 nil 이고, 그 경로는 Kotlin 서버처럼 404 NOT_FOUND 를 준다.
// 도메인을 옮길 때 internal/<name> 패키지를 만들고 register 에 그 패키지의 Register 를 넣는다.
// Register 는 huma.Register 로 작업을 올린다. 그러면 그 경로가 OpenAPI 문서에도 저절로 들어간다.
type domain struct {
	name     string
	paths    []string
	stage    string
	register func(api huma.API, d Deps)
}

// domains 는 로드맵 순서다. README 의 「로드맵」과 같이 고친다.
var domains = []domain{
	{name: "auth", paths: []string{"/auth"}, stage: "2. GitHub 로그인 + JWT 쿠키"},
	{name: "user", paths: []string{"/users"}, stage: "2. GitHub 로그인 + JWT 쿠키"},
	{name: "team", paths: []string{"/teams"}, stage: "3. 팀·멤버·초대"},
	{name: "inbox", paths: []string{"/inbox"}, stage: "3. 팀·멤버·초대"},
	{name: "cluster", paths: []string{"/clusters", "/clusters/aws", "/clusters/oke", "/aws/install/{code}", "/oke/install/{code}", "/oidc/{issuerTeamId}", "/internal/clusters"}, stage: "4. 클러스터 목록 → 5. 클러스터 연결"},
	{name: "chat", paths: []string{"/conversations", "/internal/conversations", "/internal/runs"}, stage: "6. 나머지 도메인"},
	{name: "actionplan", paths: []string{"/action-plans"}, stage: "6. 나머지 도메인"},
	{name: "report", paths: []string{"/reports"}, stage: "6. 나머지 도메인"},
	{name: "gitops", paths: []string{"/github-app", "/teams/{teamId}/github-app", "/clusters/{clusterId}/manifest-repos"}, stage: "6. 나머지 도메인"},
	{name: "hosting", paths: []string{"/hosting"}, stage: "6. 나머지 도메인"},
	{name: "serving", paths: []string{"/clusters/{clusterId}/gpu", "/internal/serving-gateway"}, stage: "6. 나머지 도메인"},
	{name: "modelcatalog", paths: []string{"/gpu/model-candidates", "/clusters/{clusterId}/gpu/model-favorites"}, stage: "6. 나머지 도메인"},
	{name: "llmmodel", paths: []string{"/internal/llm-model"}, stage: "6. 나머지 도메인"},
}

func registerDomains(api huma.API, d Deps) {
	for _, dom := range domains {
		if dom.register != nil {
			dom.register(api, d)
		}
	}
}
