package httpapi

import "github.com/danielgtaylor/huma/v2"

// Module 은 도메인 하나의 경로 묶음이다. 도메인 패키지(internal/auth 등)가 이 메서드를 가진 값을 만들고,
// main 이 Deps.Modules 에 넣어 넘긴다. httpapi 는 도메인 패키지를 import 하지 않는다(순환 import 방지).
//
// Register 는 huma.Register 로 작업을 올린다. 그러면 그 경로가 OpenAPI 문서에도 저절로 들어간다.
type Module interface {
	Register(api huma.API)
}

// 도메인 로드맵 (Kotlin 패키지 com.duro.kukie.<name> 하나 = 도메인 하나). README 「로드맵」과 같이 고친다.
// 경로는 Caddy 가 /api 를 뗀 뒤의 모양이다. 아직 옮기지 않은 도메인의 경로는 Kotlin 처럼 404 NOT_FOUND 를 준다.
// 도메인을 옮기면 internal/<name> 패키지를 만들고 internal/app/app.go 의 Modules 에 넣는다.
//
//	도메인        경로                                                         단계   상태
//	auth          /auth                                                         2      GitHub 로그인·재발급·로그아웃 옮김
//	user          /users                                                        2      GET /users/me 옮김
//	team, inbox   /teams, /inbox                                                3      옮김
//	cluster       /clusters, /clusters/aws, /clusters/oke, /aws/install/{code},  4·5
//	              /oke/install/{code}, /oidc/{issuerTeamId}, /internal/clusters
//	chat          /conversations, /internal/conversations, /internal/runs       6      옮김
//	actionplan    /action-plans, /internal/plans …                             6      옮김
//	report        /reports                                                      6      옮김 (AI 정리·Prometheus 지표는 아직)
//	gitops        /github-app, /teams/{teamId}/github-app, …/manifest-repos     6      옮김
//	hosting       /hosting                                                      6
//	serving       /clusters/{clusterId}/gpu, /internal/serving-gateway          6
//	modelcatalog  /gpu/model-candidates, …/gpu/model-favorites                  6
//	llmmodel      /internal/llm-model                                           6
