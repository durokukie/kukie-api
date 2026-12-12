package user

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/durokukie/kukie-api/internal/apperr"
	"github.com/durokukie/kukie-api/internal/auth"
	"github.com/durokukie/kukie-api/internal/store"
	"github.com/durokukie/kukie-api/internal/team"
)

// ErrLastAdminOfTeam 은 Kotlin UserErrorCode.LAST_ADMIN_OF_TEAM 이다.
var ErrLastAdminOfTeam = apperr.New(http.StatusConflict, "LAST_ADMIN_OF_TEAM",
	"다른 팀원이 있는 팀의 유일한 관리자입니다. 관리자를 넘기거나 팀을 삭제한 뒤 탈퇴해 주세요.")

// Withdrawal 은 회원 탈퇴다 (Kotlin DeleteAccountService).
//
// 다른 팀원이 있는 팀의 유일한 관리자면 거절한다. 혼자인 팀은 같이 지우고, 개인 대화·개인 보고서·알림·서빙 접근·호스팅 에이전트
// 키를 정리한 뒤 회원 행을 익명화한다. 팀 공유 대화·보고서와 등록한 클러스터는 팀 자료라 남긴다.
// 커밋 뒤에는 회원의 호스팅 앱 삭제 명령을 보낸다 (Kotlin HostingWithdrawalListener, AfterCommit 에 붙인 것).
type Withdrawal struct {
	db       *pgxpool.Pool
	sessions *auth.SessionStore
	now      func() time.Time
	// AfterCommit 은 탈퇴가 커밋된 뒤 부른다. GitHub 연결은 익명화 전 값이다 (Kotlin UserWithdrawn 이벤트).
	AfterCommit func(ctx context.Context, userID uuid.UUID, githubID *int64, githubLogin *string)
}

// NewWithdrawal 을 만든다.
func NewWithdrawal(db *pgxpool.Pool, sessions *auth.SessionStore) *Withdrawal {
	return &Withdrawal{db: db, sessions: sessions, now: time.Now}
}

// Withdraw 는 한 트랜잭션에서 정리하고, 끝나면 모든 로그인 세션을 지운다.
func (w *Withdrawal) Withdraw(ctx context.Context, userID uuid.UUID) error {
	now := w.now().UTC()
	var before store.TblUser
	err := pgx.BeginTxFunc(ctx, w.db, pgx.TxOptions{}, func(tx pgx.Tx) error {
		q := store.New(tx)
		var err error
		if before, err = q.LockUserByID(ctx, userID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrUserNotFound
			}
			return err
		}
		if err := leaveTeams(ctx, q, userID); err != nil {
			return err
		}
		sessions, err := q.LockPrivateChatSessionIDsByUser(ctx, userID)
		if err != nil {
			return err
		}
		for _, id := range sessions {
			for _, del := range []func(context.Context, uuid.UUID) error{q.DeleteActionPlansBySession, q.DeleteChatRunsBySession, q.DeleteChatSession} {
				if err := del(ctx, id); err != nil {
					return err
				}
			}
		}
		if err := q.DeletePrivateReportsByOwner(ctx, &userID); err != nil {
			return err
		}
		for _, del := range []func(context.Context, uuid.UUID) error{q.DeleteNotificationsByUser, q.DeleteHostingAgentKeysByUser} {
			if err := del(ctx, userID); err != nil {
				return err
			}
		}
		if err := q.RevokeActiveServingAccessesByUser(ctx, store.RevokeActiveServingAccessesByUserParams{UserID: &userID, UpdatedAt: now}); err != nil {
			return err
		}
		return q.AnonymizeUser(ctx, store.AnonymizeUserParams{ID: userID, DeletedAt: &now})
	})
	if err != nil {
		return err
	}
	if w.AfterCommit != nil {
		w.AfterCommit(ctx, userID, before.GithubID, before.GithubLogin)
	}
	return w.sessions.DeleteAll(ctx, userID)
}

// leaveTeams 는 팀 삭제·관리자 변경과 같은 순서로 팀부터 잠근 뒤 구성원을 읽는다.
func leaveTeams(ctx context.Context, q *store.Queries, userID uuid.UUID) error {
	memberships, err := q.ListMembershipsByUser(ctx, userID)
	if err != nil {
		return err
	}
	slices.SortFunc(memberships, func(a, b store.TblTeamMembership) int { return compareUUID(a.TeamID, b.TeamID) })
	for _, m := range memberships {
		if _, err := q.LockTeamID(ctx, m.TeamID); err != nil {
			return err
		}
	}
	var alone, shared []store.TblTeamMembership
	for _, m := range memberships {
		members, err := q.ListMembershipsByTeam(ctx, m.TeamID)
		if err != nil {
			return err
		}
		if len(members) == 1 {
			alone = append(alone, m)
		} else {
			shared = append(shared, m)
		}
	}
	for _, m := range shared {
		if team.Role(m.Role) != team.RoleAdmin {
			continue
		}
		admins, err := q.LockAdmins(ctx, m.TeamID)
		if err != nil {
			return err
		}
		if len(admins) <= 1 {
			return ErrLastAdminOfTeam
		}
	}
	for _, m := range alone {
		if err := team.DeleteIn(ctx, q, m.TeamID); err != nil {
			return err
		}
	}
	for _, m := range shared {
		if err := q.DeleteMembership(ctx, m.ID); err != nil {
			return err
		}
	}
	return nil
}

// compareUUID 는 Kotlin UUID.compareTo 처럼 앞 64비트·뒤 64비트를 부호 있는 수로 비교한다 (sortedBy { it.teamId }).
func compareUUID(a, b uuid.UUID) int {
	for _, half := range [][2]int{{0, 8}, {8, 16}} {
		x, y := int64(be64(a[half[0]:half[1]])), int64(be64(b[half[0]:half[1]]))
		switch {
		case x < y:
			return -1
		case x > y:
			return 1
		}
	}
	return 0
}

func be64(b []byte) uint64 {
	var v uint64
	for _, c := range b {
		v = v<<8 | uint64(c)
	}
	return v
}
