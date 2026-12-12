// Package serving 은 클러스터 관리자가 고객 카운터(또는 커넥터)로 모델 API 를 다른 사람에게 여는 기능이다 (Kotlin serving 패키지).
//
//   - 관리자: 카운터 주소, 커넥터 자격, 초대·권한·키 관리, 모델 공개, 사용량
//   - 초대받은 사람: 초대 받기·거절, 키 만들기, 사용량
//   - OpenAI 모양 입구(/serving/v1/*): API 키로 받아 고객 카운터로 옮긴다
//   - 게이트웨이 내부 API(/internal/serving-gateway/*): 커넥터 등록·키 목록·모델 상태·사용량을 게이트웨이와 주고받는다
package serving

import (
	"net/http"

	"github.com/durokukie/kukie-api/internal/apperr"
)

// Kotlin ServingErrorCode 와 같은 code·상태·메시지.
var (
	ErrAccessNotFound             = apperr.New(http.StatusNotFound, "SERVING_ACCESS_NOT_FOUND", "API 이용 권한을 찾을 수 없습니다.")
	ErrAccessNotActive            = apperr.New(http.StatusConflict, "SERVING_ACCESS_NOT_ACTIVE", "처리할 수 없는 API 이용 권한입니다.")
	ErrInvitationExpired          = apperr.New(http.StatusGone, "SERVING_INVITATION_EXPIRED", "API 이용 초대가 만료되었습니다.")
	ErrAccessAlreadyExists        = apperr.New(http.StatusConflict, "SERVING_ACCESS_ALREADY_EXISTS", "이미 초대했거나 API 이용이 허용된 사용자입니다.")
	ErrKeyNotFound                = apperr.New(http.StatusNotFound, "SERVING_KEY_NOT_FOUND", "API 키를 찾을 수 없습니다.")
	ErrKeyInvalid                 = apperr.New(http.StatusUnauthorized, "SERVING_KEY_INVALID", "유효하지 않은 API 키입니다.")
	ErrKeyLimitReached            = apperr.New(http.StatusConflict, "SERVING_KEY_LIMIT_REACHED", "유효한 API 키는 대상별 최대 5개입니다.")
	ErrDestinationRejected        = apperr.New(http.StatusBadRequest, "SERVING_DESTINATION_REJECTED", "허용된 공개 HTTPS 카운터 주소가 아닙니다.")
	ErrEndpointNotConfigured      = apperr.New(http.StatusServiceUnavailable, "SERVING_ENDPOINT_NOT_CONFIGURED", "API 제공 대상이 연결되지 않았습니다.")
	ErrConnectorRegistryInvalid   = apperr.New(http.StatusInternalServerError, "SERVING_CONNECTOR_REGISTRY_INVALID", "커넥터 등록 정보를 확인할 수 없습니다.")
	ErrKeySnapshotTooLarge        = apperr.New(http.StatusInternalServerError, "SERVING_KEY_SNAPSHOT_TOO_LARGE", "게이트웨이 키 목록이 허용 크기를 넘었습니다.")
	ErrConnectorCredentialInvalid = apperr.New(http.StatusUnauthorized, "SERVING_CONNECTOR_CREDENTIAL_INVALID", "만료되었거나 폐기된 커넥터 자격입니다.")
	ErrConnectorRenewTooSoon      = apperr.New(http.StatusTooManyRequests, "SERVING_CONNECTOR_RENEW_TOO_SOON", "커넥터 자격을 너무 자주 갱신했습니다.")
	ErrConnectorLimitReached      = apperr.New(http.StatusTooManyRequests, "SERVING_CONNECTOR_LIMIT_REACHED", "등록 가능한 커넥터 수를 초과했습니다.")
	ErrRelayBusy                  = apperr.New(http.StatusTooManyRequests, "SERVING_RELAY_BUSY", "동시 API 요청 한도를 초과했습니다.")
	ErrModelNotRegistered         = apperr.New(http.StatusBadRequest, "SERVING_MODEL_NOT_REGISTERED", "등록된 모델이 아닙니다.")
	ErrModelDenied                = apperr.New(http.StatusForbidden, "SERVING_MODEL_DENIED", "허용되지 않은 모델입니다.")
	ErrUpstreamFailed             = apperr.New(http.StatusBadGateway, "SERVING_UPSTREAM_FAILED", "고객 카운터에 연결할 수 없습니다.")
	ErrUpstreamTimeout            = apperr.New(http.StatusGatewayTimeout, "SERVING_UPSTREAM_TIMEOUT", "고객 카운터 응답 시간이 초과되었습니다.")
	ErrUsageUnavailable           = apperr.New(http.StatusServiceUnavailable, "SERVING_USAGE_UNAVAILABLE", "API 사용량 기록을 시작할 수 없습니다.")
)
