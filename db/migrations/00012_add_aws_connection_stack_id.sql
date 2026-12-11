-- Flyway V12__Add_aws_connection_stack_id.sql 본문을 그대로 옮기고 goose 표시만 붙였다 (kukie-server 57d8b56). 본문은 고치지 않는다.
-- +goose Up
-- +goose StatementBegin
alter table tbl_aws_connection add column stack_id varchar(512);
-- +goose StatementEnd
