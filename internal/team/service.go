package team

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/durokukie/kukie-api/internal/jsontime"
	"github.com/durokukie/kukie-api/internal/store"
)

// Service 는 팀·멤버·초대 업무 규칙이다 (Kotlin team/application 의 서비스들).
// 바꾸는 일은 모두 트랜잭션 하나 안에서 한다 (Kotlin @Transactional).
type Service struct {
	db     *pgxpool.Pool
	links  *LinkCodec
	mailer Mailer
	now    func() time.Time
}

// NewService 를 만든다.
func NewService(db *pgxpool.Pool, links *LinkCodec, mailer Mailer) *Service {
	return &Service{db: db, links: links, mailer: mailer, now: func() time.Time { return time.Now().UTC() }}
}

// tx 는 함수를 트랜잭션 안에서 돌린다. 함수가 error 없이 끝나면 커밋, error 면 롤백.
func (s *Service) tx(ctx context.Context, fn func(q *store.Queries) error) error {
	return pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{}, func(tx pgx.Tx) error { return fn(store.New(tx)) })
}

// notFound 는 "행 없음"을 도메인 오류로 바꾼다.
func notFound(err, domainErr error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return domainErr
	}
	return err
}

// Create 는 팀을 만든다. 만든 사람은 자동으로 ADMIN 이 된다.
func (s *Service) Create(ctx context.Context, userID uuid.UUID, name string) (TeamResponse, error) {
	now := s.now()
	zone, _ := loadZone(defaultReportZone)
	var out TeamResponse
	err := s.tx(ctx, func(q *store.Queries) error {
		t, err := q.CreateTeam(ctx, store.CreateTeamParams{
			ID: uuid.Must(uuid.NewV7()), Name: name,
			ReportEnabled: true, ReportDay: defaultReportDay, ReportTime: toPgTime(defaultReportTime), ReportZone: defaultReportZone,
			ReportNextAt: nextReportAt(now, defaultReportDay, defaultReportTime, zone),
			CreatedAt:    now,
		})
		if err != nil {
			return err
		}
		if _, err := q.CreateMembership(ctx, store.CreateMembershipParams{
			ID: uuid.Must(uuid.NewV7()), TeamID: t.ID, UserID: userID, Role: string(RoleAdmin), CreatedAt: now,
		}); err != nil {
			return err
		}
		out = teamResponse(t, RoleAdmin)
		return nil
	})
	return out, err
}

// MyTeams 는 내가 속한 팀과 각 팀에서의 내 역할이다. 에이전트가 작업 공간을 그릴 때도 부른다.
func (s *Service) MyTeams(ctx context.Context, userID uuid.UUID) ([]TeamResponse, error) {
	q := store.New(s.db)
	ms, err := q.ListMembershipsByUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	ids := make([]uuid.UUID, len(ms))
	for i, m := range ms {
		ids[i] = m.TeamID
	}
	teams, err := q.GetTeamsByIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	byID := make(map[uuid.UUID]store.TblTeam, len(teams))
	for _, t := range teams {
		byID[t.ID] = t
	}
	out := []TeamResponse{} // 빈 목록도 null 이 아니라 [] 로 나가게 한다
	for _, m := range ms {
		if t, ok := byID[m.TeamID]; ok {
			out = append(out, teamResponse(t, Role(m.Role)))
		}
	}
	return out, nil
}

// Members 는 팀 멤버 목록이다.
func (s *Service) Members(ctx context.Context, teamID uuid.UUID) ([]TeamMemberResponse, error) {
	q := store.New(s.db)
	ms, err := q.ListMembershipsByTeam(ctx, teamID)
	if err != nil {
		return nil, err
	}
	users, err := usersByID(ctx, q, func(yield func(uuid.UUID)) {
		for _, m := range ms {
			yield(m.UserID)
		}
	})
	if err != nil {
		return nil, err
	}
	out := []TeamMemberResponse{}
	for _, m := range ms {
		if u, ok := users[m.UserID]; ok {
			out = append(out, TeamMemberResponse{
				ID: u.ID, Name: u.Name, Email: u.Email, AvatarURL: u.AvatarUrl,
				Role: Role(m.Role), JoinedAt: jsontime.At(m.CreatedAt),
			})
		}
	}
	return out, nil
}

