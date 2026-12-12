-- GitHub App 설치와 매니페스트 레포 (Kotlin gitops)

-- name: GetGitHubInstallation :one
select * from tbl_github_installation where installation_id = $1;

-- name: ListGitHubInstallationsByTeam :many
select * from tbl_github_installation where team_id = $1 order by created_at;

-- name: CreateGitHubInstallation :one
insert into tbl_github_installation (id, team_id, installation_id, account_login, account_type, repository_selection,
                                     repositories, suspended, installed_by, created_at, updated_at)
values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $10)
returning *;

-- name: RefreshGitHubInstallation :one
update tbl_github_installation set
    account_login = $2, account_type = $3, repository_selection = $4, repositories = $5, suspended = $6, updated_at = $7
where id = $1
returning *;

-- name: GetGitHubInstallRequest :one
select * from tbl_github_install_request where team_id = $1;

-- name: SaveGitHubInstallRequest :exec
insert into tbl_github_install_request (team_id, requested_by, requested_at) values ($1, $2, $3)
on conflict (team_id) do update set requested_by = excluded.requested_by, requested_at = excluded.requested_at;

-- name: DeleteGitHubInstallRequest :exec
delete from tbl_github_install_request where team_id = $1;
