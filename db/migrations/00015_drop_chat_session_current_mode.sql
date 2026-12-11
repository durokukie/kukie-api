-- Flyway V15__Drop_chat_session_current_mode.sql 본문을 그대로 옮기고 goose 표시만 붙였다 (kukie-server 57d8b56). 본문은 고치지 않는다.
-- +goose Up
-- +goose StatementBegin
-- DURO-100 정리 2단계. V14 에서 not null 을 풀고 코드는 이 칸을 더 쓰지 않는다 (kukie-server#69).
alter table tbl_chat_session drop column current_mode;
-- +goose StatementEnd