// Rename 은 팀 이름을 바꾼다. 역할 검사는 미들웨어가 했고, 응답에 넣을 내 역할만 다시 읽는다.
func (s *Service) Rename(ctx context.Context, teamID, userID uuid.UUID, name string) (TeamResponse, error) {
	var out TeamResponse
	err := s.tx(ctx, func(q *store.Queries) error {
		t, err := q.RenameTeam(ctx, store.RenameTeamParams{ID: teamID, Name: name, UpdatedAt: s.now()})
		if err != nil {
			return notFound(err, ErrTeamNotFound)
		}
		m, err := q.GetMembership(ctx, store.GetMembershipParams{TeamID: teamID, UserID: userID})
		if err != nil {
			return notFound(err, ErrNotTeamMember)
		}
		out = teamResponse(t, Role(m.Role))
		return nil
	})
	return out, err
}

// UpdateReportSchedule 은 주간 보고서 일정을 바꾼다. 시각은 분 단위로 자르고 다음 회차를 다시 계산한다.
func (s *Service) UpdateReportSchedule(ctx context.Context, teamID, userID uuid.UUID, enabled bool, day string, at time.Duration, zoneName string) (TeamResponse, error) {
	zone, err := loadZone(zoneName)
	if err != nil {
		return TeamResponse{}, err
	}
	at = at.Truncate(time.Minute)
	var out TeamResponse
	err = s.tx(ctx, func(q *store.Queries) error {
		t, err := q.UpdateReportSchedule(ctx, store.UpdateReportScheduleParams{
			ID: teamID, ReportEnabled: enabled, ReportDay: day, ReportTime: toPgTime(at), ReportZone: zone.String(),
			ReportNextAt: nextReportAt(s.now(), day, at, zone), UpdatedAt: s.now(),
		})
		if err != nil {
			return notFound(err, ErrTeamNotFound)
		}
		m, err := q.GetMembership(ctx, store.GetMembershipParams{TeamID: teamID, UserID: userID})
		if err != nil {
			return notFound(err, ErrNotTeamMember)
		}
		out = teamResponse(t, Role(m.Role))
		return nil
	})
	return out, err
}

// UpdateMemberRole 은 역할을 바꾼다. 승인 대신 알림을 남기고, ADMIN 이 0명이 되는 변경은 막는다.
func (s *Service) UpdateMemberRole(ctx context.Context, teamID, targetUserID uuid.UUID, role Role) error {
	return s.tx(ctx, func(q *store.Queries) error {
		target, err := q.GetMembership(ctx, store.GetMembershipParams{TeamID: teamID, UserID: targetUserID})
		if err != nil {
			return notFound(err, ErrNotTeamMember)
		}
		if Role(target.Role) == role {
			return nil
		}
		if Role(target.Role) == RoleAdmin {
			if err := requireNotLastAdmin(ctx, q, teamID); err != nil {
				return err
			}
		}
		now := s.now()
		if err := q.UpdateMembershipRole(ctx, store.UpdateMembershipRoleParams{ID: target.ID, Role: string(role), UpdatedAt: now}); err != nil {
			return err
		}
		t, err := q.GetTeam(ctx, teamID)
		if err != nil {
			return notFound(err, ErrTeamNotFound)
		}
		// 역할 변경에는 상대방 승인을 받지 않으므로 알림이 유일한 통지다. 팀 이름은 그때 값을 적는다
		r := string(role)
		return q.CreateNotification(ctx, store.CreateNotificationParams{
			ID: uuid.Must(uuid.NewV7()), UserID: targetUserID, Kind: "TEAM_ROLE_CHANGED",
			TeamID: &t.ID, TeamName: &t.Name, Role: &r, CreatedAt: now,
		})
	})
}

