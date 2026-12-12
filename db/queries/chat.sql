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

-- 에이전트가 쓰는 내부 API (Kotlin InternalChatController·InternalRunController)

-- name: ExistsChatSession :one
select exists(select 1 from tbl_chat_session where id = $1);

-- name: GetRepoLinkState :one
select repo_link_state from tbl_chat_session where id = $1;

-- name: UpdateRepoLinkState :execrows
-- 제목과 같은 이유로 updated_at 을 건드리지 않는다.
update tbl_chat_session set repo_link_state = $2 where id = $1;

-- name: TouchChatSession :exec
-- 새 요청이 들어오면 대화가 목록 맨 위로 올라간다 (Kotlin session.touch(): version + 1, updatedAt 갱신).
update tbl_chat_session set version = version + 1, updated_at = $2 where id = $1;

-- name: RenameChatSessionFromFirstMessage :exec
-- 첫 메시지로 짓는 제목. Kotlin 은 엔티티를 고쳐 updated_at 도 바뀐다 (화면 이름 바꾸기와 다르다).
update tbl_chat_session set title = $2, version = version + 1, updated_at = $3 where id = $1;

-- name: GetChatRunByRequest :one
select * from tbl_chat_run where session_id = $1 and request_id = $2;

-- name: MaxTurnNo :one
select coalesce(max(turn_no), 0)::int from tbl_chat_run where session_id = $1;

-- name: CreateChatRun :one
insert into tbl_chat_run (id, session_id, request_id, turn_no, kind, mode, status, input_text, requested_by,
                          started_at, created_at, updated_at)
values ($1, $2, $3, $4, $5, $6, 'running', $7, $8, $9, $9, $9)
returning *;

-- name: GetChatRunSessionID :one
select session_id from tbl_chat_run where id = $1;

-- name: LockChatRun :one
select * from tbl_chat_run where id = $1 for update;

-- name: UpdateChatRun :one
-- 비어 있는(null) 칸은 그대로 둔다. agent_messages 는 뒤에 덧붙인다.
-- status 를 주면 끝난 상태일 때 finished_at 을 지금으로, 진행 상태면 null 로 (Kotlin ChatRun.changeStatus).
update tbl_chat_run set
    response_payload = coalesce(sqlc.narg(response_payload)::jsonb, response_payload),
    agent_messages = case when sqlc.narg(append_agent_messages)::jsonb is null then agent_messages
                          else coalesce(agent_messages, '[]'::jsonb) || sqlc.narg(append_agent_messages)::jsonb end,
    usage_summary = coalesce(sqlc.narg(usage_summary)::jsonb, usage_summary),
    status = coalesce(sqlc.narg(status)::varchar, status),
    finished_at = case when sqlc.narg(status)::varchar is null then finished_at
                       when sqlc.narg(status)::varchar in ('running', 'awaiting_approval', 'recovery_required') then null
                       else @now::timestamp end,
    updated_at = @now::timestamp
where id = @id
returning *;

-- name: ListOtherChatInputTexts :many
select input_text from tbl_chat_run where session_id = $1 and kind = 'chat' and id <> $2;

-- name: LockRunsBySessionAndStatus :many
select * from tbl_chat_run where session_id = $1 and status = any(@statuses::text[]) order by id for update;

-- name: LockRunsByStatus :many
select * from tbl_chat_run where status = $1 order by id for update;

-- name: InterruptChatRun :one
-- 이미 오류 응답이 있으면 그 오류를 남긴다 (Kotlin ChatRun.interrupt).
update tbl_chat_run set
    response_payload = case when response_payload ->> 'kind' = 'error' then response_payload
                            else jsonb_build_object('kind', 'error', 'code', 'INTERRUPTED', 'message', @message::text,
                                                    'http_status', 409) end,
    status = 'interrupted',
    finished_at = @now::timestamp,
    updated_at = @now::timestamp
where id = @id
returning *;

-- name: GetFirstRunWithStatus :one
select * from tbl_chat_run where session_id = $1 and status = any(@statuses::text[]) order by turn_no limit 1;

-- name: ListHistory :many
-- 에이전트가 이어서 대화하려고 읽는 지난 대화. 끝난 run 중 최근 100개를 오래된 것부터.
select id, agent_messages from (
    select id, turn_no, agent_messages from tbl_chat_run
    where session_id = $1 and status = 'completed' and agent_messages is not null
    order by turn_no desc limit 100
) recent order by turn_no;
