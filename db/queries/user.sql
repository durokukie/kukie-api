-- sqlc 연결을 확인하는 첫 쿼리. 2단계(GitHub 로그인)에서 실제로 쓴다.

-- name: GetUserByID :one
select * from tbl_user where id = $1;
