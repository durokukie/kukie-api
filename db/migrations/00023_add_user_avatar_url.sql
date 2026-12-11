-- Flyway V23__Add_user_avatar_url.sql 본문을 그대로 옮기고 goose 표시만 붙였다 (kukie-server 57d8b56). 본문은 고치지 않는다.
-- +goose Up
-- +goose StatementBegin
-- OAuth 로그인 때 받은 프로필 사진 주소. 비밀번호로만 가입한 사용자는 null 이다.
alter table tbl_user add column avatar_url varchar(500);
-- +goose StatementEnd
