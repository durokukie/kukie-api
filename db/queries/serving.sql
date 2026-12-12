-- 서빙: 초대·키·카운터 주소·커넥터 자격·사용량 (Kotlin serving 패키지의 저장소와 Postgres* 클래스)

-- name: InsertServingAccess :one
insert into tbl_serving_access (id, cluster_id, email, invited_by, user_id, status, invitation_expires_at, created_at, updated_at)
values ($1, $2, $3, $4, null, 'PENDING', $5, $6, $6)
returning *;

-- name: GetServingAccess :one
select * from tbl_serving_access where id = $1;

-- name: GetServingAccessClusterID :one
select cluster_id from tbl_serving_access where id = $1;

-- name: GetLiveServingAccess :one
-- Kotlin findByClusterIdAndEmailAndStatusIn(PENDING, ACTIVE). 유일 색인이 하나만 남긴다.
select * from tbl_serving_access where cluster_id = $1 and email = $2 and status in ('PENDING', 'ACTIVE');

-- name: SetServingAccessStatus :exec
update tbl_serving_access set status = $2, user_id = $3, updated_at = $4 where id = $1;

-- name: ListServingAccessesByCluster :many
select * from tbl_serving_access where cluster_id = $1 order by created_at desc, id desc limit $2 offset $3;

-- name: CountServingAccessesByCluster :one
select count(*) from tbl_serving_access where cluster_id = $1;

-- name: ListMyServingClusters :many
-- Kotlin GetMyServingClustersService: 내 ACTIVE 권한을 최근 것부터, 클러스터·팀이 있는 것만
select a.id as access_id, c.id as cluster_id, c.name as cluster_name, t.name as provider_name
from tbl_serving_access a join tbl_cluster c on c.id = a.cluster_id join tbl_team t on t.id = c.team_id
where a.user_id = $1 and a.status = 'ACTIVE'
order by a.created_at desc;

-- name: ListMyServingInvitations :many
-- Kotlin GetMyServingInvitationsService: 내 이메일로 온 만료 전 PENDING 초대
select a.id, c.id as cluster_id, c.name as cluster_name, t.name as provider_name, a.invitation_expires_at
from tbl_serving_access a join tbl_cluster c on c.id = a.cluster_id join tbl_team t on t.id = c.team_id
where a.email = $1 and a.status = 'PENDING' and a.invitation_expires_at > $2
order by a.created_at desc;

-- name: InsertServingAPIKey :one
insert into tbl_serving_api_key (id, access_id, name, token_hash, prefix, expires_at, revoked_at, created_at, updated_at)
values ($1, $2, $3, $4, $5, $6, null, $7, $7)
returning *;

-- name: GetServingAPIKeyByTokenHash :one
select * from tbl_serving_api_key where token_hash = $1;

-- name: GetServingAPIKeyInAccess :one
select * from tbl_serving_api_key where id = $1 and access_id = $2;

-- name: CountUsableServingAPIKeys :one
select count(*) from tbl_serving_api_key where access_id = $1 and revoked_at is null and expires_at > $2;

-- name: ListServingAPIKeys :many
select * from tbl_serving_api_key where access_id = $1 order by created_at desc, id desc limit $2 offset $3;

-- name: CountServingAPIKeys :one
select count(*) from tbl_serving_api_key where access_id = $1;

-- name: RevokeServingAPIKey :exec
update tbl_serving_api_key set revoked_at = $2, updated_at = $2 where id = $1 and revoked_at is null;

-- name: GetServingEndpoint :one
select * from tbl_serving_endpoint where cluster_id = $1;

-- name: InsertServingEndpoint :exec
insert into tbl_serving_endpoint (id, cluster_id, base_url, encrypted_token, models, created_at, updated_at)
values ($1, $2, $3, $4, $5, $6, $6);

-- name: UpdateServingEndpoint :exec
update tbl_serving_endpoint set base_url = $2, encrypted_token = $3, models = $4, updated_at = $5 where cluster_id = $1;

-- name: DeleteServingEndpoint :exec
delete from tbl_serving_endpoint where cluster_id = $1;

-- name: LockConnectorCapacity :exec
select pg_advisory_xact_lock(hashtext('kukie.connector.registration')::bigint);

