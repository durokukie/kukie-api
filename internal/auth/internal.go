package auth

import (
	"crypto/subtle"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/durokukie/kukie-api/internal/apperr"
)

// InternalTokenHeader 는 에이전트·게이트웨이가 내부 API 를 부를 때 붙이는 헤더다.
const InternalTokenHeader = "X-Kukie-Internal-Token"

// ErrInvalidInternalToken 은 Kotlin AuthErrorCode.INVALID_INTERNAL_TOKEN 이다.
var ErrInvalidInternalToken = apperr.New(http.StatusUnauthorized, "INVALID_INTERNAL_TOKEN", "내부 API 토큰이 없거나 올바르지 않습니다.")

// InternalGuard 는 /internal/* 경로의 토큰을 본다 (Kotlin InternalApiInterceptor).
type InternalGuard struct{ agent []byte }

// NewInternalGuard 를 만든다. 토큰이 비면 모든 내부 호출을 거절한다.
func NewInternalGuard(agentToken string) *InternalGuard {
	return &InternalGuard{agent: []byte(agentToken)}
}

// Required 는 에이전트 토큰이 맞는지 보는 Huma 미들웨어다.
// 사용자 인증(Authenticator.Required)도 함께 거는 경로에서는 이것을 먼저 건다 (Kotlin 도 내부 토큰 검사가 먼저다).
func (g *InternalGuard) Required(api huma.API) func(ctx huma.Context, next func(huma.Context)) {
	return func(ctx huma.Context, next func(huma.Context)) {
		// 응답 시간으로 토큰이 새지 않게 상수 시간으로 비교한다.
		token := []byte(ctx.Header(InternalTokenHeader))
		if len(g.agent) == 0 || subtle.ConstantTimeCompare(token, g.agent) != 1 {
			e := ErrInvalidInternalToken
			_ = huma.WriteErr(api, ctx, e.Status, e.Message, e)
			return
		}
		next(ctx)
	}
}
