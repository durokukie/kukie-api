-- 팀 초대 (Kotlin TeamInvitationRepository)

-- name: CreateInvitation :one
insert into tbl_team_invitation (id, team_id, email, invited_by, status, expires_at, created_at, updated_at)
values ($1, $2, $3, $4, 'PENDING', $5, $6, $6)
returning *;

-- name: GetInvitation :one
select * from tbl_team_invitation where id = $1;

-- name: GetPendingInvitation :one
-- 같은 팀·주소의 대기 초대는 uk_team_invitation_pending 이 하나로 보장한다.
select * from tbl_team_invitation where team_id = $1 and email = $2 and status = 'PENDING';

-- name: ListInvitationsByTeam :many
select * from tbl_team_invitation where team_id = $1 order by created_at desc;

-- name: ListValidPendingInvitationsByEmail :many
select * from tbl_team_invitation
where email = $1 and status = 'PENDING' and expires_at > $2
order by created_at desc;

-- name: SetInvitationStatus :exec
update tbl_team_invitation set status = $2, updated_at = $3 where id = $1;
