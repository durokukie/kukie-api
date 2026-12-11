-- Flyway V14__Make_chat_session_current_mode_nullable.sql 본문을 그대로 옮기고 goose 표시만 붙였다 (kukie-server 57d8b56). 본문은 고치지 않는다.
-- +goose Up
-- +goose StatementBegin
-- DURO-100 으로 모드가 없어져 current_mode 를 더 쓰지 않는다.
-- 배포 중 새 코드(칸을 모름)와 옛 코드(칸을 채움)가 같이 저장할 수 있게 먼저 not null 만 푼다. 칸은 다음 마이그레이션에서 지운다.
alter table tbl_chat_session alter column current_mode drop not null;
-- +goose StatementEnd