-- name: GetConnectorCredential :one
select * from tbl_connector_credential where cluster_id = $1;

-- name: GetConnectorCredentialForUpdate :one
select * from tbl_connector_credential where cluster_id = $1 for update;

-- name: ListActiveConnectorCredentials :many
select * from tbl_connector_credential where expires_at > $1 order by cluster_id limit 257;

-- name: SaveConnectorCredential :exec
insert into tbl_connector_credential (cluster_id, token_hash, models, expires_at, previous_token_hash, previous_expires_at, rotated_at, created_at, updated_at)
values ($1, $2, $3, $4, $5, $6, $7, $8, $8)
on conflict (cluster_id) do update set token_hash = excluded.token_hash, models = excluded.models, expires_at = excluded.expires_at,
    previous_token_hash = excluded.previous_token_hash, previous_expires_at = excluded.previous_expires_at,
    rotated_at = excluded.rotated_at, updated_at = excluded.updated_at;

-- name: RevokeConnectorCredential :exec
update tbl_connector_credential set expires_at = $2, previous_token_hash = null, previous_expires_at = null, rotated_at = null, updated_at = $2
where cluster_id = $1;

-- name: GetConnectorModelStatus :one
select * from tbl_connector_model_status where cluster_id = $1;

-- name: SaveConnectorModelStatus :exec
-- 회전·폐기된 자격의 보고는 경쟁 중에도 받지 않는다 (Kotlin PostgresConnectorModelStatuses.save)
insert into tbl_connector_model_status (cluster_id, token_hash, connected, checked_at, received_at, ready_models)
select cluster_id, token_hash, sqlc.arg(connected)::boolean, sqlc.narg(checked_at)::timestamp, sqlc.arg(received_at)::timestamp, sqlc.arg(ready_models)::jsonb
from tbl_connector_credential
where cluster_id = sqlc.arg(cluster_id)::uuid and token_hash = sqlc.arg(token_hash)::text and expires_at > sqlc.arg(received_at)::timestamp
on conflict (cluster_id) do update set token_hash = excluded.token_hash, connected = excluded.connected,
    checked_at = excluded.checked_at, received_at = excluded.received_at, ready_models = excluded.ready_models;

-- name: ListDisabledServingModels :many
select model from tbl_serving_disabled_model where cluster_id = $1;

-- name: EnableServingModel :exec
delete from tbl_serving_disabled_model where cluster_id = $1 and model = $2;

-- name: DisableServingModel :exec
insert into tbl_serving_disabled_model (cluster_id, model, updated_at) values ($1, $2, $3)
on conflict (cluster_id, model) do update set updated_at = excluded.updated_at;

-- name: ListUsableGatewayKeys :many
-- 지금 쓸 수 있는 키(폐기 X, 만료 전, access ACTIVE + 사용자 있음) (Kotlin PostgresGatewayKeySnapshots)
select k.id as key_id, k.token_hash, k.expires_at, a.cluster_id
from tbl_serving_api_key k join tbl_serving_access a on a.id = k.access_id
where k.revoked_at is null and k.expires_at > $1 and a.status = 'ACTIVE' and a.user_id is not null
order by k.id limit $2;

-- name: ListServingKeyIdentities :many
-- 폐기·만료와 관계없이 키의 access·cluster·user. 사용자가 없는 access 의 키는 빠진다.
select k.id as key_id, a.id as access_id, a.cluster_id, a.user_id::uuid as user_id
from tbl_serving_api_key k join tbl_serving_access a on a.id = k.access_id
where k.id = any(sqlc.arg(key_ids)::uuid[]) and a.user_id is not null;

-- name: BeginServingUsage :exec
insert into tbl_serving_usage (id, key_id, access_id, cluster_id, user_id, model, started_at, deadline_at, outcome, usage_missing, created_at, updated_at)
values ($1, $2, $3, $4, $5, $6, $7, $8, 'IN_PROGRESS', $9, $7, $7);

-- name: CompleteServingUsage :exec
update tbl_serving_usage set finished_at = $2, updated_at = $2, duration_millis = $3, http_status = $4, wire_status = $5,
    outcome = $6, input_tokens = $7, output_tokens = $8, usage_missing = $9
