-- 팀·멤버십 (Kotlin TeamRepository·TeamMembershipRepository)

-- name: CreateTeam :one
insert into tbl_team (id, name, report_enabled, report_day, report_time, report_zone, report_next_at, created_at, updated_at)
values ($1, $2, $3, $4, $5, $6, $7, $8, $8)
returning *;

-- name: GetTeam :one
select * from tbl_team where id = $1;

-- name: GetTeamsByIDs :many
select * from tbl_team where id = any(sqlc.arg(ids)::uuid[]);

-- name: RenameTeam :one
update tbl_team set name = $2, updated_at = $3 where id = $1 returning *;

-- name: UpdateReportSchedule :one
update tbl_team
set report_enabled = $2, report_day = $3, report_time = $4, report_zone = $5, report_next_at = $6, updated_at = $7
where id = $1
returning *;

-- name: LockTeamID :one
-- 팀 삭제는 다른 곳의 잠금 순서(팀 → 클러스터 → 방 → run)에 맞춰 팀부터 잠근다.
select id from tbl_team where id = $1 for update;

-- name: DeleteTeam :exec
delete from tbl_team where id = $1;

-- name: CreateMembership :one
insert into tbl_team_membership (id, team_id, user_id, role, created_at, updated_at)
values ($1, $2, $3, $4, $5, $5)
returning *;

-- name: GetMembership :one
select * from tbl_team_membership where team_id = $1 and user_id = $2;

-- name: ExistsMembership :one
select exists(select 1 from tbl_team_membership where team_id = $1 and user_id = $2);

-- name: ListMembershipsByUser :many
-- Kotlin findAllByUserId 는 순서를 정하지 않는다. 같은 결과를 내려고 Postgres 기본 순서에 맡기지 않고 가입 순서로 정렬한다.
select * from tbl_team_membership where user_id = $1 order by created_at, id;

-- name: ListMembershipsByTeam :many
select * from tbl_team_membership where team_id = $1 order by created_at, id;

-- name: LockAdmins :many
-- 관리자를 줄이는 변경 전에 잠그고 센다. order by id 로 잠금 순서를 맞춰 교착을 피한다.
select id from tbl_team_membership where team_id = $1 and role = 'ADMIN' order by id for update;

-- name: UpdateMembershipRole :exec
update tbl_team_membership set role = $2, updated_at = $3 where id = $1;

-- name: DeleteMembership :exec
delete from tbl_team_membership where id = $1;

-- 팀 삭제가 함께 지우는 것들 (Kotlin DeleteTeamService 와 같은 순서)

-- name: LockClusterIDsByTeam :many
select id from tbl_cluster where team_id = $1 order by id for update;

-- name: LockChatSessionIDsByTeam :many
select s.id from tbl_chat_session s join tbl_cluster c on c.id = s.cluster_id
where c.team_id = $1 order by s.id for update of s;

-- name: LockChatRunIDsByTeam :many
select r.id from tbl_chat_run r
join tbl_chat_session s on s.id = r.session_id
join tbl_cluster c on c.id = s.cluster_id
where c.team_id = $1 order by r.id for update of r;

-- name: DeleteActionPlansByTeam :exec
delete from tbl_action_plan where run_id in (
    select r.id from tbl_chat_run r where r.session_id in (
        select s.id from tbl_chat_session s where s.cluster_id in (select c.id from tbl_cluster c where c.team_id = $1)));

-- name: DeleteChatRunsByTeam :exec
delete from tbl_chat_run where session_id in (
    select s.id from tbl_chat_session s where s.cluster_id in (select c.id from tbl_cluster c where c.team_id = $1));

-- name: DeleteChatSessionsByTeam :exec
delete from tbl_chat_session where cluster_id in (select c.id from tbl_cluster c where c.team_id = $1);

-- name: DeleteReportsByTeam :exec
delete from tbl_report where cluster_id in (select c.id from tbl_cluster c where c.team_id = $1);

-- name: DeleteClustersByTeam :exec
delete from tbl_cluster where team_id = $1;

-- name: DeleteAwsConnectionsByTeam :exec
delete from tbl_aws_connection where team_id = $1;

-- name: DeleteOciConnectionsByTeam :exec
delete from tbl_oci_connection where team_id = $1;

-- name: DeleteInvitationsByTeam :exec
delete from tbl_team_invitation where team_id = $1;

-- name: DeleteMembershipsByTeam :exec
delete from tbl_team_membership where team_id = $1;

-- name: IsAnyTeamAdmin :one
-- 어느 팀에서든 관리자인지 (Kotlin TeamPermission.requireAnyTeamAdmin)
select exists(select 1 from tbl_team_membership where user_id = $1 and role = 'ADMIN');
