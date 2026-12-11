-- Flyway V28__Create_connector_credential.sql 본문을 그대로 옮기고 goose 표시만 붙였다 (kukie-server 57d8b56). 본문은 고치지 않는다.
-- +goose Up
-- +goose StatementBegin
create table tbl_connector_credential (
    cluster_id uuid primary key references tbl_cluster(id) on delete cascade,
    token_hash varchar(64) not null,
    models jsonb not null,
    expires_at timestamp not null,
    created_at timestamp not null,
    updated_at timestamp not null
);
-- +goose StatementEnd