where id = $1 and key_id = $10 and access_id = $11 and cluster_id = $12 and user_id = $13 and outcome = 'IN_PROGRESS';

-- name: InsertFinishedServingUsage :exec
insert into tbl_serving_usage (id, key_id, access_id, cluster_id, user_id, model, started_at, deadline_at, finished_at,
    duration_millis, http_status, wire_status, outcome, input_tokens, output_tokens, usage_missing, created_at, updated_at, ttfb_millis)
values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $17, $18)
on conflict (id) do nothing;

-- name: InsertServingRejection :exec
insert into tbl_serving_rejection (id, key_id, access_id, cluster_id, user_id, model, reason, minute, count, created_at)
values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
on conflict (id) do nothing;

-- name: InterruptStaleServingUsage :exec
-- 매시 정각 정리 (Kotlin ServingUsageMaintenance)
update tbl_serving_usage set outcome = 'INTERRUPTED', usage_missing = (model is not null), updated_at = $1 where outcome = 'IN_PROGRESS' and deadline_at <= $1;

-- name: DeleteOldServingUsage :exec
delete from tbl_serving_usage where started_at < $1;

-- name: DeleteOldServingRejections :exec
delete from tbl_serving_rejection where minute < $1;

-- name: ServingUsageTotals :one
-- last_recorded 는 기록이 없으면(requests = 0) epoch 다.
-- Kotlin PostgresServingUsageQueries.query 의 합계. user 를 주면 그 사용자 것만.
select count(*) as requests,
    count(*) filter (where effective_outcome = 'COMPLETED') as completed,
    count(*) filter (where effective_outcome not in ('COMPLETED','IN_PROGRESS')) as failed,
    count(*) filter (where effective_outcome = 'IN_PROGRESS') as in_progress,
    coalesce(sum(input_tokens),0)::bigint as input_tokens, coalesce(sum(output_tokens),0)::bigint as output_tokens,
    count(*) filter (where model is not null and (usage_missing or effective_outcome <> 'COMPLETED')) as missing_usage,
    coalesce(max(coalesce(finished_at, started_at)), 'epoch'::timestamp)::timestamp as last_recorded
from (select *, case when outcome = 'IN_PROGRESS' and deadline_at <= sqlc.arg(now)::timestamp then 'INTERRUPTED' else outcome end as effective_outcome
    from tbl_serving_usage where cluster_id = sqlc.arg(cluster_id)::uuid and started_at >= sqlc.arg(from_at)::timestamp and started_at < sqlc.arg(until_at)::timestamp
    and (sqlc.narg(user_id)::uuid is null or user_id = sqlc.narg(user_id)::uuid)) u;

-- name: ServingUsageByDay :many
select cast(started_at as date)::text as group_id, count(*) as requests,
    count(*) filter (where effective_outcome = 'COMPLETED') as completed,
    count(*) filter (where effective_outcome not in ('COMPLETED','IN_PROGRESS')) as failed,
    count(*) filter (where effective_outcome = 'IN_PROGRESS') as in_progress,
    coalesce(sum(input_tokens),0)::bigint as input_tokens, coalesce(sum(output_tokens),0)::bigint as output_tokens,
    count(*) filter (where model is not null and (usage_missing or effective_outcome <> 'COMPLETED')) as missing_usage
from (select *, case when outcome = 'IN_PROGRESS' and deadline_at <= sqlc.arg(now)::timestamp then 'INTERRUPTED' else outcome end as effective_outcome
    from tbl_serving_usage where cluster_id = sqlc.arg(cluster_id)::uuid and started_at >= sqlc.arg(from_at)::timestamp and started_at < sqlc.arg(until_at)::timestamp
    and (sqlc.narg(user_id)::uuid is null or user_id = sqlc.narg(user_id)::uuid)) u
group by cast(started_at as date) order by cast(started_at as date);

