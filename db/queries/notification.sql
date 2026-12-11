-- 알림 (Kotlin NotificationRepository)

-- name: CreateNotification :exec
insert into tbl_notification (id, user_id, kind, team_id, team_name, role, created_at, updated_at)
values ($1, $2, $3, $4, $5, $6, $7, $7);

-- name: ListNotificationsByUser :many
select * from tbl_notification where user_id = $1 order by created_at desc;

-- name: GetNotification :one
select * from tbl_notification where id = $1;

-- name: MarkNotificationRead :exec
-- 이미 읽은 알림을 다시 읽어도 처음 읽은 시각을 유지한다.
update tbl_notification set read_at = $2, updated_at = $2 where id = $1 and read_at is null;
