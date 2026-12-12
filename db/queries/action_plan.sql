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