-- name: ServingUsageByKey :many
select key_id::text as group_id, count(*) as requests,
    count(*) filter (where effective_outcome = 'COMPLETED') as completed,
    count(*) filter (where effective_outcome not in ('COMPLETED','IN_PROGRESS')) as failed,
    count(*) filter (where effective_outcome = 'IN_PROGRESS') as in_progress,
    coalesce(sum(input_tokens),0)::bigint as input_tokens, coalesce(sum(output_tokens),0)::bigint as output_tokens,
    count(*) filter (where model is not null and (usage_missing or effective_outcome <> 'COMPLETED')) as missing_usage
from (select *, case when outcome = 'IN_PROGRESS' and deadline_at <= sqlc.arg(now)::timestamp then 'INTERRUPTED' else outcome end as effective_outcome
    from tbl_serving_usage where cluster_id = sqlc.arg(cluster_id)::uuid and started_at >= sqlc.arg(from_at)::timestamp and started_at < sqlc.arg(until_at)::timestamp
    and (sqlc.narg(user_id)::uuid is null or user_id = sqlc.narg(user_id)::uuid)) u
group by key_id order by key_id;

-- name: ServingUsageByModel :many
select coalesce(model, '[models]')::text as group_id, count(*) as requests,
    count(*) filter (where effective_outcome = 'COMPLETED') as completed,
    count(*) filter (where effective_outcome not in ('COMPLETED','IN_PROGRESS')) as failed,
    count(*) filter (where effective_outcome = 'IN_PROGRESS') as in_progress,
    coalesce(sum(input_tokens),0)::bigint as input_tokens, coalesce(sum(output_tokens),0)::bigint as output_tokens,
    count(*) filter (where model is not null and (usage_missing or effective_outcome <> 'COMPLETED')) as missing_usage
from (select *, case when outcome = 'IN_PROGRESS' and deadline_at <= sqlc.arg(now)::timestamp then 'INTERRUPTED' else outcome end as effective_outcome
    from tbl_serving_usage where cluster_id = sqlc.arg(cluster_id)::uuid and started_at >= sqlc.arg(from_at)::timestamp and started_at < sqlc.arg(until_at)::timestamp
    and (sqlc.narg(user_id)::uuid is null or user_id = sqlc.narg(user_id)::uuid)) u
group by coalesce(model, '[models]') order by coalesce(model, '[models]');

-- name: ServingUsageByUser :many
select user_id::text as group_id, count(*) as requests,
    count(*) filter (where effective_outcome = 'COMPLETED') as completed,
    count(*) filter (where effective_outcome not in ('COMPLETED','IN_PROGRESS')) as failed,
    count(*) filter (where effective_outcome = 'IN_PROGRESS') as in_progress,
    coalesce(sum(input_tokens),0)::bigint as input_tokens, coalesce(sum(output_tokens),0)::bigint as output_tokens,
    count(*) filter (where model is not null and (usage_missing or effective_outcome <> 'COMPLETED')) as missing_usage
from (select *, case when outcome = 'IN_PROGRESS' and deadline_at <= sqlc.arg(now)::timestamp then 'INTERRUPTED' else outcome end as effective_outcome
    from tbl_serving_usage where cluster_id = sqlc.arg(cluster_id)::uuid and started_at >= sqlc.arg(from_at)::timestamp and started_at < sqlc.arg(until_at)::timestamp
    and (sqlc.narg(user_id)::uuid is null or user_id = sqlc.narg(user_id)::uuid)) u
group by user_id order by user_id;

-- name: ServingOverviewModels :many
-- Kotlin PostgresServingUsageQueries.overview: 최근 24시간에 나온 모델 (사용량 + 거절)
select model::text from tbl_serving_usage where cluster_id = sqlc.arg(cluster_id)::uuid and started_at >= sqlc.arg(from_at)::timestamp and started_at < sqlc.arg(until_at)::timestamp and model is not null
union select model::text from tbl_serving_rejection where cluster_id = sqlc.arg(cluster_id)::uuid and minute >= sqlc.arg(from_at)::timestamp and minute < sqlc.arg(until_at)::timestamp and model is not null
order by 1;

-- name: ServingOverviewRejections :many
select reason, sum(count)::bigint as count
from (select * from tbl_serving_rejection where cluster_id = sqlc.arg(cluster_id)::uuid and minute >= sqlc.arg(from_at)::timestamp and minute < sqlc.arg(until_at)::timestamp
    and (sqlc.narg(model)::text is null or model = sqlc.narg(model)::text)) r
