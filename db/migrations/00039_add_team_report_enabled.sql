-- Flyway V39__Add_team_report_enabled.sql 본문을 그대로 옮기고 goose 표시만 붙였다 (kukie-server 57d8b56). 본문은 고치지 않는다.
-- +goose Up
-- +goose StatementBegin
alter table tbl_team add column report_enabled boolean not null default true;
-- +goose StatementEnd
