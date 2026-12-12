// Package gitops 는 Kukie GitHub App 과 클러스터의 매니페스트 레포 연결이다 (Kotlin gitops).
//
// 옮긴 것: GitHub App 설치(링크·Setup URL 콜백·상태·다시 읽기), GitHub API 를 부르는 클라이언트(App JWT·설치 토큰).
// 아직: 매니페스트 레포 연결(/clusters/{id}/manifest-repos)과 에이전트용 레포 토큰.
package gitops

import (
	"net/http"

	"github.com/durokukie/kukie-api/internal/apperr"
)

// Kotlin GitOpsErrorCode
var (
	ErrInvalidRepoURL          = apperr.New(http.StatusBadRequest, "INVALID_REPO_URL", "GitHub 레포 링크가 아닙니다. https://github.com/owner/repo 나 git@github.com:owner/repo.git 모양으로 넣어 주세요.")
	ErrInvalidInstallState     = apperr.New(http.StatusBadRequest, "INVALID_INSTALL_STATE", "GitHub App 설치 요청이 맞지 않거나 만료되었습니다. Kukie 에서 설치를 다시 시작해 주세요.")
	ErrInstallationNotFound    = apperr.New(http.StatusNotFound, "INSTALLATION_NOT_FOUND", "Kukie GitHub App 설치를 찾을 수 없습니다.")
	ErrInstallationNotVerified = apperr.New(http.StatusForbidden, "INSTALLATION_NOT_VERIFIED", "이 GitHub App 설치를 이 팀에 묶을 수 없습니다. Kukie 에서 설치를 다시 시작해 주세요.")
	ErrInstallationTaken       = apperr.New(http.StatusConflict, "INSTALLATION_TAKEN", "이 GitHub App 설치는 다른 팀에 연결되어 있습니다.")
	ErrAppNotInstalled         = apperr.New(http.StatusConflict, "GITHUB_APP_NOT_INSTALLED", "이 레포에 Kukie GitHub App 권한이 없습니다. GitHub 에서 권한을 준 뒤 다시 시도해 주세요.")
	ErrAppSuspended            = apperr.New(http.StatusConflict, "GITHUB_APP_SUSPENDED", "GitHub App 설치가 일시 중지되었습니다. GitHub 설정에서 다시 켜 주세요.")
	ErrRepoNotConnected        = apperr.New(http.StatusNotFound, "MANIFEST_REPO_NOT_CONNECTED", "이 클러스터에 연결된 레포가 아닙니다.")
	ErrUnavailable             = apperr.New(http.StatusBadGateway, "GITHUB_UNAVAILABLE", "GitHub 에 연결하지 못했습니다. 잠시 뒤 다시 시도해 주세요.")
)
