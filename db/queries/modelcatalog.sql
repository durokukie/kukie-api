-- GPU 화면의 모델 후보와 클러스터별 즐겨찾기 (Kotlin ModelCandidateRepository·ModelFavoriteRepository)

-- name: ListModelCandidates :many
select * from tbl_model_candidate order by display_order;

-- name: DeleteModelCandidate :exec
delete from tbl_model_candidate where id = $1;

-- name: InsertModelCandidate :exec
insert into tbl_model_candidate (id, model_id, params_b, size_gb, weight_gb, architecture, license, license_note, vllm_support, gated,
                                 fits_gpus, likes, registered_on, display_order, collected_at, previous_collected_at, created_at, updated_at)
values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, null, $16, $16);

-- name: RefreshModelCandidate :exec
-- Kotlin ModelCandidate.refresh: 이전 수집 시각을 남기고 덮어쓴다.
update tbl_model_candidate
set params_b = $2, size_gb = $3, weight_gb = $4, architecture = $5, license = $6, license_note = $7, vllm_support = $8, gated = $9,
    fits_gpus = $10, likes = $11, registered_on = $12, display_order = $13, previous_collected_at = collected_at, collected_at = $14,
    updated_at = $15
where id = $1;

-- name: ListModelFavorites :many
select model_id from tbl_model_favorite where cluster_id = $1 order by created_at;

-- name: ListFavoriteModelIDs :many
-- 어느 클러스터든 즐겨찾기한 모델, 최근에 넣은 것부터 (Kotlin findAllModelIds)
select model_id from tbl_model_favorite group by model_id order by max(created_at) desc, model_id;

-- name: InsertModelFavoriteIfAbsent :exec
-- 같은 클러스터·모델을 동시에 넣어도 유일 제약에 걸려 실패하지 않게 DB 에서 한 번에 넣는다 (Kotlin insertIfAbsent)
insert into tbl_model_favorite (id, cluster_id, model_id, created_by, created_at, updated_at)
values ($1, $2, $3, $4, now() at time zone 'utc', now() at time zone 'utc')
on conflict (cluster_id, model_id) do nothing;

-- name: DeleteModelFavorite :exec
delete from tbl_model_favorite where cluster_id = $1 and model_id = $2;
