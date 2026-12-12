package team

import (
	"context"
	"net/http"
	"regexp"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/durokukie/kukie-api/internal/apperr"
	"github.com/durokukie/kukie-api/internal/auth"
	"github.com/durokukie/kukie-api/internal/httpapi"
	"github.com/durokukie/kukie-api/internal/jsontime"
	"github.com/durokukie/kukie-api/internal/validate"
)

// Handler 는 /teams 경로 묶음이다 (Kotlin TeamController + TeamInvitationController).
type Handler struct {
	svc   *Service
	authn *auth.Authenticator
	guard *Guard
}

// NewHandler 를 만든다.
func NewHandler(svc *Service, authn *auth.Authenticator, guard *Guard) *Handler {
	return &Handler{svc: svc, authn: authn, guard: guard}
}

// ---- 입력 ----

// 경로 구조체는 다른 입력에 끼워 넣어(임베딩) 쓴다. 끼워 넣는 타입은 대문자(공개)여야 한다:
// 비공개 타입을 끼우면 reflection 이 안쪽 필드를 채우지 못해 Huma 가 경로 값을 넣지 못한다.

// 팀 이름: 공백만 안 되고, 50자 이하, 줄바꿈·제어문자 없이 (Kotlin @NotBlank @Size(max=50) @Pattern)
type teamNameBody struct {
	_    struct{} `json:"-" additionalProperties:"true"`
	Name string   `json:"name" doc:"공백만은 안 되고 50자 이하, 줄바꿈·제어문자 없이"`
}

type createTeamInput struct{ Body teamNameBody }

// TeamPath 는 {teamId} 경로다.
type TeamPath struct {
	TeamID string `path:"teamId" format:"uuid"`
}

type updateTeamInput struct {
	TeamPath
	Body teamNameBody
}

type reportScheduleInput struct {
	TeamPath
	Body struct {
		_        struct{}      `json:"-" additionalProperties:"true"`
		Enabled  bool          `json:"enabled" doc:"끄면 자동으로 만들지 않는다. 요일·시각은 그대로 저장한다"`
		Day      string        `json:"day" enum:"MONDAY,TUESDAY,WEDNESDAY,THURSDAY,FRIDAY,SATURDAY,SUNDAY"`
		Time     jsontime.Time `json:"time" doc:"timeZone 의 시각(HH:mm). 초는 버린다"`
		TimeZone string        `json:"timeZone" doc:"IANA 시간대 이름 (예: Asia/Seoul)"`
	}
}

// MemberPath 는 {teamId}/members/{targetUserId} 경로다.
type MemberPath struct {
	TeamPath
	TargetUserID string `path:"targetUserId" format:"uuid"`
}

type updateRoleInput struct {
	MemberPath
	Body struct {
		_    struct{} `json:"-" additionalProperties:"true"`
		Role Role     `json:"role" enum:"MEMBER,ADMIN"`
	}
}

type inviteInput struct {
	TeamPath
	Body struct {
		_     struct{} `json:"-" additionalProperties:"true"`
		Email string   `json:"email" doc:"이메일 (255자 이하)"`
	}
}

// InvitationPath 는 {teamId}/invitations/{invitationId} 경로다.
type InvitationPath struct {
	TeamPath
	InvitationID string `path:"invitationId" format:"uuid"`
}

// MyInvitationPath 는 /teams/invitations/{invitationId} 경로다.
type MyInvitationPath struct {
	InvitationID string `path:"invitationId" format:"uuid"`
}

type acceptLinkInput struct {
	Body struct {
		_     struct{} `json:"-" additionalProperties:"true"`
		Token string   `json:"token"`
	}
}

// ---- 출력 ----

type teamOutput struct{ Body TeamResponse }
type teamCreatedOutput struct {
	Status int
	Body   TeamResponse
}
type teamsOutput struct{ Body []TeamResponse }
type membersOutput struct{ Body []TeamMemberResponse }
type invitationCreatedOutput struct {
	Status int
	Body   TeamInvitationResponse
}
type sentInvitationsOutput struct{ Body []SentTeamInvitationResponse }

