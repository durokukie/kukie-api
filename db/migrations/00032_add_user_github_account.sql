-- Flyway V32__Add_user_github_account.sql 본문을 그대로 옮기고 goose 표시만 붙였다 (kukie-server 57d8b56). 본문은 고치지 않는다.
-- +goose Up
-- +goose StatementBegin
alter table tbl_user
    add column github_id bigint,
    add column github_login varchar(39);

alter table tbl_user
    add constraint tbl_user_github_id_key unique (github_id);
-- +goose StatementEnd
