package modelcatalog

import (
	"context"
	"net/http"
	"regexp"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/durokukie/kukie-api/internal/apperr"
	"github.com/durokukie/kukie-api/internal/auth"
	"github.com/durokukie/kukie-api/internal/cluster"
	"github.com/durokukie/kukie-api/internal/httpapi"
	"github.com/durokukie/kukie-api/internal/validate"
)

// Handler 는 /gpu/model-candidates 와 /clusters/{clusterId}/gpu/model-favorites 다
// (Kotlin ModelCandidateController·ModelFavoriteController). 모두 로그인해야 한다.
type Handler struct {
	svc   *Service
	authn *auth.Authenticator
}

// NewHandler 를 만든다.
func NewHandler(svc *Service, authn *auth.Authenticator) *Handler {
	return &Handler{svc: svc, authn: authn}
}

// ModelFavoriteRequest 의 검사 (Kotlin @Size·@Pattern)
var modelPattern = regexp.MustCompile(cluster.ModelPattern)

const (
	msgModelSize    = "모델 이름은 3자 이상 200자 이하여야 합니다."
	msgModelPattern = "모델은 허깅페이스의 조직/이름 형식이어야 합니다."
)

type favoriteInput struct {
	cluster.ClusterPath
	// 모델 id 에 / 가 있어 경로가 아니라 본문으로 받는다
	Body struct {
		_     struct{} `json:"-" additionalProperties:"true"`
		Model string   `json:"model" doc:"허깅페이스 org/name (3~200자)"`
	}
}

type candidatesOutput struct{ Body CandidatesResponse }
type favoritesOutput struct{ Body FavoritesResponse }

// Register 는 작업 다섯 개를 올린다.
func (h *Handler) Register(api huma.API) {
	mw := huma.Middlewares{h.authn.Required(api)}
	op := func(id, method, path, summary string) huma.Operation {
		return huma.Operation{OperationID: id, Method: method, Path: path, Summary: summary, Tags: []string{"gpu"},
			Security: httpapi.Authenticated, Middlewares: mw}
	}
	huma.Register(api, op("get-model-candidates", http.MethodGet, "/gpu/model-candidates",
		"저장된 모델 후보 (허깅페이스를 부르지 않는다). 아직 갱신한 적이 없으면 generatedAt 이 null"), h.candidates)
	huma.Register(api, op("refresh-model-candidates", http.MethodPost, "/gpu/model-candidates/refresh",
		"허깅페이스에서 후보를 다시 모은다 (어느 팀이든 관리자). 성공하면 1분 동안 다시 못 부른다"), h.refresh)
	huma.Register(api, op("get-model-favorites", http.MethodGet, "/clusters/{clusterId}/gpu/model-favorites",
		"클러스터의 즐겨찾기 모델 (넣은 순서)"), h.favorites)
	huma.Register(api, op("add-model-favorite", http.MethodPut, "/clusters/{clusterId}/gpu/model-favorites",
		"즐겨찾기에 넣기 (팀 관리자). 이미 있으면 그대로"), h.add)
	huma.Register(api, op("remove-model-favorite", http.MethodDelete, "/clusters/{clusterId}/gpu/model-favorites",
		"즐겨찾기에서 빼기 (팀 관리자). 없어도 성공"), h.remove)
}

func me(ctx context.Context) (uuid.UUID, error) {
	sub, ok := auth.UserFrom(ctx)
	if !ok {
		return uuid.Nil, auth.ErrUnauthorized
	}
	return sub.UserID, nil
}

func (h *Handler) candidates(ctx context.Context, _ *struct{}) (*candidatesOutput, error) {
	res, err := h.svc.Candidates(ctx)
	return &candidatesOutput{Body: res}, err
}

func (h *Handler) refresh(ctx context.Context, _ *struct{}) (*candidatesOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	res, err := h.svc.Refresh(ctx, userID)
	return &candidatesOutput{Body: res}, err
}

func (h *Handler) favorites(ctx context.Context, in *cluster.ClusterPath) (*favoritesOutput, error) {
	userID, clusterID, err := pathIDs(ctx, in.ClusterID)
	if err != nil {
		return nil, err
	}
	res, err := h.svc.Favorites(ctx, clusterID, userID)
	return &favoritesOutput{Body: res}, err
}

func (h *Handler) add(ctx context.Context, in *favoriteInput) (*favoritesOutput, error) {
	userID, clusterID, err := favoriteIDs(ctx, in)
	if err != nil {
		return nil, err
	}
	res, err := h.svc.AddFavorite(ctx, clusterID, userID, in.Body.Model)
	return &favoritesOutput{Body: res}, err
}

func (h *Handler) remove(ctx context.Context, in *favoriteInput) (*favoritesOutput, error) {
	userID, clusterID, err := favoriteIDs(ctx, in)
	if err != nil {
		return nil, err
	}
	res, err := h.svc.RemoveFavorite(ctx, clusterID, userID, in.Body.Model)
	return &favoritesOutput{Body: res}, err
}

func favoriteIDs(ctx context.Context, in *favoriteInput) (uuid.UUID, uuid.UUID, error) {
	userID, clusterID, err := pathIDs(ctx, in.ClusterID)
	if err != nil {
		return uuid.Nil, uuid.Nil, err
	}
	return userID, clusterID, validate.First(sized(in.Body.Model), validate.Matches(in.Body.Model, modelPattern, msgModelPattern))
}

func pathIDs(ctx context.Context, clusterID string) (uuid.UUID, uuid.UUID, error) {
	userID, err := me(ctx)
	if err != nil {
		return uuid.Nil, uuid.Nil, err
	}
	id, err := uuid.Parse(clusterID)
	if err != nil {
		return uuid.Nil, uuid.Nil, apperr.BadRequest
	}
	return userID, id, nil
}

// sized 는 @Size(min = 3, max = 200, message = …) 다.
func sized(model string) validate.Check {
	if validate.Size(model, 3, 200) != "" {
		return msgModelSize
	}
	return ""
}
