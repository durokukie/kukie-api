package team

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/durokukie/kukie-api/internal/jsontime"
	"github.com/durokukie/kukie-api/internal/mail"
	"github.com/durokukie/kukie-api/internal/store"
)

// invitationValidity 는 초대의 유효 기간이다 (Kotlin TeamInvitation.VALIDITY).
const invitationValidity = 7 * 24 * time.Hour

// Mailer 는 초대 메일을 보낸다. 가입 여부에 따라 안내 문구가 다르다 (Kotlin TeamInvitationSender).
type Mailer interface {
	SendInvitation(ctx context.Context, m InvitationMail) error
}

// InvitationMail 은 메일 한 통에 필요한 값이다. link 는 서명된 초대 링크 토큰이다.
type InvitationMail struct {
	Email, TeamName, InviterName, LinkToken string
	Registered                              bool
	ValidDays                               int
}

// LogMailer 는 메일을 보내지 않고 로그만 남긴다 (시험용).
type LogMailer struct{ Logger *slog.Logger }

// SendInvitation 은 로그만 남긴다. 토큰은 비밀이라 로그에 넣지 않는다.
func (l LogMailer) SendInvitation(ctx context.Context, m InvitationMail) error {
	l.Logger.WarnContext(ctx, "초대 메일 발송은 아직 옮기지 않았습니다. 초대는 저장됐고 받은 사람은 초대함에서 수락할 수 있습니다",
		"team", m.TeamName, "registered", m.Registered)
	return nil
}

// MailMailer 는 초대 메일을 실제로 보낸다 (Kotlin MailTeamInvitationSender). 수락 링크에는 초대 id 대신 서명한 토큰을 싣는다.
type MailMailer struct {
	Sender    mail.Sender
	WebAppURL string
}

// SendInvitation 은 메일을 보낸다.
func (m MailMailer) SendInvitation(ctx context.Context, inv InvitationMail) error {
	accept := strings.TrimRight(m.WebAppURL, "/") + "/?go=inbox&invitation=" + inv.LinkToken
	subject, body, err := mail.TeamInvitation(inv.Email, inv.TeamName, inv.InviterName, inv.Registered, inv.ValidDays, accept)
	if err != nil {
		return err
	}
	return m.Sender.Send(ctx, inv.Email, subject, body)
}

// Invite 는 이메일 주소를 팀에 초대한다. 기한이 지난 대기 초대는 EXPIRED 로 정리하고 새로 보낸다.
// 메일은 커밋 뒤에 보내고, 발송이 실패해도 초대는 남긴다 (Kotlin TeamInvitationMailListener).
func (s *Service) Invite(ctx context.Context, teamID, inviterID uuid.UUID, rawEmail string) (TeamInvitationResponse, error) {
	email := strings.ToLower(strings.TrimSpace(rawEmail))
	now := s.now()
	var (
		out   TeamInvitationResponse
		mail  InvitationMail
		invID uuid.UUID
	)
	err := s.tx(ctx, func(q *store.Queries) error {
		t, err := q.GetTeam(ctx, teamID)
		if err != nil {
			return notFound(err, ErrTeamNotFound)
		}
		invitee, err := q.GetUserByEmail(ctx, email)
		registered := err == nil
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if registered {
			member, err := q.ExistsMembership(ctx, store.ExistsMembershipParams{TeamID: teamID, UserID: invitee.ID})
			if err != nil {
				return err
			}
			if member {
				return ErrAlreadyTeamMember
			}
		}

		// 아직 유효한 대기 초대가 있으면 409, 기한이 지났으면 EXPIRED 로 바꿔 자리를 비운다
		// (uk_team_invitation_pending 은 같은 팀·주소의 PENDING 을 하나만 허락한다)
		pending, err := q.GetPendingInvitation(ctx, store.GetPendingInvitationParams{TeamID: teamID, Email: email})
		switch {
		case err == nil && !isExpired(pending, now):
			return ErrInvitationAlreadySent
		case err == nil:
			if err := q.SetInvitationStatus(ctx, store.SetInvitationStatusParams{ID: pending.ID, Status: statusExpired, UpdatedAt: now}); err != nil {
				return err
			}
		case !errors.Is(err, pgx.ErrNoRows):
			return err
		}

		inv, err := q.CreateInvitation(ctx, store.CreateInvitationParams{
			ID: uuid.Must(uuid.NewV7()), TeamID: teamID, Email: email, InvitedBy: inviterID,
			ExpiresAt: now.Add(invitationValidity), CreatedAt: now,
		})
		if err != nil {
			return err
		}
		inviter, err := q.GetUserByID(ctx, inviterID)
		if err != nil {
			return err
		}
		invID = inv.ID
		mail = InvitationMail{Email: email, TeamName: t.Name, InviterName: inviter.Name, Registered: registered,
			ValidDays: int(invitationValidity / (24 * time.Hour))}
		out = TeamInvitationResponse{ID: inv.ID, Email: inv.Email, Status: currentStatus(inv, now), ExpiresAt: jsontime.At(inv.ExpiresAt)}
		return nil
	})
	if err != nil {
		return out, err
	}

	if mail.LinkToken, err = s.links.Encode(invID); err == nil {
		err = s.mailer.SendInvitation(ctx, mail)
	}
	if err != nil {
		slog.ErrorContext(ctx, "초대 메일을 보내지 못했다 — 초대는 그대로 남는다", "team", mail.TeamName, "err", err)
	}
	return out, nil
}

