-- 보고서 (Kotlin ReportRepository)

-- name: CreateReport :one
insert into tbl_report (id, kind, cluster_id, conversation_id, owner_id, shared, title, status, period_start, period_end,
                        ai_refined, time_zone, version, created_at, updated_at)
values ($1, $2, $3, $4, $5, $6, $7, 'GENERATING', $8, $9, false, $10, 1, $11, $11)
returning *;

-- name: GetReport :one
select * from tbl_report where id = $1;

-- name: LockReport :one
select * from tbl_report where id = $1 for update;

-- name: ListReportsVisibleTo :many
-- 목록에는 본문(content)을 읽지 않는다. 범위는 readable 과 같아야 한다: 내 개인 보고서 + 내가 멤버인 팀의 공유 보고서.
select r.id, r.kind, r.cluster_id, r.conversation_id, r.owner_id, r.shared, r.title, r.status, r.period_start,
       r.period_end, r.ai_refined, r.version, r.created_at, r.updated_at
from tbl_report r join tbl_cluster c on c.id = r.cluster_id
where ((r.shared = false and r.owner_id = @user_id)
    or (r.shared = true and c.team_id in (select m.team_id from tbl_team_membership m where m.user_id = @user_id)))
  and (sqlc.narg(cluster_id)::uuid is null or r.cluster_id = sqlc.narg(cluster_id))
order by r.created_at desc;

-- name: FindUpToDateConversationReport :one
-- 다시 만들어도 같은 내용일 보고서: 끝난 마지막 턴까지 담은 READY, 또는 아직 멈추지 않은 GENERATING.
select * from tbl_report
where conversation_id = @conversation_id and kind = 'CONVERSATION'
  and (shared = true or owner_id = @user_id)
  and ((status = 'READY' and coalesce(through_turn, 0) = @last_turn::int)
    or (status = 'GENERATING' and created_at > @generating_since::timestamp))
order by created_at desc
limit 1;

-- name: ExistsScheduledReport :one
select exists(select 1 from tbl_report
              where cluster_id = $1 and period_end = $2 and kind = 'WEEKLY' and owner_id is null);

-- name: LastScheduledReportEnd :one
-- 없으면 행이 없다 (pgx.ErrNoRows).
select period_end from tbl_report where cluster_id = $1 and kind = 'WEEKLY' and owner_id is null and period_end is not null
order by period_end desc limit 1;

-- name: LockStalledReportIDs :many
-- 만든 지 오래된 행은 다시 해도 같은 이유로 실패한다고 보고 넘기지 않는다. 다른 서버가 잡은 행은 건너뛴다.
select id from tbl_report
where status = 'GENERATING' and updated_at < @stalled_before::timestamp and created_at > @created_after::timestamp
order by id limit @max_rows::int
for update skip locked;

-- name: TouchReports :exec
update tbl_report set updated_at = @now::timestamp where id = any(@ids::uuid[]);

-- name: CompleteReport :exec
update tbl_report set content = $2, ai_refined = $3, through_turn = $4, status = 'READY', updated_at = $5 where id = $1;

-- name: EditReport :one
update tbl_report set title = $2, content = $3, edited_by = $4, edited_at = $5, version = version + 1, updated_at = $5
where id = $1
returning *;

-- name: DeleteReport :exec
delete from tbl_report where id = $1;

-- name: ListReportDueTeamIDs :many
select id from tbl_team where report_enabled = true and report_next_at <= $1 order by report_next_at, id;

-- name: LockReportDueTeam :one
-- 다른 서버가 잡고 있거나 이미 회차를 넘긴 팀이면 행이 없다.
select * from tbl_team where id = $1 and report_enabled and report_next_at <= $2 for update skip locked;

-- name: SetTeamReportNextAt :exec
update tbl_team set report_next_at = $2 where id = $1;

-- name: ListSharedClusterIDsActiveBetween :many
-- 그 팀에서 기간 안에 공유 대화로 chat 요청이 있었던 클러스터.
select distinct s.cluster_id from tbl_chat_run r
    join tbl_chat_session s on s.id = r.session_id
    join tbl_cluster c on c.id = s.cluster_id
where c.team_id = $1 and s.visibility = 'SHARED' and r.kind = 'chat' and r.started_at >= $2 and r.started_at < $3;

-- name: ListSharedSessionsActiveBetween :many
select * from tbl_chat_session s
where s.cluster_id = $1 and s.visibility = 'SHARED'
  and exists(select 1 from tbl_chat_run r where r.session_id = s.id and r.kind = 'chat' and r.started_at >= $2 and r.started_at < $3)
order by s.created_at;

-- name: ListTurnsBetween :many
select id, turn_no, kind, mode, status, input_text, requested_by, response_payload, started_at, finished_at
from tbl_chat_run where session_id = $1 and started_at >= $2 and started_at < $3
order by turn_no;

-- name: GetChatSession :one
select * from tbl_chat_session where id = $1;

-- name: CreateReportNotification :exec
insert into tbl_notification (id, user_id, kind, team_id, team_name, report_id, subject, created_at, updated_at)
values ($1, $2, 'WEEKLY_REPORT_READY', $3, $4, $5, $6, $7, $7);
