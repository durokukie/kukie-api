-- 고객 클라우드 계정 연결 (서버가 EKS·OKE 클러스터 토큰을 받을 때 읽는다)

-- name: GetAwsConnectionByExternalID :one
select * from tbl_aws_connection where external_id = $1;

-- name: GetOciConnectionByTeamAndTenancy :one
select * from tbl_oci_connection where team_id = $1 and tenancy_id = $2;

-- Oracle 계정 연결 (Kotlin OciConnectionRepository)

-- name: ListOciConnectionsByTeam :many
select * from tbl_oci_connection where team_id = $1 order by created_at;

-- name: GetOciConnection :one
select * from tbl_oci_connection where id = $1;

-- name: CreateOciConnection :one
insert into tbl_oci_connection (id, team_id, created_by, tenancy_id, home_region, regions, domain_url, compartment_id,
                                service_user_id, client_id, client_secret, trust_id, connected_at, created_at, updated_at)
values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $13, $13)
returning *;

-- name: ReconnectOciConnection :one
-- 같은 테넌시에 연결 명령을 다시 돌렸다. 스크립트가 새로 만든(또는 다시 읽은) 값으로 바꾼다 (Kotlin OciConnection.reconnect).
update tbl_oci_connection
set created_by = $2, home_region = $3, regions = $4, domain_url = $5, compartment_id = $6, service_user_id = $7,
    client_id = $8, client_secret = $9, trust_id = $10, connected_at = $11, updated_at = $11
where id = $1
returning *;

-- name: DeleteOciConnection :exec
delete from tbl_oci_connection where id = $1;
