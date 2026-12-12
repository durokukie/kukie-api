package hosting

import (
	"net/http"

	"github.com/durokukie/kukie-api/internal/apperr"
)

// Kotlin HostingErrorCode 와 같은 code·상태·메시지.
var (
	ErrAppNotFound          = apperr.New(http.StatusNotFound, "HOSTING_APP_NOT_FOUND", "호스팅 앱을 찾을 수 없습니다.")
	ErrLogNotFound          = apperr.New(http.StatusNotFound, "HOSTING_LOG_NOT_FOUND", "빌드 로그가 없습니다. 빌드가 끝나기 전이거나 보관 기간(30일)이 지났습니다.")
	ErrRepositoryNotFound   = apperr.New(http.StatusNotFound, "HOSTING_REPOSITORY_NOT_FOUND", "배포할 수 있는 레포가 아닙니다. GitHub HostingApp 에 이 레포를 허용했는지 확인해 주세요.")
	ErrNotAllowed           = apperr.New(http.StatusForbidden, "HOSTING_NOT_ALLOWED", "아직 호스팅 사용 신청을 하지 않은 계정입니다. Kukie 의 앱 배포 화면에서 사용 신청을 먼저 해 주세요.")
	ErrGitHubLoginChanged   = apperr.New(http.StatusConflict, "HOSTING_GITHUB_LOGIN_CHANGED", "GitHub 계정 이름이 연결했을 때와 다릅니다. GitHub 계정 연결을 끊고 다시 연결한 뒤 신청해 주세요.")
	ErrNoticeNotAgreed      = apperr.New(http.StatusBadRequest, "HOSTING_NOTICE_NOT_AGREED", "서비스 종료일 안내에 동의해야 신청할 수 있습니다.")
	ErrAppSourceMismatch    = apperr.New(http.StatusConflict, "HOSTING_APP_SOURCE_MISMATCH", "앱을 만든 방법과 맞지 않는 요청입니다. 업로드로 만든 앱은 다시 올리거나 레포를 연결하고, 레포에 연결된 앱은 그 레포에 push 해 주세요.")
	ErrRepositoryInUse      = apperr.New(http.StatusConflict, "HOSTING_REPOSITORY_IN_USE", "이 레포는 이미 다른 앱을 배포하고 있습니다. 레포 하나에 앱 하나만 연결할 수 있습니다.")
	ErrAgentDenied          = apperr.New(http.StatusForbidden, "HOSTING_AGENT_DENIED", "사용자가 에이전트의 로그인을 거부했습니다.")
	ErrAgentExpired         = apperr.New(http.StatusGone, "HOSTING_AGENT_EXPIRED", "로그인 요청이 만료됐거나 이미 처리됐습니다. 처음부터 다시 로그인해 주세요.")
	ErrAccountChanged       = apperr.New(http.StatusConflict, "HOSTING_ACCOUNT_CHANGED", "배포를 만든 뒤 GitHub 계정 연결이 바뀌었습니다. 처음부터 다시 배포해 주세요.")
	ErrTooManyRequests      = apperr.New(http.StatusTooManyRequests, "HOSTING_TOO_MANY_REQUESTS", "요청이 너무 많습니다. 잠시 뒤 다시 시도해 주세요.")
	ErrInvalidAppName       = apperr.New(http.StatusBadRequest, "HOSTING_INVALID_APP_NAME", "앱 이름은 영소문자로 시작하고 영소문자·숫자·하이픈(연달아 쓰지 않음)으로 30자 이하여야 합니다.")
	ErrUploadTooLarge       = apperr.New(http.StatusRequestEntityTooLarge, "HOSTING_UPLOAD_TOO_LARGE", "업로드는 50MB 까지입니다. 의존성·빌드 결과물·데이터 파일을 빼고 다시 묶어 주세요.")
	ErrAppSuspended         = apperr.New(http.StatusConflict, "HOSTING_APP_SUSPENDED", "정지된 앱이라 배포하거나 지울 수 없습니다. Kukie 에 문의해 주세요.")
	ErrAppLimit             = apperr.New(http.StatusConflict, "HOSTING_APP_LIMIT", "앱은 3개까지 만들 수 있습니다. 앱을 지우거나 이미 있는 앱 이름으로 배포해 주세요.")
	ErrDeployInProgress     = apperr.New(http.StatusConflict, "HOSTING_DEPLOY_IN_PROGRESS", "진행 중인 배포가 있습니다. 그 배포가 끝난 뒤 다시 시도해 주세요.")
	ErrUploadMissing        = apperr.New(http.StatusConflict, "HOSTING_UPLOAD_MISSING", "업로드가 없거나 크기가 배포를 만들 때와 다릅니다. 파일을 다시 올려 주세요.")
	ErrDeployNotStarted     = apperr.New(http.StatusConflict, "HOSTING_DEPLOY_NOT_STARTED", "아직 시작하지 않은 배포입니다. 먼저 시작해 주세요.")
	ErrDeployNotFound       = apperr.New(http.StatusNotFound, "HOSTING_DEPLOY_NOT_FOUND", "배포를 찾을 수 없습니다. 하루가 지났거나 다른 계정의 배포입니다.")
	ErrTooManyDeploys       = apperr.New(http.StatusTooManyRequests, "HOSTING_TOO_MANY_DEPLOYS", "한 시간에 배포를 너무 많이 만들었습니다. 잠시 뒤 다시 시도해 주세요.")
	ErrCommandTooSoon       = apperr.New(http.StatusTooManyRequests, "HOSTING_COMMAND_TOO_SOON", "방금 같은 요청을 보냈습니다. 잠시 뒤 다시 시도해 주세요.")
	ErrUnavailable          = apperr.New(http.StatusBadGateway, "HOSTING_UNAVAILABLE", "호스팅 정보를 가져오지 못했습니다. 잠시 뒤 다시 시도해 주세요.")
	ErrDeploymentNotFound   = apperr.New(http.StatusNotFound, "HOSTING_DEPLOYMENT_NOT_FOUND", "배포를 찾을 수 없습니다. 보관 기간(30일)이 지났을 수 있습니다.")
	ErrAnalysisNotAvailable = apperr.New(http.StatusConflict, "HOSTING_ANALYSIS_NOT_AVAILABLE", "AI 원인 분석은 빌드나 시작에 실패한 배포에만 쓸 수 있습니다.")
	ErrTooManyAnalyses      = apperr.New(http.StatusTooManyRequests, "HOSTING_TOO_MANY_ANALYSES", "AI 원인 분석은 하루 10번까지 쓸 수 있습니다. 내일 다시 시도해 주세요.")
	ErrAnalysisFailed       = apperr.New(http.StatusBadGateway, "HOSTING_ANALYSIS_FAILED", "AI 원인 분석을 하지 못했습니다. 잠시 뒤 다시 시도해 주세요.")
	ErrAnalysisDisabled     = apperr.New(http.StatusServiceUnavailable, "HOSTING_ANALYSIS_DISABLED", "이 서버에서는 AI 원인 분석을 쓸 수 없습니다.")
	ErrInvalidLogRange      = apperr.New(http.StatusBadRequest, "HOSTING_INVALID_LOG_RANGE", "로그 기간이 올바르지 않습니다. 시작이 끝보다 앞서고, 31일 안이어야 합니다.")
	ErrDisabled             = apperr.New(http.StatusServiceUnavailable, "HOSTING_DISABLED", "이 서버에서는 호스팅을 쓸 수 없습니다.")
)

// withMessage 는 같은 코드에 다른 문구를 단 오류다 (Kotlin 의 XxxException(message)).
func withMessage(e *apperr.Error, message string) *apperr.Error {
	return apperr.New(e.Status, e.Code, message)
}

// errUserNotFound 는 Kotlin UserNotFoundException 이다 (user 패키지와 같은 값, 서로 import 하지 않으려고 따로 둔다).
var errUserNotFound = apperr.New(http.StatusNotFound, "USER_NOT_FOUND", "존재하지 않는 사용자입니다.")
