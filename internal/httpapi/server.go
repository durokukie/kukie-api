// Package httpapi 는 HTTP 서버(Echo)를 조립한다: 미들웨어, 오류 처리, 도메인별 경로.
package httpapi

import (
	"context"
	"log/slog"
	"strings"

	"github.com/labstack/echo/v5"
	"github.com/labstack/echo/v5/middleware"
)

// Deps 는 핸들러들이 쓰는 의존성이다. Spring 은 빈을 자동으로 주입하지만,
// Go 에서는 main 에서 직접 만들어 이렇게 넘긴다(수동 의존성 주입). 무엇이 어디로 가는지 코드에 다 보인다.
type Deps struct {
	Logger *slog.Logger
	Health *Health
}

// New 는 경로까지 다 붙은 Echo 를 만든다.
func New(d Deps) *echo.Echo {
	e := echo.New()
	e.Logger = d.Logger
	e.HTTPErrorHandler = errorHandler(d.Logger)

	e.Use(middleware.Recover())
	e.Use(requestLogger(d.Logger))

	d.Health.register(e)
	registerDomains(e, d)
	return e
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
