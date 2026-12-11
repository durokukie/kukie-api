package team

import (
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/durokukie/kukie-api/internal/jsontime"
	"github.com/durokukie/kukie-api/internal/store"
)

// 응답 모양은 Kotlin DTO 와 이름·필드가 같다 (OpenAPI 스키마 이름도 같다).

// TeamResponse 는 팀 하나와 그 팀에서의 내 역할이다. 목록에서도 상세에서도 이 모양을 쓴다.
type TeamResponse struct {
	ID             uuid.UUID      `json:"id"`
	Name           string         `json:"name"`
	Role           Role           `json:"role" enum:"MEMBER,ADMIN"`
	ReportSchedule ReportSchedule `json:"reportSchedule"`
}

// ReportSchedule 은 주간 보고서를 자동으로 만드는지와 그 요일·시각이다.
// time 은 timeZone 의 시각이고 nextAt 은 UTC 다. 꺼져 있으면 nextAt 은 null 이다.
type ReportSchedule struct {
	Enabled  bool               `json:"enabled"`
	Day      string             `json:"day" enum:"MONDAY,TUESDAY,WEDNESDAY,THURSDAY,FRIDAY,SATURDAY,SUNDAY"`
	Time     jsontime.Time      `json:"time"`
	TimeZone string             `json:"timeZone"`
	NextAt   *jsontime.DateTime `json:"nextAt"`
}

func teamResponse(t store.TblTeam, role Role) TeamResponse {
	s := ReportSchedule{
		Enabled:  t.ReportEnabled,
		Day:      t.ReportDay,
		Time:     fromPgTime(t.ReportTime),
		TimeZone: t.ReportZone,
	}
	if t.ReportEnabled {
		s.NextAt = jsontime.Ptr(&t.ReportNextAt)
	}
	return TeamResponse{ID: t.ID, Name: t.Name, Role: role, ReportSchedule: s}
}

// TeamMemberResponse 는 팀 멤버 한 명이다. 회원 정보와 팀에서의 역할을 합친다.
type TeamMemberResponse struct {
	ID        uuid.UUID         `json:"id"`
	Name      string            `json:"name"`
	Email     string            `json:"email"`
	AvatarURL *string           `json:"avatarUrl"`
	Role      Role              `json:"role" enum:"MEMBER,ADMIN"`
	JoinedAt  jsontime.DateTime `json:"joinedAt"`
}

// TeamInvitationResponse 는 방금 보낸 초대다.
type TeamInvitationResponse struct {
	ID        uuid.UUID         `json:"id"`
	Email     string            `json:"email"`
	Status    string            `json:"status" enum:"PENDING,ACCEPTED,DECLINED,CANCELED,EXPIRED"`
	ExpiresAt jsontime.DateTime `json:"expiresAt"`
}

// SentTeamInvitationResponse 는 팀이 보낸 초대 한 건이다. 처리된 초대도 기록으로 함께 나간다.
type SentTeamInvitationResponse struct {
	ID          uuid.UUID          `json:"id"`
	Email       string             `json:"email"`
	Status      string             `json:"status" enum:"PENDING,ACCEPTED,DECLINED,CANCELED,EXPIRED"`
	InvitedBy   InviterResponse    `json:"invitedBy"`
	CreatedAt   jsontime.DateTime  `json:"createdAt"`
	ExpiresAt   jsontime.DateTime  `json:"expiresAt"`
	RespondedAt *jsontime.DateTime `json:"respondedAt"`
}

// InviterResponse 는 초대한 사람이다. 회원을 찾지 못하면 name 이 null 이다.
type InviterResponse struct {
	ID   uuid.UUID `json:"id"`
	Name *string   `json:"name"`
}

// 초대 상태 (Kotlin InvitationStatus). 처리된 초대도 지우지 않고 상태만 바꾼다.
const (
	statusPending  = "PENDING"
	statusAccepted = "ACCEPTED"
	statusDeclined = "DECLINED"
	statusCanceled = "CANCELED"
	statusExpired  = "EXPIRED"
)

// currentStatus: 만료는 저장하지 않고 expires_at 으로 계산한다. 기한이 지난 PENDING 은 EXPIRED 로 본다.
func currentStatus(inv store.TblTeamInvitation, now time.Time) string {
	if inv.Status == statusPending && isExpired(inv, now) {
		return statusExpired
	}
	return inv.Status
}

func isExpired(inv store.TblTeamInvitation, now time.Time) bool { return inv.ExpiresAt.Before(now) }

func sentInvitationResponse(inv store.TblTeamInvitation, inviter *store.TblUser, now time.Time) SentTeamInvitationResponse {
	status := currentStatus(inv, now)
	r := SentTeamInvitationResponse{
		ID: inv.ID, Email: inv.Email, Status: status,
		InvitedBy: InviterResponse{ID: inv.InvitedBy},
		CreatedAt: jsontime.At(inv.CreatedAt), ExpiresAt: jsontime.At(inv.ExpiresAt),
	}
	if inviter != nil {
		r.InvitedBy.Name = &inviter.Name
	}
	// 이 상태들은 더 바뀌지 않으므로 updated_at 이 처리된 시각이다
	switch status {
	case statusAccepted, statusDeclined, statusCanceled:
		r.RespondedAt = jsontime.Ptr(&inv.UpdatedAt)
	}
	return r
}

// DB 의 time 열(pgtype.Time, 마이크로초) ↔ jsontime.Time
func fromPgTime(t pgtype.Time) jsontime.Time {
	return jsontime.Time{Duration: time.Duration(t.Microseconds) * time.Microsecond}
}

func toPgTime(d time.Duration) pgtype.Time {
	return pgtype.Time{Microseconds: d.Microseconds(), Valid: true}
}
