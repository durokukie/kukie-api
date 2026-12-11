package team

import (
	"net/http"

	"github.com/durokukie/kukie-api/internal/apperr"
)

// Kotlin TeamErrorCode 와 같은 code·상태·메시지.
var (
	ErrTeamNotFound          = apperr.New(http.StatusNotFound, "TEAM_NOT_FOUND", "존재하지 않는 팀입니다.")
	ErrNotTeamMember         = apperr.New(http.StatusForbidden, "NOT_TEAM_MEMBER", "해당 팀의 구성원이 아닙니다.")
	ErrInsufficientTeamRole  = apperr.New(http.StatusForbidden, "INSUFFICIENT_TEAM_ROLE", "팀 역할 권한이 부족합니다.")
	ErrNotTeamAdmin          = apperr.New(http.StatusForbidden, "NOT_TEAM_ADMIN", "팀 관리자만 할 수 있습니다.")
	ErrAdminRequired         = apperr.New(http.StatusConflict, "ADMIN_REQUIRED", "팀에는 관리자가 최소 1명 있어야 합니다.")
	ErrCannotRemoveSelf      = apperr.New(http.StatusBadRequest, "CANNOT_REMOVE_SELF", "자기 자신은 추방할 수 없습니다. 팀 나가기를 이용하세요.")
	ErrInvitationNotFound    = apperr.New(http.StatusNotFound, "INVITATION_NOT_FOUND", "존재하지 않는 초대입니다.")
	ErrNotMyInvitation       = apperr.New(http.StatusForbidden, "NOT_MY_INVITATION", "자신에게 온 초대만 처리할 수 있습니다.")
	ErrInvitationNotPending  = apperr.New(http.StatusConflict, "INVITATION_NOT_PENDING", "이미 처리된 초대입니다.")
	ErrInvitationExpired     = apperr.New(http.StatusGone, "INVITATION_EXPIRED", "만료된 초대입니다. 다시 초대를 받아야 합니다.")
	ErrInvalidInvitationLink = apperr.New(http.StatusBadRequest, "INVALID_INVITATION_LINK", "올바르지 않은 초대 링크입니다.")
	ErrInvitationAlreadySent = apperr.New(http.StatusConflict, "INVITATION_ALREADY_SENT", "이미 초대한 주소입니다.")
	ErrAlreadyTeamMember     = apperr.New(http.StatusConflict, "ALREADY_TEAM_MEMBER", "이미 해당 팀의 구성원입니다.")
	ErrInvalidReportZone     = apperr.New(http.StatusBadRequest, "INVALID_REPORT_ZONE", "알 수 없는 시간대입니다. IANA 시간대 이름(예: Asia/Seoul)으로 보내 주세요.")
)
