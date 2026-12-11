package httpapi

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/labstack/echo/v5"
)

// Error 는 Kotlin 의 BusinessException + ErrorCode 에 해당하고, 응답 본문 모양 그대로다: {"code","message"}.
// 화면(kukie-electron)은 code 로 분기하므로 이름과 값이 Kotlin 과 똑같아야 한다.
// 핸들러가 이 값을 return 하면 Huma 가 Status 로 상태 코드를 정하고 나머지를 JSON 으로 쓴다.
//
// Go 에는 예외(throw)가 없다. 함수가 error 값을 돌려주고, 부른 쪽이 if err != nil 로 확인한다.
// 어떤 타입이든 Error() string 메서드만 있으면 error 로 쓸 수 있다(인터페이스를 "선언 없이" 만족).
type Error struct {
	Status  int    `json:"-"`
	Code    string `json:"code" doc:"오류 코드. 화면은 이 값으로 분기한다" example:"NOT_FOUND"`
	Message string `json:"message" doc:"사람이 읽는 설명" example:"존재하지 않는 경로입니다."`
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

// GetStatus 가 있으면 huma.StatusError 를 만족한다. Huma 는 이것으로 응답 상태 코드를 정한다.
func (e *Error) GetStatus() int { return e.Status }

// 전역 오류 코드. 메시지는 Kotlin GlobalErrorCode 와 같다.
var (
	ErrBadRequest       = &Error{http.StatusBadRequest, "BAD_REQUEST", "잘못된 요청입니다."}
	ErrNotFound         = &Error{http.StatusNotFound, "NOT_FOUND", "존재하지 않는 경로입니다."}
	ErrMethodNotAllowed = &Error{http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "허용되지 않는 HTTP 메서드입니다."}
	ErrInternal         = &Error{http.StatusInternalServerError, "INTERNAL_SERVER_ERROR", "서버에 문제가 발생했습니다."}
)

// errorForStatus 는 상태 코드만 아는 오류(라우터·Huma 가 만든 것)를 Kotlin 오류 코드로 바꾼다.
func errorForStatus(status int) *Error {
	switch {
	case status == http.StatusNotFound:
		return ErrNotFound
	case status == http.StatusMethodNotAllowed:
		return ErrMethodNotAllowed
	case status == http.StatusUnprocessableEntity:
		// Huma 는 검증 실패를 422 로 주지만 Kotlin 은 400 BAD_REQUEST 다.
		return ErrBadRequest
	case status >= 400 && status < 500:
		// 깨진 JSON, 본문이 너무 큼 등. Kotlin 도 이런 것은 BAD_REQUEST 로 묶는다.
		return &Error{status, ErrBadRequest.Code, ErrBadRequest.Message}
	default:
		return ErrInternal
	}
}

// init 은 패키지를 처음 쓸 때 한 번 돈다. Huma 의 기본 오류 모양(RFC 9457 problem+json)을 Kotlin 모양으로 바꾼다.
// huma.NewError 는 패키지 전역 변수라서 여기서 한 번만 바꾼다.
func init() {
	huma.NewError = func(status int, msg string, errs ...error) huma.StatusError {
		if status >= 500 {
			slog.Error("처리하지 못한 오류", "status", status, "msg", msg, "errs", errs)
		}
		return errorForStatus(status)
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

		apiErr := errorForStatus(echo.StatusCode(err))
		if errors.As(err, &apiErr) {
			// 핸들러가 직접 고른 오류
		} else if apiErr.Status >= 500 {
			logger.ErrorContext(c.Request().Context(), "처리하지 못한 오류", "err", err,
				"method", c.Request().Method, "path", c.Request().URL.Path)
		}

		if c.Request().Method == http.MethodHead {
			_ = c.NoContent(apiErr.Status)
			return
		}
		_ = c.JSON(apiErr.Status, apiErr)
	}
}
