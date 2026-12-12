package gitops

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/durokukie/kukie-api/internal/cluster"
	"github.com/durokukie/kukie-api/internal/jsontime"
	"github.com/durokukie/kukie-api/internal/store"
)

// 클러스터의 ArgoCD 가 보는 매니페스트 레포 연결 (Kotlin ConnectManifestRepoService 등).
// 레포는 이름이 바뀌어도 따라가도록 GitHub 레포 id 로도 잡는다.

// RepoResponse 는 Kotlin ManifestRepoResponse 다.
type RepoResponse struct {
	ID             uuid.UUID         `json:"id"`
	ClusterID      uuid.UUID         `json:"clusterId"`
	Repository     string            `json:"repository" doc:"정규화한 소문자 owner/repo"`
	RepositoryID   int64             `json:"repositoryId"`
	InstallationID int64             `json:"installationId"`
	ConnectedBy    uuid.UUID         `json:"connectedBy"`
	ConnectedAt    jsontime.DateTime `json:"connectedAt"`
}

func repoResponse(r store.TblManifestRepo) RepoResponse {
	return RepoResponse{ID: r.ID, ClusterID: r.ClusterID, Repository: r.FullName, RepositoryID: r.RepositoryID,
		InstallationID: r.InstallationID, ConnectedBy: r.ConnectedBy, ConnectedAt: jsontime.At(r.CreatedAt)}
}

func repoResponses(rs []store.TblManifestRepo) []RepoResponse {
	out := make([]RepoResponse, len(rs))
	for i, r := range rs {
		out[i] = repoResponse(r)
	}
	return out
}

// Repos 는 클러스터의 레포 연결이다. 팀원이면 본다.
func (s *Service) Repos(ctx context.Context, clusterID, userID uuid.UUID) ([]RepoResponse, error) {
	q := store.New(s.db)
	c, err := cluster.Readable(ctx, q, clusterID, userID)
	if err != nil {
		return nil, err
	}
	rows, err := q.ListManifestReposByCluster(ctx, c.ID)
	return repoResponses(rows), err
}

// Connect 는 클러스터에 레포를 잇는다 (팀 관리자). 이 팀에 묶인 우리 앱 설치가 그 레포를 볼 수 있어야 한다.
// 모양만 다른 같은 레포면 기존 연결을 준다 (created=false). GitHub 를 부르는 동안 DB 연결을 쥐지 않게 트랜잭션을 걸지 않는다.
func (s *Service) Connect(ctx context.Context, clusterID, userID uuid.UUID, repo RepoName) (RepoResponse, bool, error) {
	q := store.New(s.db)
	c, err := cluster.Writable(ctx, q, clusterID, userID)
	if err != nil {
		return RepoResponse{}, false, err
	}
	existing, err := q.GetManifestRepoByName(ctx, store.GetManifestRepoByNameParams{ClusterID: c.ID, FullName: repo.FullName()})
	if err == nil {
		return repoResponse(existing), false, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return RepoResponse{}, false, err
	}
	installationID, err := s.github.FindRepoInstallationID(ctx, repo)
	if err != nil {
		return RepoResponse{}, false, err
	}
	if installationID == 0 {
		return RepoResponse{}, false, ErrAppNotInstalled
	}
	installation, err := q.GetGitHubInstallation(ctx, installationID)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && installation.TeamID != c.TeamID) {
		return RepoResponse{}, false, ErrAppNotInstalled // 다른 팀에 묶였거나 아직 어느 팀에도 묶이지 않은 설치
	}
	if err != nil {
		return RepoResponse{}, false, err
	}
	// 레포 하나로 좁힌 토큰을 받아 보면 설치가 그 레포를 볼 수 있는지와 레포 id 를 한 번에 안다
	token, err := s.github.IssueRepoTokenByName(ctx, installationID, repo)
	if err != nil {
		return RepoResponse{}, false, err
	}
	row, err := q.CreateManifestRepo(ctx, store.CreateManifestRepoParams{
		ID: uuid.Must(uuid.NewV7()), TeamID: c.TeamID, ClusterID: c.ID, InstallationID: installationID,
		RepositoryID: token.RepositoryID, FullName: token.Repository.FullName(), ConnectedBy: userID, CreatedAt: s.now(),
	})
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "23505" {
		// 동시에 같은 레포를 이었거나, 이름이 바뀐 같은 레포가 이미 이어져 있다
		existing, err := q.GetManifestRepoByRepositoryID(ctx, store.GetManifestRepoByRepositoryIDParams{ClusterID: c.ID, RepositoryID: token.RepositoryID})
		if err != nil {
			return RepoResponse{}, false, err
		}
		return repoResponse(existing), false, nil
	}
	if err != nil {
		return RepoResponse{}, false, err
	}
	return repoResponse(row), true, nil
}

