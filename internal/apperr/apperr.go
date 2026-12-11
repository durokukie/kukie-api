// Package apperr 는 모든 도메인이 같이 쓰는 오류 타입이다.
//
// httpapi(서버 조립)와 도메인 패키지(auth, user …)가 둘 다 이 타입을 쓴다. 이 타입이 httpapi 안에 있으면
// "httpapi → auth → httpapi" 처럼 서로를 import 하게 되는데, Go 는 순환 import 를 컴파일 오류로 막는다.
// 그래서 아무것도 import 하지 않는 작은 패키지로 따로 뺐다.
package apperr

import "net/http"

// Error 는 Kotlin 의 BusinessException + ErrorCode 에 해당하고, 응답 본문 모양 그대로다: {"code","message"}.
// 화면(kukie-electron)은 code 로 분기하므로 이름·값·상태 코드가 Kotlin 과 똑같아야 한다.
//
// Go 에는 예외(throw)가 없다. 함수가 error 값을 돌려주고, 부른 쪽이 if err != nil 로 확인한다.
// 어떤 타입이든 Error() string 메서드만 있으면 error 로 쓸 수 있다(인터페이스를 "선언 없이" 만족).
type Error struct {
	Status  int    `json:"-"`
	Code    string `json:"code" doc:"오류 코드. 화면은 이 값으로 분기한다" example:"NOT_FOUND"`
	Message string `json:"message" doc:"사람이 읽는 설명" example:"존재하지 않는 경로입니다."`
}

// New 는 오류 코드 하나를 만든다. 도메인 패키지는 이것으로 Kotlin 의 XxxErrorCode 를 옮긴다.
func New(status int, code, message string) *Error {
	return &Error{Status: status, Code: code, Message: message}
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

// GetStatus 가 있으면 huma.StatusError 를 만족한다. Huma 는 이것으로 응답 상태 코드를 정한다.
func (e *Error) GetStatus() int { return e.Status }

// 전역 오류 코드. 메시지는 Kotlin GlobalErrorCode 와 같다.
var (
	BadRequest       = New(http.StatusBadRequest, "BAD_REQUEST", "잘못된 요청입니다.")
	NotFound         = New(http.StatusNotFound, "NOT_FOUND", "존재하지 않는 경로입니다.")
	MethodNotAllowed = New(http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "허용되지 않는 HTTP 메서드입니다.")
	Internal         = New(http.StatusInternalServerError, "INTERNAL_SERVER_ERROR", "서버에 문제가 발생했습니다.")
)

// ForStatus 는 상태 코드만 아는 오류(라우터·Huma 가 만든 것)를 Kotlin 오류 코드로 바꾼다.
func ForStatus(status int) *Error {
	switch {
	case status == http.StatusNotFound:
		return NotFound
	case status == http.StatusMethodNotAllowed:
		return MethodNotAllowed
	case status == http.StatusUnprocessableEntity:
		// Huma 는 검증 실패를 422 로 주지만 Kotlin 은 400 BAD_REQUEST 다.
		return BadRequest
	case status >= 400 && status < 500:
		// 깨진 JSON, 본문이 너무 큼 등. Kotlin 도 이런 것은 BAD_REQUEST 로 묶는다.
		return New(status, BadRequest.Code, BadRequest.Message)
	default:
		return Internal
	}
}