// Leave 는 팀에서 스스로 나간다. 마지막 관리자는 나갈 수 없다.
func (s *Service) Leave(ctx context.Context, teamID, userID uuid.UUID) error {
	return s.tx(ctx, func(q *store.Queries) error {
		m, err := q.GetMembership(ctx, store.GetMembershipParams{TeamID: teamID, UserID: userID})
		if err != nil {
			return notFound(err, ErrNotTeamMember)
		}
		if Role(m.Role) == RoleAdmin {
			if err := requireNotLastAdmin(ctx, q, teamID); err != nil {
				return err
			}
		}
		return q.DeleteMembership(ctx, m.ID)
	})
}

// Remove 는 다른 멤버를 내보낸다. 자기 자신은 Leave 를 써야 한다.
func (s *Service) Remove(ctx context.Context, teamID, targetUserID, userID uuid.UUID) error {
	if targetUserID == userID {
		return ErrCannotRemoveSelf
	}
	return s.tx(ctx, func(q *store.Queries) error {
		target, err := q.GetMembership(ctx, store.GetMembershipParams{TeamID: teamID, UserID: targetUserID})
		if err != nil {
			return notFound(err, ErrNotTeamMember)
		}
		if Role(target.Role) == RoleAdmin {
			if err := requireNotLastAdmin(ctx, q, teamID); err != nil {
				return err
			}
		}
		return q.DeleteMembership(ctx, target.ID)
	})
}

// Delete 는 팀과 팀에 딸린 것들을 지운다.
// 교착과 FK 위반을 막으려고 다른 곳의 잠금 순서(팀 → 클러스터 → 방 → run)에 맞춰 차례로 잠근 뒤 지운다 (Kotlin 과 같은 순서).
func (s *Service) Delete(ctx context.Context, teamID uuid.UUID) error {
	return s.tx(ctx, func(q *store.Queries) error { return DeleteIn(ctx, q, teamID) })
}

// DeleteIn 은 Delete 를 이미 열린 트랜잭션(q) 안에서 한다. 회원 탈퇴가 혼자인 팀을 같은 트랜잭션에서 지울 때 쓴다.
func DeleteIn(ctx context.Context, q *store.Queries, teamID uuid.UUID) error {
	if _, err := q.LockTeamID(ctx, teamID); err != nil {
		return notFound(err, ErrTeamNotFound)
	}
	if _, err := q.LockClusterIDsByTeam(ctx, teamID); err != nil {
		return err
	}
	if _, err := q.LockChatSessionIDsByTeam(ctx, teamID); err != nil {
		return err
	}
	if _, err := q.LockChatRunIDsByTeam(ctx, teamID); err != nil {
		return err
	}
	// 함수 값의 목록: 같은 모양(ctx, id) → error 인 지우기들을 차례로 부른다
	for _, del := range []func(context.Context, uuid.UUID) error{
		q.DeleteActionPlansByTeam, q.DeleteChatRunsByTeam, q.DeleteChatSessionsByTeam, q.DeleteReportsByTeam,
		q.DeleteClustersByTeam, q.DeleteAwsConnectionsByTeam, q.DeleteOciConnectionsByTeam,
		q.DeleteInvitationsByTeam, q.DeleteMembershipsByTeam, q.DeleteTeam,
	} {
		if err := del(ctx, teamID); err != nil {
			return err
		}
	}
	return nil
}

// usersByID 는 id 들의 회원을 한 번에 읽어 map 으로 준다. ids 는 iterator 함수로 받는다(Go 1.23+ range-over-func).
func usersByID(ctx context.Context, q *store.Queries, ids func(yield func(uuid.UUID))) (map[uuid.UUID]store.TblUser, error) {
	var list []uuid.UUID
	ids(func(id uuid.UUID) { list = append(list, id) })
	users, err := q.GetUsersByIDs(ctx, list)
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]store.TblUser, len(users))
	for _, u := range users {
		out[u.ID] = u
	}
	return out, nil
}
