-- Flyway V29__Create_connector_model_status.sql 본문을 그대로 옮기고 goose 표시만 붙였다 (kukie-server 57d8b56). 본문은 고치지 않는다.
-- +goose Up
-- +goose StatementBegin
create table tbl_connector_model_status (
    cluster_id uuid primary key references tbl_connector_credential(cluster_id) on delete cascade,
    token_hash varchar(64) not null,
    connected boolean not null,
    checked_at timestamp,
    received_at timestamp not null,
    ready_models jsonb not null
);
-- +goose StatementEnd
