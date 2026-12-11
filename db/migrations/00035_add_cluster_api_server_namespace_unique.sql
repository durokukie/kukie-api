-- Flyway V35__Add_cluster_api_server_namespace_unique.sql 본문을 그대로 옮기고 goose 표시만 붙였다 (kukie-server 57d8b56). 본문은 고치지 않는다.
-- +goose Up
-- +goose StatementBegin
alter table tbl_cluster
    add constraint uk_cluster_team_api_server_namespace unique (team_id, api_server, default_namespace);
-- +goose StatementEnd
