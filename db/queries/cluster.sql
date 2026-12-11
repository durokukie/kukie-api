-- 클러스터 읽기·이름 바꾸기·삭제 (Kotlin ClusterRepository). 등록·연결 바꾸기는 5단계.

-- name: ListClustersVisibleTo :many
-- ClusterPermission.requireReadable 과 규칙이 같아야 한다: 내가 멤버인 팀의 클러스터.
select c.* from tbl_cluster c
where c.team_id in (select m.team_id from tbl_team_membership m where m.user_id = $1)
order by c.created_at;

-- name: ListClustersByTeam :many
select * from tbl_cluster where team_id = $1 order by created_at;

-- name: GetCluster :one
select * from tbl_cluster where id = $1;

-- name: ExistsOtherClusterTarget :one
-- 같은 EKS 를 namespace 별로 따로 등록하는 건 허용하므로 주소와 namespace 를 함께 본다.
select exists(
    select 1 from tbl_cluster
    where team_id = $1 and api_server = $2 and default_namespace = $3 and id <> $4
);

-- name: UpdateClusterNameAndNamespace :one
update tbl_cluster set name = $2, default_namespace = $3, updated_at = $4 where id = $1 returning *;

-- name: CountChatSessionsByCluster :one
select count(*) from tbl_chat_session where cluster_id = $1;

-- name: LockClusterID :one
-- for update 라야 대화를 새로 만드는 쪽의 외래 키 잠금과 부딪혀 지우는 동안 새 대화가 끼지 못한다.
select id from tbl_cluster where id = $1 for update;

-- name: LockChatSessionIDsByCluster :many
select id from tbl_chat_session where cluster_id = $1 order by id for update;

-- name: ExistsActiveRunInSessions :one
select exists(
    select 1 from tbl_chat_run
    where session_id = any(sqlc.arg(session_ids)::uuid[])
      and status in ('running', 'awaiting_approval', 'recovery_required')
);

-- name: DeleteActionPlansByCluster :exec
delete from tbl_action_plan where run_id in (
    select r.id from tbl_chat_run r where r.session_id in (select s.id from tbl_chat_session s where s.cluster_id = $1));

-- name: DeleteChatRunsByCluster :exec
delete from tbl_chat_run where session_id in (select s.id from tbl_chat_session s where s.cluster_id = $1);

-- name: DeleteChatSessionsByCluster :exec
delete from tbl_chat_session where cluster_id = $1;

-- name: DeleteReportsByCluster :exec
delete from tbl_report where cluster_id = $1;

-- name: DeleteCluster :exec
delete from tbl_cluster where id = $1;