// Register 는 작업 열다섯 개를 올린다. 모두 로그인이 필요하고, {teamId} 가 있는 것은 팀 역할도 본다.
func (h *Handler) Register(api huma.API) {
	login := huma.Middlewares{h.authn.Required(api)}
	member := huma.Middlewares{h.authn.Required(api), h.guard.Require(api, RoleMember)}
	admin := huma.Middlewares{h.authn.Required(api), h.guard.Require(api, RoleAdmin)}

	op := func(id, method, path, summary string, mw huma.Middlewares, status int) huma.Operation {
		return huma.Operation{OperationID: id, Method: method, Path: path, Summary: summary, Tags: []string{"team"},
			Security: httpapi.Authenticated, Middlewares: mw, DefaultStatus: status}
	}

	huma.Register(api, op("create-team", http.MethodPost, "/teams", "팀 만들기. 만든 사람은 ADMIN", login, 0), h.create)
	huma.Register(api, op("get-my-teams", http.MethodGet, "/teams", "내 팀 목록과 각 팀에서의 내 역할", login, 0), h.myTeams)
	huma.Register(api, op("get-team-members", http.MethodGet, "/teams/{teamId}/members", "팀 멤버 목록 (멤버)", member, 0), h.members)
	huma.Register(api, op("update-team", http.MethodPatch, "/teams/{teamId}", "팀 이름 바꾸기 (관리자)", admin, 0), h.rename)
	huma.Register(api, op("update-report-schedule", http.MethodPut, "/teams/{teamId}/report-schedule", "주간 보고서 일정 (관리자)", admin, 0), h.reportSchedule)
	huma.Register(api, op("update-team-member-role", http.MethodPatch, "/teams/{teamId}/members/{targetUserId}", "멤버 역할 바꾸기 (관리자). 바뀐 사람에게 알림", admin, http.StatusNoContent), h.updateRole)
	huma.Register(api, op("leave-team", http.MethodDelete, "/teams/{teamId}/members/me", "팀 나가기 (멤버). 마지막 관리자는 못 나간다", member, http.StatusNoContent), h.leave)
	huma.Register(api, op("remove-team-member", http.MethodDelete, "/teams/{teamId}/members/{targetUserId}", "멤버 내보내기 (관리자)", admin, http.StatusNoContent), h.remove)
	huma.Register(api, op("delete-team", http.MethodDelete, "/teams/{teamId}", "팀 삭제 (관리자). 클러스터·대화·보고서·연결도 함께 지운다", admin, http.StatusNoContent), h.delete)

	huma.Register(api, op("invite-team-member", http.MethodPost, "/teams/{teamId}/invitations", "이메일로 초대 (관리자)", admin, 0), h.invite)
	huma.Register(api, op("get-team-invitations", http.MethodGet, "/teams/{teamId}/invitations", "팀이 보낸 초대 전부, 최신순 (관리자)", admin, 0), h.sentInvitations)
	huma.Register(api, op("cancel-team-invitation", http.MethodDelete, "/teams/{teamId}/invitations/{invitationId}", "초대 취소 (관리자)", admin, http.StatusNoContent), h.cancel)
	huma.Register(api, op("accept-team-invitation-link", http.MethodPost, "/teams/invitations/accept", "메일 링크 토큰으로 수락. 이미 멤버면 팀을 그대로 준다", login, 0), h.acceptLink)
	huma.Register(api, op("accept-team-invitation", http.MethodPost, "/teams/invitations/{invitationId}/accept", "내게 온 초대 수락", login, http.StatusNoContent), h.accept)
	huma.Register(api, op("decline-team-invitation", http.MethodPost, "/teams/invitations/{invitationId}/decline", "내게 온 초대 거절", login, http.StatusNoContent), h.decline)
}

// me 는 로그인 사용자 id 다. 미들웨어를 지났으면 늘 있다.
func me(ctx context.Context) (uuid.UUID, error) {
	sub, ok := auth.UserFrom(ctx)
	if !ok {
		return uuid.Nil, auth.ErrUnauthorized
	}
	return sub.UserID, nil
}

// ids 는 경로의 UUID 문자열들을 읽는다. Huma 가 format:"uuid" 로 이미 검사했으므로 실패는 드물다.
func ids(raw ...string) ([]uuid.UUID, error) {
	out := make([]uuid.UUID, len(raw))
	for i, s := range raw {
		id, err := uuid.Parse(s)
		if err != nil {
			return nil, apperr.BadRequest
		}
		out[i] = id
	}
	return out, nil
}

// notBlank 는 Kotlin @NotBlank 다 (공백만 있는 값도 거절, 문구 "must not be blank").
func notBlank(s string) error { return validate.First(validate.NotBlank(s)) }

// Java \p{Cntrl}
var controlChars = regexp.MustCompile(`^[^\x00-\x1F\x7F]*$`)

// teamName 은 Kotlin CreateTeamRequest·UpdateTeamRequest 의 @NotBlank @Size(max = 50) @Pattern 이다.
func teamName(s string) error {
	return validate.First(validate.NotBlank(s), validate.Size(s, 0, 50),
		validate.Matches(s, controlChars, "팀 이름에 줄바꿈이나 제어문자를 넣을 수 없습니다."))
}

func (h *Handler) create(ctx context.Context, in *createTeamInput) (*teamCreatedOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	if err := teamName(in.Body.Name); err != nil {
		return nil, err
	}
	t, err := h.svc.Create(ctx, userID, in.Body.Name)
	if err != nil {
		return nil, err
	}
	return &teamCreatedOutput{Status: http.StatusCreated, Body: t}, nil
}

