-- 고객 클라우드 계정 연결 (서버가 EKS·OKE 클러스터 토큰을 받을 때 읽는다)

-- name: GetAwsConnectionByExternalID :one
select * from tbl_aws_connection where external_id = $1;

-- name: GetOciConnectionByTeamAndTenancy :one
select * from tbl_oci_connection where team_id = $1 and tenancy_id = $2;

-- AWS 계정 연결 (Kotlin AwsConnectionRepository)

-- name: CreateAwsConnection :one
insert into tbl_aws_connection (id, team_id, external_id, created_by, created_at, updated_at)
values ($1, $2, $3, $4, $5, $5)
returning *;

-- name: GetAwsConnection :one
select * from tbl_aws_connection where id = $1;

-- name: ListAwsConnectionsByTeam :many
select * from tbl_aws_connection where team_id = $1 order by created_at;

-- name: FirstPendingAwsConnection :one
-- 역할 ARN 으로 연결한 적이 없는 연결. [계정 추가] 를 다시 눌러도 같은 ExternalId 를 준다.
select * from tbl_aws_connection
where team_id = $1 and account_id is null and last_account_id is null
order by created_at
limit 1;

-- name: ExistsAwsAccountInOtherConnection :one
select exists(select 1 from tbl_aws_connection where team_id = $1 and account_id = $2 and id <> $3);

-- name: SaveAwsConnection :one
-- Kotlin 은 읽어 둔 엔티티를 통째로 save 한다. 바뀔 수 있는 칸을 모두 그 값으로 쓴다.
update tbl_aws_connection
set account_id = $2, connected_at = $3, stack_id = $4, last_account_id = $5, last_stack_id = $6,
    last_stack_deleted_at = $7, access_level = $8, gpu_node_control = $9, gpu_cluster_pattern = $10, updated_at = $11
where id = $1
returning *;

-- name: MarkAwsLastStackDeleted :exec
-- 읽은 뒤 AWS 를 부르는 사이에 다시 연결됐으면(계정이 채워졌거나 last 계정이 바뀜) 아무것도 바꾸지 않는다.
update tbl_aws_connection set last_stack_deleted_at = $3
where id = $1 and account_id is null and last_account_id = $2 and last_stack_deleted_at is null;
