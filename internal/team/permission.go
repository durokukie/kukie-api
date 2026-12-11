package team

import (
	"context"
	"errors"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/durokukie/kukie-api/internal/apperr"
	"github.com/durokukie/kukie-api/internal/auth"
	"github.com/durokukie/kukie-api/internal/store"
)

// Guard 는 "{teamId} 팀에서 이 역할 이상이어야 한다"를 검사한다 (Kotlin TeamRoleInterceptor + @TeamRoleRequired).
type Guard struct{ db *pgxpool.Pool }

// NewGuard 를 만든다.
func NewGuard(db *pgxpool.Pool) *Guard { return &Guard{db: db} }

// Require 는 Huma 미들웨어다. 반드시 auth 미들웨어 뒤에 둔다.
//
//	Middlewares: huma.Middlewares{authn.Required(api), guard.Require(api, team.RoleAdmin)}
//
// 순서: 경로의 teamId 가 UUID 가 아니면 400, 그 팀 구성원이 아니면 403 NOT_TEAM_MEMBER,
// 역할이 모자라면 403 INSUFFICIENT_TEAM_ROLE. 팀이 없어도 NOT_TEAM_MEMBER 다 (Kotlin 과 같다 — 남의 팀 존재를 숨긴다).
func (g *Guard) Require(api huma.API, want Role) func(ctx huma.Context, next func(huma.Context)) {
	return func(ctx huma.Context, next func(huma.Context)) {
		fail := func(e *apperr.Error) { _ = huma.WriteErr(api, ctx, e.Status, e.Message, e) }

		sub, ok := auth.UserFrom(ctx.Context())
		if !ok {
			fail(auth.ErrUnauthorized)
			return
		}
		teamID, err := uuid.Parse(ctx.Param("teamId"))
		if err != nil {
			fail(apperr.BadRequest)
			return
		}
		m, err := store.New(g.db).GetMembership(ctx.Context(), store.GetMembershipParams{TeamID: teamID, UserID: sub.UserID})
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			fail(ErrNotTeamMember)
			return
		case err != nil:
			_ = huma.WriteErr(api, ctx, 500, "", err)
			return
		case !Role(m.Role).AtLeast(want):
			fail(ErrInsufficientTeamRole)
			return
		}
		next(ctx)
	}
}

// requireNotLastAdmin 은 관리자를 줄이는 변경 전에 부른다. 동시 변경으로 관리자가 0명이 되지 않게 잠그고 센다.
// 트랜잭션 안(q 가 tx)에서만 부른다.
func requireNotLastAdmin(ctx context.Context, q *store.Queries, teamID uuid.UUID) error {
	admins, err := q.LockAdmins(ctx, teamID)
	if err != nil {
		return err
	}
	if len(admins) <= 1 {
		return ErrAdminRequired
	}
	return nil
}
