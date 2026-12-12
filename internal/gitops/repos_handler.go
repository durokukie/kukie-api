package gitops

import (
	"context"
	"net/http"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/durokukie/kukie-api/internal/apperr"
	"github.com/durokukie/kukie-api/internal/auth"
	"github.com/durokukie/kukie-api/internal/httpapi"
	"github.com/durokukie/kukie-api/internal/validate"
)

// ReposHandler 는 /clusters/{clusterId}/manifest-repos 와 에이전트용 /internal/clusters/{clusterId}/manifest-repos 다.
type ReposHandler struct {
	svc      *Service
	authn    *auth.Authenticator
	internal *auth.InternalGuard
}

// NewReposHandler 를 만든다.
func NewReposHandler(svc *Service, authn *auth.Authenticator, internal *auth.InternalGuard) *ReposHandler {
	return &ReposHandler{svc: svc, authn: authn, internal: internal}
}

// ClusterPath 는 {clusterId} 경로다.
type ClusterPath struct {
	ClusterID string `path:"clusterId" format:"uuid"`
}

type connectInput struct {
	ClusterPath
	Body struct {
		_   struct{} `json:"-" additionalProperties:"true"`
		URL string   `json:"url" doc:"https://github.com/owner/repo, git@github.com:owner/repo.git, owner/repo …"`
	}
}

type disconnectInput struct {
	ClusterPath
	RepoID string `path:"repoId" format:"uuid"`
}

type tokenInput struct {
	ClusterPath
	Body struct {
		_          struct{} `json:"-" additionalProperties:"true"`
		Repository string   `json:"repository" doc:"owner/repo 또는 ArgoCD repoURL 그대로"`
	}
}

type (
	reposOutput   struct{ Body []RepoResponse }
	connectOutput struct {
		Status int
		Body   RepoResponse
	}
	tokenOutput struct{ Body TokenResponse }
)

// Register 는 경로를 올린다.
func (h *ReposHandler) Register(api huma.API) {
	user := huma.Middlewares{h.authn.Required(api)}
	agent := huma.Middlewares{h.internal.Required(api)}
	const path = "/clusters/{clusterId}/manifest-repos"
	reg := func(id, method, p, summary string, mw huma.Middlewares, security []map[string][]string, status int) huma.Operation {
		tag := "gitops"
		if strings.HasPrefix(p, "/internal") {
			tag = "internal"
		}
		return huma.Operation{OperationID: id, Method: method, Path: p, Summary: summary, Tags: []string{tag},
			Security: security, Middlewares: mw, DefaultStatus: status}
	}
	huma.Register(api, reg("get-manifest-repos", http.MethodGet, path, "클러스터의 매니페스트 레포 연결 (팀원)", user, httpapi.Authenticated, 0), h.list)
	huma.Register(api, reg("connect-manifest-repo", http.MethodPost, path, "레포 잇기 (팀 관리자. 새로 이으면 201, 이미 있으면 200)", user, httpapi.Authenticated, 0), h.connect)
	huma.Register(api, reg("disconnect-manifest-repo", http.MethodDelete, path+"/{repoId}", "레포 연결 끊기 (팀 관리자)", user, httpapi.Authenticated, http.StatusNoContent), h.disconnect)
	huma.Register(api, reg("get-cluster-manifest-repos", http.MethodGet, "/internal"+path, "에이전트용 레포 연결", agent, httpapi.Internal, 0), h.clusterRepos)
	huma.Register(api, reg("issue-repo-token", http.MethodPost, "/internal"+path+"/token", "연결된 레포 하나로 좁힌 1시간짜리 설치 토큰", agent, httpapi.Internal, 0), h.token)
}

func parseID(s string) (uuid.UUID, error) {
	id, err := uuid.Parse(s)
	if err != nil {
		return uuid.Nil, apperr.BadRequest
	}
	return id, nil
}

func userOf(ctx context.Context) (uuid.UUID, error) {
	sub, ok := auth.UserFrom(ctx)
	if !ok {
		return uuid.Nil, auth.ErrUnauthorized
	}
	return sub.UserID, nil
}

func (h *ReposHandler) list(ctx context.Context, in *ClusterPath) (*reposOutput, error) {
	userID, err := userOf(ctx)
	if err != nil {
		return nil, err
	}
	clusterID, err := parseID(in.ClusterID)
	if err != nil {
		return nil, err
	}
	out, err := h.svc.Repos(ctx, clusterID, userID)
	return &reposOutput{Body: out}, err
}

func (h *ReposHandler) connect(ctx context.Context, in *connectInput) (*connectOutput, error) {
	userID, err := userOf(ctx)
	if err != nil {
		return nil, err
	}
	clusterID, err := parseID(in.ClusterID)
	if err != nil {
		return nil, err
	}
	if err := validate.First(validate.NotBlank(in.Body.URL)); err != nil {
		return nil, err
	}
	repo, err := ParseRepoName(in.Body.URL)
	if err != nil {
		return nil, err
	}
	out, created, err := h.svc.Connect(ctx, clusterID, userID, repo)
	if err != nil {
		return nil, err
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	return &connectOutput{Status: status, Body: out}, nil
}

func (h *ReposHandler) disconnect(ctx context.Context, in *disconnectInput) (*struct{}, error) {
	userID, err := userOf(ctx)
	if err != nil {
		return nil, err
	}
	clusterID, err := parseID(in.ClusterID)
	if err != nil {
		return nil, err
	}
	repoID, err := parseID(in.RepoID)
	if err != nil {
		return nil, err
	}
	return nil, h.svc.Disconnect(ctx, clusterID, repoID, userID)
}

func (h *ReposHandler) clusterRepos(ctx context.Context, in *ClusterPath) (*reposOutput, error) {
	clusterID, err := parseID(in.ClusterID)
	if err != nil {
		return nil, err
	}
	out, err := h.svc.ClusterRepos(ctx, clusterID)
	return &reposOutput{Body: out}, err
}

func (h *ReposHandler) token(ctx context.Context, in *tokenInput) (*tokenOutput, error) {
	clusterID, err := parseID(in.ClusterID)
	if err != nil {
		return nil, err
	}
	if err := validate.First(validate.NotBlank(in.Body.Repository)); err != nil {
		return nil, err
	}
	repo, err := ParseRepoName(in.Body.Repository)
	if err != nil {
		return nil, err
	}
	out, err := h.svc.IssueToken(ctx, clusterID, repo)
	return &tokenOutput{Body: out}, err
}
