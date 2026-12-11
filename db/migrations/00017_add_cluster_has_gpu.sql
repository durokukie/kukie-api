-- Flyway V17__Add_cluster_has_gpu.sql 본문을 그대로 옮기고 goose 표시만 붙였다 (kukie-server 57d8b56). 본문은 고치지 않는다.
-- +goose Up
-- +goose StatementBegin
-- null 은 아직 모른다(노드를 읽은 적이 없거나 노드 읽기 권한이 없다).
alter table tbl_cluster add column has_gpu boolean;
-- +goose StatementEnd
