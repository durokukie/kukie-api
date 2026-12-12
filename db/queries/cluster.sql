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

-- name: CreateCluster :one
insert into tbl_cluster (id, team_id, registered_by, name, provider, api_server, ca_data, insecure, credential,
                         context_name, default_namespace, fingerprint, status, created_at, updated_at)
values ($1, $2, $3, $4, 'GENERIC', $5, $6, $7, $8, $9, $10, $11, 'disconnected', $12, $12)
returning *;

-- name: ReplaceClusterConnection :one
-- kubeconfig 를 바꾸면 접속 대상이 바뀌므로 상태를 disconnected 로, GPU 여부를 모름(null)으로 되돌린다.
update tbl_cluster
set name = $2, default_namespace = $3, api_server = $4, ca_data = $5, insecure = $6, credential = $7,
    fingerprint = $8, status = 'disconnected', has_gpu = null, updated_at = $9
where id = $1
returning *;

-- name: LockCluster :one
-- 에이전트가 확인한 상태·GPU 를 적기 전에 잠그고 지문을 대조한다 (그 사이 kubeconfig 가 바뀌었으면 옛 연결의 결과다).
select * from tbl_cluster where id = $1 for update;

-- name: UpdateClusterCheck :one
update tbl_cluster set status = $2, last_checked_at = $3, updated_at = $4 where id = $1 returning *;

-- name: UpdateClusterGpu :one
update tbl_cluster set has_gpu = $2, updated_at = $3 where id = $1 returning *;

-- name: ExistsClusterName :one
select exists(select 1 from tbl_cluster where team_id = $1 and name = $2);

-- name: ListClustersByTeamAndProvider :many
select * from tbl_cluster where team_id = $1 and provider = $2 order by created_at;

-- name: CreateOKECluster :one
-- Oracle 계정 연결로 등록한 OKE (Kotlin RegisterOkeClusterService). 권한은 IAM 정책이 곧 클러스터 관리자라 full 이다.
insert into tbl_cluster (id, team_id, registered_by, name, provider, api_server, ca_data, insecure, credential,
                         context_name, default_namespace, fingerprint, status, access_level, created_at, updated_at)
values ($1, $2, $3, $4, 'OKE', $5, $6, false, $7, $8, $9, $10, 'disconnected', 'full', $11, $11)
returning *;

-- name: CreateEksCluster :one
insert into tbl_cluster (id, team_id, registered_by, name, provider, api_server, ca_data, insecure, credential,
                         context_name, default_namespace, fingerprint, status, access_level, created_at, updated_at)
values ($1, $2, $3, $4, 'EKS', $5, $6, false, $7, $8, $9, $10, 'disconnected', $11, $12, $12)
returning *;

-- name: RecordClusterAccessLevel :exec
-- 엔티티를 통째로 쓰면 그사이 에이전트가 남긴 상태 확인을 덮어쓰므로 레벨 칸만 바꾼다.
update tbl_cluster set access_level = sqlc.arg(access_level), access_level_failed_at = null where id = any(sqlc.arg(ids)::uuid[]);

-- name: MarkClusterAccessLevelFailed :exec
update tbl_cluster set access_level_failed_at = sqlc.arg(at) where id = any(sqlc.arg(ids)::uuid[]);