// Disconnect 는 연결을 끊는다 (팀 관리자). 그 순간부터 토큰 발급을 거부한다.
// 다른 클러스터가 같은 레포를 쓰지 않으면 서버가 들고 있던 토큰도 거둔다.
func (s *Service) Disconnect(ctx context.Context, clusterID, repoID, userID uuid.UUID) error {
	q := store.New(s.db)
	c, err := cluster.Writable(ctx, q, clusterID, userID)
	if err != nil {
		return err
	}
	repo, err := q.GetManifestRepo(ctx, store.GetManifestRepoParams{ID: repoID, ClusterID: c.ID})
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrRepoNotConnected
	}
	if err != nil {
		return err
	}
	if err := q.DeleteManifestRepo(ctx, repo.ID); err != nil {
		return err
	}
	used, err := q.ExistsManifestRepoForRepository(ctx, store.ExistsManifestRepoForRepositoryParams{
		InstallationID: repo.InstallationID, RepositoryID: repo.RepositoryID,
	})
	if err != nil {
		return err
	}
	if !used {
		s.github.RevokeRepoToken(ctx, repo.InstallationID, repo.RepositoryID)
	}
	return nil
}

// clusterOf 는 에이전트용으로 클러스터만 확인한다. 사용자 권한은 run 을 시작할 때 이미 보았다.
func clusterOf(ctx context.Context, q *store.Queries, clusterID uuid.UUID) (store.TblCluster, error) {
	c, err := q.GetCluster(ctx, clusterID)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, cluster.ErrNotFound
	}
	return c, err
}

// ClusterRepos 는 에이전트용 클러스터 레포 연결이다.
func (s *Service) ClusterRepos(ctx context.Context, clusterID uuid.UUID) ([]RepoResponse, error) {
	q := store.New(s.db)
	c, err := clusterOf(ctx, q, clusterID)
	if err != nil {
		return nil, err
	}
	rows, err := q.ListManifestReposByCluster(ctx, c.ID)
	return repoResponses(rows), err
}

// TokenResponse 는 Kotlin RepoTokenResponse 다. 토큰 값은 로그에 남기지 않는다.
type TokenResponse struct {
	Repository   string           `json:"repository"`
	RepositoryID int64            `json:"repositoryId"`
	Token        string           `json:"token"`
	ExpiresAt    jsontime.Instant `json:"expiresAt"`
}

// IssueToken 은 에이전트에게 연결된 레포 하나로만 범위를 좁힌 1시간짜리 설치 토큰을 준다. 연결이 없으면 거부한다.
func (s *Service) IssueToken(ctx context.Context, clusterID uuid.UUID, repo RepoName) (TokenResponse, error) {
	q := store.New(s.db)
	c, err := clusterOf(ctx, q, clusterID)
	if err != nil {
		return TokenResponse{}, err
	}
	connected, err := q.GetManifestRepoByName(ctx, store.GetManifestRepoByNameParams{ClusterID: c.ID, FullName: repo.FullName()})
	if errors.Is(err, pgx.ErrNoRows) {
		return TokenResponse{}, ErrRepoNotConnected
	}
	if err != nil {
		return TokenResponse{}, err
	}
	t, err := s.github.IssueRepoTokenByID(ctx, connected.InstallationID, connected.RepositoryID)
	if err != nil {
		return TokenResponse{}, err
	}
	return TokenResponse{Repository: t.Repository.FullName(), RepositoryID: t.RepositoryID, Token: t.Token,
		ExpiresAt: jsontime.InstantAt(t.ExpiresAt)}, nil
}
