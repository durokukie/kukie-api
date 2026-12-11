package auth

import (
	"net/http"

	"github.com/durokukie/kukie-api/internal/apperr"
)

// Kotlin AuthErrorCode 와 같은 code·상태·메시지. 이번에 옮긴 길에서 쓰는 것만 둔다.
var (
	ErrExpiredToken     = apperr.New(http.StatusUnauthorized, "EXPIRED_TOKEN", "만료된 토큰입니다.")
	ErrInvalidToken     = apperr.New(http.StatusUnauthorized, "INVALID_TOKEN", "유효하지 않은 토큰입니다.")
	ErrUnauthorized     = apperr.New(http.StatusUnauthorized, "UNAUTHORIZED", "인증이 필요합니다.")
	ErrOAuthLogInFailed = apperr.New(http.StatusUnauthorized, "OAUTH_LOGIN_FAILED", "소셜 로그인에 실패했습니다.")
	ErrCrossSiteCookie  = apperr.New(http.StatusForbidden, "CROSS_SITE_COOKIE",
		"다른 오리진에서 시작됐거나 출처(Sec-Fetch-Site)를 알 수 없는 요청은 쿠키로 인증하지 않습니다. 브라우저는 HTTPS·localhost 에서만 이 헤더를 보냅니다.")
)
