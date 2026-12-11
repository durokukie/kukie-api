-- Flyway V26__Create_serving_endpoint.sql 본문을 그대로 옮기고 goose 표시만 붙였다 (kukie-server 57d8b56). 본문은 고치지 않는다.
-- +goose Up
-- +goose StatementBegin
create table tbl_serving_endpoint (
    id uuid primary key,
    cluster_id uuid not null unique references tbl_cluster(id) on delete cascade,
    base_url varchar(512) not null,
    encrypted_token text not null,
    models jsonb not null,
    created_at timestamp not null,
    updated_at timestamp not null
);
-- +goose StatementEnd
