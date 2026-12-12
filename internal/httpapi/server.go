// Package httpapi 는 HTTP 서버를 조립한다: Echo(라우터) 위에 Huma(작업 정의 + OpenAPI)를 얹는다.
//
//   - Echo  : 요청을 받아 경로로 나눈다. 미들웨어, 없는 경로(404)·메서드 틀림(405)·panic 처리.
//   - Huma  : 핸들러를 "입력 구조체 → 출력 구조체" 함수로 쓰게 해 준다. 요청 읽기·검증·응답 쓰기를 대신하고,
//     등록한 작업들로 OpenAPI 문서(openapi.yaml)를 자동으로 만든다. Spring 의 springdoc 과 비슷하다.
package httpapi

import (
	"context"
	"log/slog"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humaecho"
	"github.com/labstack/echo/v5"
	"github.com/labstack/echo/v5/middleware"
)

// Deps 는 핸들러들이 쓰는 의존성이다. Spring 은 빈을 자동으로 주입하지만,
// Go 에서는 main 에서 직접 만들어 이렇게 넘긴다(수동 의존성 주입). 무엇이 어디로 가는지 코드에 다 보인다.
type Deps struct {
	Logger *slog.Logger
	Health *Health
	// Modules 는 도메인별 경로 묶음이다 (routes.go).
	Modules []Module
	// APIDocs 가 true 면 /openapi.json·/openapi.yaml·/docs 를 연다 (Kotlin 처럼 dev·로컬만).
	APIDocs bool
}

// New 는 경로까지 다 붙은 HTTP 핸들러를 만든다. 두 번째 값은 OpenAPI 문서를 뽑을 때 쓴다.
func New(d Deps) (*echo.Echo, huma.API) {
	e := echo.New()
	e.Logger = d.Logger
	e.HTTPErrorHandler = echoErrorHandler(d.Logger)

	e.Use(middleware.Recover())
	e.Use(requestLogger(d.Logger))
	e.Use(springRFD())

	api := humaecho.New(e, humaConfig(d.APIDocs))
	d.Health.register(api)
	for _, m := range d.Modules {
		m.Register(api)
	}
	return e, api
}

// humaConfig 는 Huma 기본 설정에서 Kotlin 과 다른 부분을 끈다.
func humaConfig(docs bool) huma.Config {
	cfg := huma.DefaultConfig("Kukie API", "0.1.0")
	cfg.Info.Description = "Kukie API 서버 (Go). 화면은 /api 아래로 부르고 Caddy 가 /api 를 뗀다."
	cfg.Servers = []*huma.Server{{URL: "/api"}}
	// 기본값은 응답 본문에 "$schema" 필드와 Link 헤더를 넣는다. Kotlin 응답 모양과 달라지므로 끈다.
	cfg.CreateHooks = nil
	// 로그인한 요청은 access 토큰을 Authorization: Bearer 헤더나 httpOnly 쿠키로 보낸다 (Kotlin 과 같다).
	cfg.Components.SecuritySchemes = map[string]*huma.SecurityScheme{
		SecurityBearer:   {Type: "http", Scheme: "bearer", BearerFormat: "JWT"},
		SecurityCookie:   {Type: "apiKey", In: "cookie", Name: "__Host-kukie_access", Description: "로컬 http 에서는 kukie_access"},
		SecurityInternal: {Type: "apiKey", In: "header", Name: "X-Kukie-Internal-Token", Description: "에이전트 토큰 (KUKIE_INTERNAL_TOKEN)"},
	}
	if !docs {
		cfg.OpenAPIPath, cfg.DocsPath, cfg.SchemasPath = "", "", ""
	}
	return cfg
}

// requestLogger 는 요청마다 한 줄을 남긴다. probe 는 몇 초마다 오므로 debug 로 낮춘다.
func requestLogger(logger *slog.Logger) echo.MiddlewareFunc {
	return middleware.RequestLoggerWithConfig(middleware.RequestLoggerConfig{
		LogStatus:   true,
		LogMethod:   true,
		LogURI:      true,
		LogLatency:  true,
		HandleError: true, // 오류를 errorHandler 에 먼저 넘겨 최종 상태 코드를 기록한다
		LogValuesFunc: func(c *echo.Context, v middleware.RequestLoggerValues) error {
			level := slog.LevelInfo
			switch {
			case strings.HasPrefix(v.URI, "/actuator/health"):
				level = slog.LevelDebug // 503 이어도 원인은 health 검사가 따로 WARN 으로 남긴다
			case v.Status >= 500:
				level = slog.LevelError
			}
			logger.LogAttrs(context.Background(), level, "request",
				slog.String("method", v.Method),
				slog.String("uri", v.URI),
				slog.Int("status", v.Status),
				slog.Duration("latency", v.Latency),
			)
			return nil
		},
	})
}

// OpenAPI 에 적는 인증 방식 이름. 로그인이 필요한 작업의 Security 에 넣는다.
const (
	SecurityBearer = "bearer"
	SecurityCookie = "cookie"
	// SecurityInternal 은 에이전트가 붙이는 내부 API 토큰이다.
	SecurityInternal = "internal"
)

// Authenticated 는 "로그인 필요"를 OpenAPI 에 적는 값이다. 둘 중 하나면 된다.
var Authenticated = []map[string][]string{{SecurityBearer: {}}, {SecurityCookie: {}}}

// Internal 은 "에이전트 토큰 필요"를 OpenAPI 에 적는 값이다.
var Internal = []map[string][]string{{SecurityInternal: {}}}

// InternalAsUser 는 에이전트 토큰과 사용자 Bearer 토큰이 함께 필요한 경로다 (에이전트가 사용자 대신 부른다).
var InternalAsUser = []map[string][]string{{SecurityInternal: {}, SecurityBearer: {}}}
