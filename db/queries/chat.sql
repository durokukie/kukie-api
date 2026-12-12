-- 대화(tbl_chat_session)와 그 요청 기록(tbl_chat_run). Kotlin ChatSessionRepository·ChatRunRepository.

-- name: CreateChatSession :one
insert into tbl_chat_session (id, user_id, cluster_id, title, context_name, namespace, cluster_fingerprint,
                              visibility, version, created_at, updated_at)
values ($1, $2, $3, $4, $5, $6, $7, $8, 1, $9, $9)
returning *;

-- name: GetChatSessionWithTeam :one
-- 대화의 팀은 클러스터가 정한다.
select sqlc.embed(s), c.team_id
from tbl_chat_session s join tbl_cluster c on c.id = s.cluster_id
where s.id = $1;

-- name: LockChatSessionWithTeam :one
-- 요청 시작·갱신과 같은 순서(방 → run → 계획)로 방부터 잠근다.
select sqlc.embed(s), c.team_id
from tbl_chat_session s join tbl_cluster c on c.id = s.cluster_id
where s.id = $1
for update of s;

-- name: ListChatSessionsVisibleTo :many
-- readable 의 규칙과 같아야 한다: 내 private 대화 + 내가 멤버인 팀의 shared 대화.
select sqlc.embed(s), c.team_id
from tbl_chat_session s join tbl_cluster c on c.id = s.cluster_id
where ((s.user_id = @user_id and s.visibility = 'PRIVATE')
    or (s.visibility = 'SHARED'
        and c.team_id in (select m.team_id from tbl_team_membership m where m.user_id = @user_id)))
  and (sqlc.narg(cluster_id)::uuid is null or s.cluster_id = sqlc.narg(cluster_id))
order by s.updated_at desc;

-- name: RenameChatSession :one
-- updated_at 을 건드리지 않아 목록 순서가 그대로다 (Kotlin updateTitle).
update tbl_chat_session set title = $2, version = version + 1 where id = $1
returning *;

-- name: DeleteChatSession :exec
delete from tbl_chat_session where id = $1;

-- name: ListSessionIDsWithRunStatus :many
select session_id from tbl_chat_run where session_id = any(@session_ids::uuid[]) and status = @status;

-- name: ExistsRunWithStatus :one
select exists(select 1 from tbl_chat_run where session_id = $1 and status = any(@statuses::text[]));

-- name: ListTurns :many
select id, turn_no, kind, mode, status, input_text, requested_by, response_payload, started_at, finished_at
from tbl_chat_run where session_id = $1
order by turn_no;

-- name: DeleteChatRunsBySession :exec
delete from tbl_chat_run where session_id = $1;

-- name: ListToolCallIDsByRunAndStatus :many
select tool_call_id from tbl_action_plan
where run_id = $1 and status = any(@statuses::text[])
order by created_at, id;

-- name: DeleteActionPlansBySession :exec
delete from tbl_action_plan where run_id in (select r.id from tbl_chat_run r where r.session_id = $1);
