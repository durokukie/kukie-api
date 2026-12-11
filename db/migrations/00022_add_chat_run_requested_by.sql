-- Flyway V22__Add_chat_run_requested_by.sql 본문을 그대로 옮기고 goose 표시만 붙였다 (kukie-server 57d8b56). 본문은 고치지 않는다.
-- +goose Up
-- +goose StatementBegin
-- 이 컬럼 이전에 만든 run 은 요청자를 알 수 없어 null 로 남는다.
alter table tbl_chat_run add column requested_by uuid references tbl_user(id);
-- +goose StatementEnd
