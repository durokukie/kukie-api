package httpapi

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/labstack/echo/v5"

	"github.com/durokukie/kukie-api/internal/apperr"
)

// init 은 패키지를 처음 쓸 때 한 번 돈다. Huma 의 기본 오류 모양(RFC 9457 problem+json)을 Kotlin 모양으로 바꾼다.
// huma.NewError 는 패키지 전역 변수라서 여기서 한 번만 바꾼다.
func init() {
	huma.NewError = func(status int, msg string, errs ...error) huma.StatusError {
		// 미들웨어가 huma.WriteErr 로 *apperr.Error 를 넘기면 그대로 쓴다 (예: 인증 실패 INVALID_TOKEN).
		for _, err := range errs {
			var appErr *apperr.Error
			if errors.As(err, &appErr) {
				return appErr
			}
		}
		if status >= 500 {
			slog.Error("처리하지 못한 오류", "status", status, "msg", msg, "errs", errs)
		}
		return apperr.ForStatus(status)
	}
}

// echoErrorHandler 는 Huma 까지 오지 못한 오류(없는 경로, 메서드 틀림, panic)를 같은 모양으로 쓴다.
// Kotlin GlobalExceptionHandler 처럼 오류는 Accept 와 상관없이 JSON 이다.
func echoErrorHandler(logger *slog.Logger) echo.HTTPErrorHandler {
	return func(c *echo.Context, err error) {
		// 이미 응답을 쓰기 시작했다면(스트림 중 끊김 등) 더 쓸 수 없다.
		if r, _ := echo.UnwrapResponse(c.Response()); r != nil && r.Committed {
			return
		}

		appErr := apperr.ForStatus(echo.StatusCode(err))
		if errors.As(err, &appErr) {
			// 핸들러가 직접 고른 오류
		} else if appErr.Status >= 500 {
			logger.ErrorContext(c.Request().Context(), "처리하지 못한 오류", "err", err,
				"method", c.Request().Method, "path", c.Request().URL.Path)
		}

		if c.Request().Method == http.MethodHead {
			_ = c.NoContent(appErr.Status)
			return
		}
		_ = c.JSON(appErr.Status, appErr)
	}
}