func (h *Handler) myTeams(ctx context.Context, _ *struct{}) (*teamsOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	ts, err := h.svc.MyTeams(ctx, userID)
	return &teamsOutput{Body: ts}, err
}

func (h *Handler) members(ctx context.Context, in *TeamPath) (*membersOutput, error) {
	id, err := ids(in.TeamID)
	if err != nil {
		return nil, err
	}
	ms, err := h.svc.Members(ctx, id[0])
	return &membersOutput{Body: ms}, err
}

func (h *Handler) rename(ctx context.Context, in *updateTeamInput) (*teamOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	id, err := ids(in.TeamID)
	if err != nil {
		return nil, err
	}
	if err := teamName(in.Body.Name); err != nil {
		return nil, err
	}
	t, err := h.svc.Rename(ctx, id[0], userID, in.Body.Name)
	return &teamOutput{Body: t}, err
}

func (h *Handler) reportSchedule(ctx context.Context, in *reportScheduleInput) (*teamOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	id, err := ids(in.TeamID)
	if err != nil {
		return nil, err
	}
	if err := notBlank(in.Body.TimeZone); err != nil {
		return nil, err
	}
	if in.Body.Time.Duration < 0 || in.Body.Time.Duration >= 24*time.Hour {
		return nil, apperr.BadRequest
	}
	t, err := h.svc.UpdateReportSchedule(ctx, id[0], userID, in.Body.Enabled, in.Body.Day, in.Body.Time.Duration, in.Body.TimeZone)
	return &teamOutput{Body: t}, err
}

func (h *Handler) updateRole(ctx context.Context, in *updateRoleInput) (*struct{}, error) {
	id, err := ids(in.TeamID, in.TargetUserID)
	if err != nil {
		return nil, err
	}
	return nil, h.svc.UpdateMemberRole(ctx, id[0], id[1], in.Body.Role)
}

func (h *Handler) leave(ctx context.Context, in *TeamPath) (*struct{}, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	id, err := ids(in.TeamID)
	if err != nil {
		return nil, err
	}
	return nil, h.svc.Leave(ctx, id[0], userID)
}

func (h *Handler) remove(ctx context.Context, in *MemberPath) (*struct{}, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	id, err := ids(in.TeamID, in.TargetUserID)
	if err != nil {
		return nil, err
	}
	return nil, h.svc.Remove(ctx, id[0], id[1], userID)
}

func (h *Handler) delete(ctx context.Context, in *TeamPath) (*struct{}, error) {
	id, err := ids(in.TeamID)
	if err != nil {
		return nil, err
	}
	return nil, h.svc.Delete(ctx, id[0])
}

func (h *Handler) invite(ctx context.Context, in *inviteInput) (*invitationCreatedOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	id, err := ids(in.TeamID)
	if err != nil {
		return nil, err
	}
	// Kotlin @NotBlank @Email @Size(max = 255)
	if err := validate.First(validate.NotBlank(in.Body.Email), validate.Email(in.Body.Email), validate.Size(in.Body.Email, 0, 255)); err != nil {
		return nil, err
	}
	inv, err := h.svc.Invite(ctx, id[0], userID, in.Body.Email)
	if err != nil {
		return nil, err
	}
	return &invitationCreatedOutput{Status: http.StatusCreated, Body: inv}, nil
}

func (h *Handler) sentInvitations(ctx context.Context, in *TeamPath) (*sentInvitationsOutput, error) {
	id, err := ids(in.TeamID)
	if err != nil {
		return nil, err
	}
	invs, err := h.svc.SentInvitations(ctx, id[0])
	return &sentInvitationsOutput{Body: invs}, err
}

func (h *Handler) cancel(ctx context.Context, in *InvitationPath) (*struct{}, error) {
	id, err := ids(in.TeamID, in.InvitationID)
	if err != nil {
		return nil, err
	}
	return nil, h.svc.Cancel(ctx, id[0], id[1])
}

func (h *Handler) acceptLink(ctx context.Context, in *acceptLinkInput) (*teamOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	if err := notBlank(in.Body.Token); err != nil {
		return nil, err
	}
	t, err := h.svc.AcceptLink(ctx, userID, in.Body.Token)
	return &teamOutput{Body: t}, err
}

func (h *Handler) accept(ctx context.Context, in *MyInvitationPath) (*struct{}, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	id, err := ids(in.InvitationID)
	if err != nil {
		return nil, err
	}
	return nil, h.svc.Accept(ctx, id[0], userID)
}

func (h *Handler) decline(ctx context.Context, in *MyInvitationPath) (*struct{}, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	id, err := ids(in.InvitationID)
	if err != nil {
		return nil, err
	}
	return nil, h.svc.Decline(ctx, id[0], userID)
}
