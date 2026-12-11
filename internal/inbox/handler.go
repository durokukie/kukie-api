// Package inbox 는 받은 초대함이다: 내게 온 유효한 대기 초대 + 내 알림 (Kotlin inbox·notification 패키지).
package inbox

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/durokukie/kukie-api/internal/apperr"
	"github.com/durokukie/kukie-api/internal/auth"
	"github.com/durokukie/kukie-api/internal/httpapi"
	"github.com/durokukie/kukie-api/internal/jsontime"
	"github.com/durokukie/kukie-api/internal/store"
)

// Kotlin NotificationErrorCode
var (
	ErrNotificationNotFound = apperr.New(http.StatusNotFound, "NOTIFICATION_NOT_FOUND", "존재하지 않는 알림입니다.")
	ErrNotMyNotification    = apperr.New(http.StatusForbidden, "NOT_MY_NOTIFICATION", "자신의 알림만 처리할 수 있습니다.")
)

// 초대한 사람을 못 찾아도 초대는 유효하므로 목록에 남긴다.
const unknownInviter = "알 수 없음"

// InboxResponse 는 받은 것들을 한 번에 준다. 앱 사이드바의 받은 초대함이 이 응답 하나로 그려진다.
type InboxResponse struct {
	Invitations   []InvitationResponse   `json:"invitations"`
	Notifications []NotificationResponse `json:"notifications"`
}

// InvitationResponse 는 내게 온 초대 한 건이다.
type InvitationResponse struct {
	ID        uuid.UUID           `json:"id"`
	Team      InvitedTeamResponse `json:"team"`
	InvitedBy string              `json:"invitedBy" doc:"초대한 사람 이름"`
	CreatedAt jsontime.DateTime   `json:"createdAt"`
	ExpiresAt jsontime.DateTime   `json:"expiresAt"`
}

// InvitedTeamResponse 는 초대한 팀이다.
type InvitedTeamResponse struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
}

// NotificationResponse 는 알림 한 건이다. payload 에는 있는 값만 들어간다 (teamId, teamName, role, reportId, subject).
type NotificationResponse struct {
	ID        uuid.UUID          `json:"id"`
	Kind      string             `json:"kind" enum:"TEAM_ROLE_CHANGED,WEEKLY_REPORT_READY"`
	Payload   map[string]string  `json:"payload"`
	CreatedAt jsontime.DateTime  `json:"createdAt"`
	ReadAt    *jsontime.DateTime `json:"readAt"`
}

// Handler 는 /inbox 경로 묶음이다.
type Handler struct {
	db    *pgxpool.Pool
	authn *auth.Authenticator
	now   func() time.Time
}

// NewHandler 를 만든다.
func NewHandler(db *pgxpool.Pool, authn *auth.Authenticator) *Handler {
	return &Handler{db: db, authn: authn, now: func() time.Time { return time.Now().UTC() }}
}

type inboxOutput struct{ Body InboxResponse }

type readInput struct {
	NotificationID string `path:"notificationId" format:"uuid"`
}

// Register 는 작업 둘을 올린다.
func (h *Handler) Register(api huma.API) {
	mw := huma.Middlewares{h.authn.Required(api)}
	huma.Register(api, huma.Operation{
		OperationID: "get-inbox", Method: http.MethodGet, Path: "/inbox", Tags: []string{"inbox"},
		Summary:  "내 주소로 온 유효한 대기 초대와, 읽은 것까지 포함한 내 알림 전부",
		Security: httpapi.Authenticated, Middlewares: mw,
	}, h.get)
	huma.Register(api, huma.Operation{
		OperationID: "read-notification", Method: http.MethodPost, Path: "/inbox/notifications/{notificationId}/read",
		Tags: []string{"inbox"}, Summary: "알림 읽음 표시. 다시 읽어도 처음 읽은 시각을 유지한다",
		DefaultStatus: http.StatusNoContent, Security: httpapi.Authenticated, Middlewares: mw,
	}, h.read)
}

