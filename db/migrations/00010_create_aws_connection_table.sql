-- Flyway V10__Create_aws_connection_table.sql 본문을 그대로 옮기고 goose 표시만 붙였다 (kukie-server 57d8b56). 본문은 고치지 않는다.
-- +goose Up
-- +goose StatementBegin
create table tbl_aws_connection(
    id uuid primary key,
    team_id uuid not null references tbl_team(id),
    external_id varchar(64) not null,
    created_by uuid not null references tbl_user(id),
    created_at timestamp not null,
    updated_at timestamp not null,
    constraint uk_aws_connection_team unique (team_id),
    constraint uk_aws_connection_external_id unique (external_id)
);
-- +goose StatementEnd