group by reason order by count desc, reason;

-- name: ServingOverviewTotals :one
-- 값이 없는 백분위수는 -1 로 준다 (sqlc 가 null 을 모르는 식이라). 시간은 0 이상이다.
select count(*) as requests,
    count(*) filter (where effective_outcome = 'COMPLETED') as completed,
    count(*) filter (where effective_outcome not in ('COMPLETED','IN_PROGRESS')) as failed,
    count(*) filter (where effective_outcome = 'IN_PROGRESS') as in_progress,
    coalesce(percentile_cont(0.5) within group (order by duration_millis) filter (where finished_at is not null), -1)::float8 as duration_p50,
    coalesce(percentile_cont(0.95) within group (order by duration_millis) filter (where finished_at is not null), -1)::float8 as duration_p95,
    coalesce(percentile_cont(0.5) within group (order by ttfb_millis), -1)::float8 as ttfb_p50,
    coalesce(percentile_cont(0.95) within group (order by ttfb_millis), -1)::float8 as ttfb_p95,
    coalesce(sum(input_tokens),0)::bigint as input_tokens, coalesce(sum(output_tokens),0)::bigint as output_tokens
from (select *, case when outcome = 'IN_PROGRESS' and deadline_at <= sqlc.arg(now)::timestamp then 'INTERRUPTED' else outcome end as effective_outcome
    from tbl_serving_usage where cluster_id = sqlc.arg(cluster_id)::uuid and started_at >= sqlc.arg(from_at)::timestamp and started_at < sqlc.arg(until_at)::timestamp
    and (sqlc.narg(model)::text is null or model = sqlc.narg(model)::text)) u;

-- name: ServingOverviewHourly :many
select h.hour::timestamp as hour, coalesce(u.requests,0)::bigint as requests, coalesce(u.failed,0)::bigint as failed,
    coalesce(r.rejected,0)::bigint as rejected, coalesce(u.ttfb_p95, -1)::float8 as ttfb_p95
from generate_series(sqlc.arg(from_at)::timestamp, sqlc.arg(last_at)::timestamp, interval '1 hour') as h(hour)
left join (select date_trunc('hour', started_at) as hour, count(*) as requests,
        count(*) filter (where effective_outcome not in ('COMPLETED','IN_PROGRESS')) as failed,
        coalesce(percentile_cont(0.95) within group (order by ttfb_millis), -1)::float8 as ttfb_p95
    from (select *, case when outcome = 'IN_PROGRESS' and deadline_at <= sqlc.arg(now)::timestamp then 'INTERRUPTED' else outcome end as effective_outcome
        from tbl_serving_usage where cluster_id = sqlc.arg(cluster_id)::uuid and started_at >= sqlc.arg(from_at)::timestamp and started_at < sqlc.arg(until_at)::timestamp
        and (sqlc.narg(model)::text is null or model = sqlc.narg(model)::text)) u0 group by 1) u on u.hour = h.hour
left join (select date_trunc('hour', minute) as hour, sum(count) as rejected
    from tbl_serving_rejection where cluster_id = sqlc.arg(cluster_id)::uuid and minute >= sqlc.arg(from_at)::timestamp and minute < sqlc.arg(until_at)::timestamp
        and (sqlc.narg(model)::text is null or model = sqlc.narg(model)::text) group by 1) r on r.hour = h.hour
order by h.hour;

-- name: ServingOverviewRecent :many
select u.started_at, u.model, u.effective_outcome::text as outcome, u.http_status, u.duration_millis, u.ttfb_millis, u.input_tokens, u.output_tokens, usr.email
from (select *, case when outcome = 'IN_PROGRESS' and deadline_at <= sqlc.arg(now)::timestamp then 'INTERRUPTED' else outcome end as effective_outcome
    from tbl_serving_usage where cluster_id = sqlc.arg(cluster_id)::uuid and started_at >= sqlc.arg(from_at)::timestamp and started_at < sqlc.arg(until_at)::timestamp
    and (sqlc.narg(model)::text is null or model = sqlc.narg(model)::text)) u
join tbl_user usr on usr.id = u.user_id
order by u.started_at desc, u.id desc limit 20;