func (h *Handler) get(ctx context.Context, _ *struct{}) (*inboxOutput, error) {
	sub, ok := auth.UserFrom(ctx)
	if !ok {
		return nil, auth.ErrUnauthorized
	}
	q := store.New(h.db)
	user, err := q.GetUserByID(ctx, sub.UserID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apperr.New(http.StatusNotFound, "USER_NOT_FOUND", "존재하지 않는 사용자입니다.")
	}
	if err != nil {
		return nil, err
	}

	invs, err := q.ListValidPendingInvitationsByEmail(ctx, store.ListValidPendingInvitationsByEmailParams{Email: user.Email, ExpiresAt: h.now()})
	if err != nil {
		return nil, err
	}
	teamIDs, inviterIDs := make([]uuid.UUID, len(invs)), make([]uuid.UUID, len(invs))
	for i, inv := range invs {
		teamIDs[i], inviterIDs[i] = inv.TeamID, inv.InvitedBy
	}
	teams, err := q.GetTeamsByIDs(ctx, teamIDs)
	if err != nil {
		return nil, err
	}
	inviters, err := q.GetUsersByIDs(ctx, inviterIDs)
	if err != nil {
		return nil, err
	}
	teamByID := map[uuid.UUID]store.TblTeam{}
	for _, t := range teams {
		teamByID[t.ID] = t
	}
	nameByID := map[uuid.UUID]string{}
	for _, u := range inviters {
		nameByID[u.ID] = u.Name
	}

	out := InboxResponse{Invitations: []InvitationResponse{}, Notifications: []NotificationResponse{}}
	for _, inv := range invs {
		t, ok := teamByID[inv.TeamID]
		if !ok {
			continue
		}
		name, ok := nameByID[inv.InvitedBy]
		if !ok {
			name = unknownInviter
		}
		out.Invitations = append(out.Invitations, InvitationResponse{
			ID: inv.ID, Team: InvitedTeamResponse{ID: t.ID, Name: t.Name}, InvitedBy: name,
			CreatedAt: jsontime.At(inv.CreatedAt), ExpiresAt: jsontime.At(inv.ExpiresAt),
		})
	}

	ns, err := q.ListNotificationsByUser(ctx, sub.UserID)
	if err != nil {
		return nil, err
	}
	for _, n := range ns {
		out.Notifications = append(out.Notifications, notificationResponse(n))
	}
	return &inboxOutput{Body: out}, nil
}

func notificationResponse(n store.TblNotification) NotificationResponse {
	p := map[string]string{}
	if n.TeamID != nil {
		p["teamId"] = n.TeamID.String()
	}
	if n.TeamName != nil {
		p["teamName"] = *n.TeamName
	}
	if n.Role != nil {
		p["role"] = *n.Role
	}
	if n.ReportID != nil {
		p["reportId"] = n.ReportID.String()
	}
	if n.Subject != nil {
		p["subject"] = *n.Subject
	}
	return NotificationResponse{ID: n.ID, Kind: n.Kind, Payload: p, CreatedAt: jsontime.At(n.CreatedAt), ReadAt: jsontime.Ptr(n.ReadAt)}
}

func (h *Handler) read(ctx context.Context, in *readInput) (*struct{}, error) {
	sub, ok := auth.UserFrom(ctx)
	if !ok {
		return nil, auth.ErrUnauthorized
	}
	id, err := uuid.Parse(in.NotificationID)
	if err != nil {
		return nil, apperr.BadRequest
	}
	q := store.New(h.db)
	n, err := q.GetNotification(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotificationNotFound
	}
	if err != nil {
		return nil, err
	}
	if n.UserID != sub.UserID {
		return nil, ErrNotMyNotification
	}
	return nil, q.MarkNotificationRead(ctx, store.MarkNotificationReadParams{ID: id, ReadAt: ptr(h.now())})
}

func ptr[T any](v T) *T { return &v }
