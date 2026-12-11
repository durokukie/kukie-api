-- Flyway V31__Add_connector_credential_previous.sql 본문을 그대로 옮기고 goose 표시만 붙였다 (kukie-server 57d8b56). 본문은 고치지 않는다.
-- +goose Up
-- +goose StatementBegin
alter table tbl_connector_credential
    add column previous_token_hash varchar(64),
    add column previous_expires_at timestamp,
    add column rotated_at timestamp;
-- +goose StatementEnd
