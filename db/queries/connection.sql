-- 고객 클라우드 계정 연결 (서버가 EKS·OKE 클러스터 토큰을 받을 때 읽는다)

-- name: GetAwsConnectionByExternalID :one
select * from tbl_aws_connection where external_id = $1;

-- name: GetOciConnectionByTeamAndTenancy :one
select * from tbl_oci_connection where team_id = $1 and tenancy_id = $2;
