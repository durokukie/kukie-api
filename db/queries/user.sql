-- 회원 (tbl_user). Kotlin 의 UserRepository 에서 쓰는 것만 옮긴다.

-- name: GetUserByID :one
select * from tbl_user where id = $1;

-- name: GetUserByEmail :one
-- 이메일은 저장할 때 trim + 소문자로 맞춘다 (Kotlin Email 값 객체).
select * from tbl_user where email = $1;

-- name: LockUserByID :one
-- 다른 요청이 그사이 GitHub 연결을 바꾸지 못하게 행을 잠근다 (트랜잭션 안에서만 쓴다).
select * from tbl_user where id = $1 for update;

-- name: ExistsUserByGitHubID :one
select exists(select 1 from tbl_user where github_id = $1);

-- name: CreateUser :one
insert into tbl_user (id, name, email, password, avatar_url, github_id, github_login, created_at, updated_at)
values ($1, $2, $3, $4, $5, $6, $7, $8, $8)
returning *;

-- name: UpdateUserGitHubProfile :one
-- 로그인 때 바뀐 사진·GitHub 연결만 쓴다 (Kotlin @DynamicUpdate 처럼 다른 열은 건드리지 않는다).
update tbl_user
set avatar_url = $2, github_id = $3, github_login = $4, updated_at = $5
where id = $1
returning *;

-- name: GetUsersByIDs :many
select * from tbl_user where id = any(sqlc.arg(ids)::uuid[]);

-- name: ExistsUserByEmail :one
select exists(select 1 from tbl_user where email = $1);

-- name: UpdateUserName :one
update tbl_user set name = $2, updated_at = $3 where id = $1 returning *;

-- name: UpdateUserPassword :exec
update tbl_user set password = $2, updated_at = $3 where id = $1;

-- name: UnlinkGitHubFromOthers :exec
-- 회원이 직접 연결한 GitHub 계정이 다른 회원에 남아 있으면 뗀다 (Kotlin JPQL 일괄 update 라 updated_at 은 그대로다).
update tbl_user set github_id = null, github_login = null where github_id = $1 and id <> $2;

-- name: LinkUserGitHub :one
update tbl_user set github_id = $2, github_login = $3, updated_at = $4 where id = $1 returning *;

-- name: UnlinkUserGitHub :exec
update tbl_user set github_id = null, github_login = null, updated_at = $2 where id = $1;

-- name: AnonymizeUser :exec
-- 탈퇴. 다른 표가 이 행을 가리키므로 행은 남기고 사람을 알아볼 수 있는 값만 지운다 (Kotlin User.anonymize).
update tbl_user
set name = '탈퇴한 사용자', email = 'deleted+' || id || '@deleted.invalid', password = null, avatar_url = null,
    github_id = null, github_login = null, deleted_at = $2, updated_at = $2
where id = $1;

-- name: LockPrivateChatSessionIDsByUser :many
select id from tbl_chat_session where user_id = $1 and visibility = 'PRIVATE' order by id for update;

-- name: DeletePrivateReportsByOwner :exec
delete from tbl_report where owner_id = $1 and shared = false;

-- name: DeleteNotificationsByUser :exec
delete from tbl_notification where user_id = $1;

-- name: RevokeActiveServingAccessesByUser :exec
update tbl_serving_access set status = 'REVOKED', updated_at = $2 where user_id = $1 and status = 'ACTIVE';

-- name: DeleteHostingAgentKeysByUser :exec
delete from tbl_hosting_agent_key where user_id = $1;
