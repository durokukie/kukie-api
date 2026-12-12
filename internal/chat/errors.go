package chat

import (
	"net/http"

	"github.com/durokukie/kukie-api/internal/apperr"
	"github.com/durokukie/kukie-api/internal/team"
)

// Kotlin ChatErrorCode. NOT_FOUND 는 코드가 전역 NOT_FOUND 와 같고 메시지만 다르다.
var (
	ErrNotFound            = apperr.New(http.StatusNotFound, "NOT_FOUND", "존재하지 않는 대화입니다.")
	ErrClusterRequired     = apperr.New(http.StatusBadRequest, "CLUSTER_REQUIRED", "클러스터를 골라야 대화를 만들 수 있습니다. 팀 설정에서 클러스터를 먼저 연결해 주세요.")
	ErrClusterTeamMismatch = apperr.New(http.StatusBadRequest, "CLUSTER_TEAM_MISMATCH", "고른 클러스터의 팀과 teamId 가 다릅니다. 대화의 팀은 클러스터가 정합니다.")
	ErrNamespaceNotAllowed = apperr.New(http.StatusBadRequest, "NAMESPACE_NOT_ALLOWED", "제한된 권한(limited)으로 연결한 클러스터는 등록한 네임스페이스에서만 대화할 수 있습니다.")
	ErrActiveRunExists     = apperr.New(http.StatusConflict, "ACTIVE_RUN_EXISTS", "이 대화에 아직 끝나지 않은 요청이 있습니다.")
)

// 권한 오류는 팀 관리자 오류(NOT_TEAM_ADMIN)와 코드가 같고 메시지만 다르다 (Kotlin NotTeamAdminException(message)).
var (
	errDeleterRequired = notTeamAdmin("공유 대화는 팀 관리자만 지울 수 있습니다.")
	errRenamerRequired = notTeamAdmin("공유 대화는 만든 사람이나 팀 관리자만 이름을 바꿀 수 있습니다.")
)

func notTeamAdmin(message string) *apperr.Error {
	return apperr.New(team.ErrNotTeamAdmin.Status, team.ErrNotTeamAdmin.Code, message)
}
