-- 실행 계획(tbl_action_plan). Kotlin ActionPlanRepository.

-- name: ListActionPlansByRun :many
select * from tbl_action_plan where run_id = $1 order by created_at, id;

-- name: LockOpenActionPlanIDsByRun :many
select id from tbl_action_plan
where run_id = $1 and status in ('DRAFT', 'WAITING_APPROVAL', 'APPROVED', 'EXECUTING')
order by id
for update;

-- name: CloseActionPlan :one
-- 승인했는데 결과가 없으면 실제로 실행됐는지 모르므로 UNKNOWN, 아니면 EXPIRED (Kotlin ActionPlan.close).
update tbl_action_plan set
    status = case when decision -> 'approved' = 'true'::jsonb and execution_result is null then 'UNKNOWN'
                  else 'EXPIRED' end,
    updated_at = $2
where id = $1
returning *;

-- name: ListActionPlansByRuns :many
select * from tbl_action_plan where run_id = any(@run_ids::uuid[]) order by created_at, id;

-- 에이전트가 쓰는 내부 계획 API (Kotlin InternalActionPlanController)

-- name: GetActionPlan :one
select * from tbl_action_plan where id = $1;

-- name: LockActionPlan :one
select * from tbl_action_plan where id = $1 for update;

-- name: GetActionPlanByToolCall :one
select * from tbl_action_plan where run_id = $1 and tool_call_id = $2;

-- name: LockActionPlanCodes :exec
-- 같은 분에 만드는 계획의 표시용 code 가 겹치지 않게, 그 분의 code 를 만드는 동안 트랜잭션 잠금을 건다.
select pg_advisory_xact_lock(hashtext(@key::text));

-- name: ListActionPlanCodesLike :many
select code from tbl_action_plan where code like @pattern::text;

-- name: CreateActionPlan :one
insert into tbl_action_plan (id, code, run_id, tool_call_id, tool_name, status, risk, payload, request_hash,
                             created_at, updated_at)
values ($1, $2, $3, $4, $5, 'DRAFT', $6, $7, $8, $9, $9)
returning *;

-- name: SaveActionPlan :one
-- 상태 전이 뒤 바뀔 수 있는 칸을 모두 쓴다 (Kotlin 엔티티 flush).
update tbl_action_plan set
    status = $2, payload = $3, decision = $4, execution_result = $5, failure_reason = $6, applied_at = $7,
    updated_at = $8
where id = $1
returning *;

-- name: ExistsChatRun :one
select exists(select 1 from tbl_chat_run where id = $1);

-- name: ListUnsettledActionPlans :many
-- 그 도구의 계획 중 끝나지 않은 것: 결과 없이 승인·실행 상태이거나, 머지는 기록됐는데 sync 를 아직 지켜보는 중이다.
select sqlc.embed(p), s.cluster_id,
       (r.status in ('running', 'awaiting_approval', 'recovery_required'))::boolean as run_active
from tbl_action_plan p
    join tbl_chat_run r on r.id = p.run_id
    join tbl_chat_session s on s.id = r.session_id
where p.tool_name = @tool_name
  and (p.status in ('APPROVED', 'EXECUTING')
    or (p.status = 'APPLIED' and p.execution_result -> 'sync_result' ->> 'status' = @watching::text))
order by p.id;

-- 화면이 쓰는 /action-plans (Kotlin ActionPlanController)

-- name: ListActionPlansVisibleTo :many
-- 범위가 ListChatSessionsVisibleTo 와 같아야 한다 (내 private 대화 + 내가 멤버인 팀의 shared 대화).
select sqlc.embed(p), s.cluster_id, s.user_id as owner_id, u.name as owner_name
from tbl_action_plan p
    join tbl_chat_run r on r.id = p.run_id
    join tbl_chat_session s on s.id = r.session_id
    join tbl_cluster c on c.id = s.cluster_id
    join tbl_user u on u.id = s.user_id
where ((s.user_id = @user_id and s.visibility = 'PRIVATE')
    or (s.visibility = 'SHARED'
        and c.team_id in (select m.team_id from tbl_team_membership m where m.user_id = @user_id)))
  and (sqlc.narg(cluster_id)::uuid is null or s.cluster_id = sqlc.narg(cluster_id))
  and (sqlc.narg(status)::text is null or p.status = sqlc.narg(status))
order by p.updated_at desc;

-- name: CountActionPlansByRuns :many
-- status 필터로 빠진 같은 run 의 계획도 세야 하므로 따로 센다.
select run_id, count(*)::bigint as plans from tbl_action_plan where run_id = any(@run_ids::uuid[]) group by run_id;

-- name: GetChatSessionIDByRun :one
select session_id from tbl_chat_run where id = $1;
