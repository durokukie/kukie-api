-- Flyway V6__Normalize_user_email.sql 본문을 그대로 옮기고 goose 표시만 붙였다 (kukie-server 57d8b56). 본문은 고치지 않는다.
-- +goose Up
-- +goose StatementBegin
update tbl_user set email = lower(trim(email)) where email <> lower(trim(email));
-- +goose StatementEnd
