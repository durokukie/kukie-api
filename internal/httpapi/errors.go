package httpapi

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/labstack/echo/v5"
)

// ErrorResponse 는 Kotlin 서버의 ErrorResponse(code, message)와 같은 모양이다.
// 화면(kukie-electron)은 code 로 분기하므로 이름과 값이 똑같아야 한다.
type ErrorResponse struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Error 는 Kotlin 의 BusinessException + ErrorCode 에 해당한다.
// 핸들러가 이 값을 return 하면 errorHandler 가 상태 코드와 JSON 으로 바꾼다.
//
// Go 에는 예외(throw)가 없다. 함수가 error 값을 돌려주고, 부른 쪽이 if err != nil 로 확인한다.
// 어떤 타입이든 Error() string 메서드만 있으면 error 로 쓸 수 있다(인터페이스를 "선언 없이" 만족).
type Error struct {
	Status  int
	Code    string
	Message string
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

// 전역 오류 코드. 메시지는 Kotlin GlobalErrorCode 와 같다.
var (
	ErrBadRequest       = &Error{http.StatusBadRequest, "BAD_REQUEST", "잘못된 요청입니다."}
	ErrNotFound         = &Error{http.StatusNotFound, "NOT_FOUND", "존재하지 않는 경로입니다."}
	ErrMethodNotAllowed = &Error{http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "허용되지 않는 HTTP 메서드입니다."}
	ErrInternal         = &Error{http.StatusInternalServerError, "INTERNAL_SERVER_ERROR", "서버에 문제가 발생했습니다."}
)

// errorHandler 는 Kotlin GlobalExceptionHandler 의 Go 판이다. 오류는 Accept 와 상관없이 JSON 이다.
func errorHandler(logger *slog.Logger) echo.HTTPErrorHandler {
	return func(c *echo.Context, err error) {
		// 이미 응답을 쓰기 시작했다면(스트림 중 끊김 등) 더 쓸 수 없다.
		if r, _ := echo.UnwrapResponse(c.Response()); r != nil && r.Committed {
			return
		}

		var apiErr *Error
		switch {
		case errors.As(err, &apiErr):
			// 핸들러가 직접 고른 오류
		case echo.StatusCode(err) == http.StatusNotFound:
			apiErr = ErrNotFound
		case echo.StatusCode(err) == http.StatusMethodNotAllowed:
			apiErr = ErrMethodNotAllowed
		case echo.StatusCode(err) >= 400 && echo.StatusCode(err) < 500:
			// 바인딩 실패, 본문이 너무 큼 등. Kotlin 도 이런 것은 BAD_REQUEST 로 묶는다.
			apiErr = &Error{echo.StatusCode(err), ErrBadRequest.Code, ErrBadRequest.Message}
		default:
			logger.ErrorContext(c.Request().Context(), "처리하지 못한 오류", "err", err,
				"method", c.Request().Method, "path", c.Request().URL.Path)
			apiErr = ErrInternal
		}

		if c.Request().Method == http.MethodHead {
			_ = c.NoContent(apiErr.Status)
			return
		}
		_ = c.JSON(apiErr.Status, ErrorResponse{Code: apiErr.Code, Message: apiErr.Message})
	}
}
