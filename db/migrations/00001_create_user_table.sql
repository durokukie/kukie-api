-- Flyway V1__Create_user_table.sql 본문을 그대로 옮기고 goose 표시만 붙였다 (kukie-server 57d8b56). 본문은 고치지 않는다.
-- +goose Up
-- +goose StatementBegin
create table tbl_user(
    id uuid primary key,
    name varchar(50) not null,
    email varchar(255) not null unique,
    password varchar(255) not null,
    created_at timestamp not null,
    updated_at timestamp not null
)
-- +goose StatementEnd
