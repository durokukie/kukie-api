-- Flyway V30__Create_serving_disabled_model.sql 본문을 그대로 옮기고 goose 표시만 붙였다 (kukie-server 57d8b56). 본문은 고치지 않는다.
-- +goose Up
-- +goose StatementBegin
create table tbl_serving_disabled_model (
    cluster_id uuid not null references tbl_cluster(id) on delete cascade,
    model varchar(200) not null,
    updated_at timestamp not null,
    primary key (cluster_id, model)
);
-- +goose StatementEnd
