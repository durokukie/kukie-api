-- Flyway V2__Alter_user_password_nullable.sql 본문을 그대로 옮기고 goose 표시만 붙였다 (kukie-server 57d8b56). 본문은 고치지 않는다.
-- +goose Up
-- +goose StatementBegin
alter table tbl_user alter column password drop not null;
-- +goose StatementEnd
