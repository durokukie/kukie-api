-- 호스팅 에이전트 키 (Kotlin HostingAgentKeyRepository). 키는 SHA-256 hex 로만 둔다.

-- name: CreateHostingAgentKey :exec
insert into tbl_hosting_agent_key (id, user_id, key_hash, last_used_at, created_at, updated_at)
values ($1, $2, $3, $4, $5, $5);

-- name: GetHostingAgentKeyByHash :one
select * from tbl_hosting_agent_key where key_hash = $1;

-- name: ListHostingAgentKeysByUser :many
select * from tbl_hosting_agent_key where user_id = $1 order by last_used_at desc;

-- name: RecordHostingAgentKeyUse :exec
update tbl_hosting_agent_key set last_used_at = $2 where id = $1;

-- name: DeleteHostingAgentKey :exec
delete from tbl_hosting_agent_key where id = $1;

-- name: DeleteHostingAgentKeyOfUser :exec
delete from tbl_hosting_agent_key where id = $1 and user_id = $2;
