-- Flyway V20__Add_aws_connection_gpu_node_control.sql 본문을 그대로 옮기고 goose 표시만 붙였다 (kukie-server 57d8b56). 본문은 고치지 않는다.
-- +goose Up
-- +goose StatementBegin
-- 템플릿 v6 스택 알림의 GpuNodeControl·GpuClusterPattern. v5 이하 스택은 알려 주지 않으므로 false·null 이다.
alter table tbl_aws_connection add column gpu_node_control boolean not null default false;
alter table tbl_aws_connection add column gpu_cluster_pattern varchar(100);
-- +goose StatementEnd