// SentInvitations 는 팀이 보낸 초대 전부, 최신순이다.
func (s *Service) SentInvitations(ctx context.Context, teamID uuid.UUID) ([]SentTeamInvitationResponse, error) {
	q := store.New(s.db)
	invs, err := q.ListInvitationsByTeam(ctx, teamID)
	if err != nil {
		return nil, err
	}
	inviters, err := usersByID(ctx, q, func(yield func(uuid.UUID)) {
		for _, i := range invs {
			yield(i.InvitedBy)
		}
	})
	if err != nil {
		return nil, err
	}
	now := s.now()
	out := []SentTeamInvitationResponse{}
	for _, i := range invs {
		var inviter *store.TblUser
		if u, ok := inviters[i.InvitedBy]; ok {
			inviter = &u
		}
		out = append(out, sentInvitationResponse(i, inviter, now))
	}
	return out, nil
}

// Cancel 은 보낸 초대를 거둬들인다. 다른 팀의 초대는 존재를 숨기려고 404 로 답한다. 만료된 초대도 취소할 수 있다.
func (s *Service) Cancel(ctx context.Context, teamID, invitationID uuid.UUID) error {
	return s.tx(ctx, func(q *store.Queries) error {
		inv, err := q.GetInvitation(ctx, invitationID)
		if err != nil {
			return notFound(err, ErrInvitationNotFound)
		}
		if inv.TeamID != teamID {
			return ErrInvitationNotFound
		}
		if inv.Status != statusPending {
			return ErrInvitationNotPending
		}
		return q.SetInvitationStatus(ctx, store.SetInvitationStatusParams{ID: inv.ID, Status: statusCanceled, UpdatedAt: s.now()})
	})
}

// Accept 는 내게 온 초대를 수락해 MEMBER 로 합류한다.
func (s *Service) Accept(ctx context.Context, invitationID, userID uuid.UUID) error {
	return s.tx(ctx, func(q *store.Queries) error { return s.accept(ctx, q, invitationID, userID) })
}

func (s *Service) accept(ctx context.Context, q *store.Queries, invitationID, userID uuid.UUID) error {
	inv, err := s.ownInvitation(ctx, q, invitationID, userID)
	if err != nil {
		return err
	}
	member, err := q.ExistsMembership(ctx, store.ExistsMembershipParams{TeamID: inv.TeamID, UserID: userID})
	if err != nil {
		return err
	}
	if member {
		return ErrAlreadyTeamMember
	}
	if err := s.respond(ctx, q, inv, statusAccepted); err != nil {
		return err
	}
	now := s.now()
	_, err = q.CreateMembership(ctx, store.CreateMembershipParams{
		ID: uuid.Must(uuid.NewV7()), TeamID: inv.TeamID, UserID: userID, Role: string(RoleMember), CreatedAt: now,
	})
	return err
}

// AcceptLink 는 메일 링크의 토큰으로 수락한다. 이미 그 팀 구성원이면 그대로 팀을 돌려준다 — 같은 링크를 다시 눌러도 오류가 아니다.
func (s *Service) AcceptLink(ctx context.Context, userID uuid.UUID, token string) (TeamResponse, error) {
	invitationID, ok := s.links.Decode(token)
	if !ok {
		return TeamResponse{}, ErrInvalidInvitationLink
	}
	var out TeamResponse
	err := s.tx(ctx, func(q *store.Queries) error {
		inv, err := q.GetInvitation(ctx, invitationID)
		if err != nil {
			return notFound(err, ErrInvitationNotFound)
		}
		member, err := q.ExistsMembership(ctx, store.ExistsMembershipParams{TeamID: inv.TeamID, UserID: userID})
		if err != nil {
			return err
		}
		if !member {
			if err := s.accept(ctx, q, invitationID, userID); err != nil {
				return err
			}
		}
		t, err := q.GetTeam(ctx, inv.TeamID)
		if err != nil {
			return notFound(err, ErrTeamNotFound)
		}
		m, err := q.GetMembership(ctx, store.GetMembershipParams{TeamID: inv.TeamID, UserID: userID})
		if err != nil {
			return notFound(err, ErrNotTeamMember)
		}
		out = teamResponse(t, Role(m.Role))
		return nil
	})
	return out, err
}

// Decline 은 내게 온 초대를 거절한다. 기록은 남기고, 같은 주소를 다시 초대할 수 있다.
func (s *Service) Decline(ctx context.Context, invitationID, userID uuid.UUID) error {
	return s.tx(ctx, func(q *store.Queries) error {
		inv, err := s.ownInvitation(ctx, q, invitationID, userID)
		if err != nil {
			return err
		}
		return s.respond(ctx, q, inv, statusDeclined)
	})
}

// ownInvitation: 초대는 주소로 사람을 가리키므로 주소 일치가 본인 확인이다.
func (s *Service) ownInvitation(ctx context.Context, q *store.Queries, invitationID, userID uuid.UUID) (store.TblTeamInvitation, error) {
	user, err := q.GetUserByID(ctx, userID)
	if err != nil {
		return store.TblTeamInvitation{}, err
	}
	inv, err := q.GetInvitation(ctx, invitationID)
	if err != nil {
		return inv, notFound(err, ErrInvitationNotFound)
	}
	if inv.Email != user.Email {
		return inv, ErrNotMyInvitation
	}
	return inv, nil
}

// respond 는 수락·거절이다. 이미 처리된 초대는 409, 기한이 지났으면 410.
func (s *Service) respond(ctx context.Context, q *store.Queries, inv store.TblTeamInvitation, status string) error {
	if inv.Status != statusPending {
		return ErrInvitationNotPending
	}
	if isExpired(inv, s.now()) {
		return ErrInvitationExpired
	}
	return q.SetInvitationStatus(ctx, store.SetInvitationStatusParams{ID: inv.ID, Status: status, UpdatedAt: s.now()})
}
