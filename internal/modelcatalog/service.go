package modelcatalog

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"sort"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	goredis "github.com/redis/go-redis/v9"

	"github.com/durokukie/kukie-api/internal/apperr"
	"github.com/durokukie/kukie-api/internal/cluster"
	"github.com/durokukie/kukie-api/internal/jsontime"
	"github.com/durokukie/kukie-api/internal/store"
	"github.com/durokukie/kukie-api/internal/team"
)

// 모델 후보 오류 (Kotlin ModelCatalogErrorCode)
var (
	ErrRefreshFailed = apperr.New(http.StatusBadGateway, "MODEL_CANDIDATES_REFRESH_FAILED",
		"허깅페이스에서 모델 후보를 가져오지 못했습니다. 저장된 목록은 그대로입니다. 잠시 뒤 다시 시도해 주세요.")
	ErrRefreshTooSoon = apperr.New(http.StatusTooManyRequests, "MODEL_CANDIDATES_REFRESH_TOO_SOON", "방금 갱신했습니다. 잠시 뒤 다시 시도해 주세요.")
)

const (
	// perAuthorLimit: 회사 목록 상위도 소형 모델이 많다. 2026-11-13(KST) 실제 목록에서 50개면 29곳 중 25곳이 크기 규칙을 지나 1개 이상 남았다
	perAuthorLimit = 50
	// perAuthor: 남은 후보마다 단건 API 를 더 부르므로 29곳 × 3 = 87번 안쪽으로 묶는다(한 번 약 0.3초)
	perAuthor = 3
	// maxFavoritesOffTheList 는 순위 밖 즐겨찾기를 따로 받는 수 상한이다. 넘으면 최근에 넣은 것부터 남기고 경고를 남긴다
	maxFavoritesOffTheList = 30
	refreshLockKey         = "model-candidate:refresh-lock"
)

// CandidatesResponse 는 Kotlin ModelCandidatesResponse 다.
type CandidatesResponse struct {
	// GeneratedAt 은 아직 한 번도 갱신하지 않았으면 null 이다.
	GeneratedAt *jsontime.Instant   `json:"generatedAt"`
	Candidates  []CandidateResponse `json:"candidates"`
}

// CandidateResponse 는 후보 하나다 (Kotlin CandidateResponse).
type CandidateResponse struct {
	ID             string   `json:"id"`
	ParamsB        float64  `json:"paramsB"`
	SizeGb         *float64 `json:"sizeGb"`
	WeightGb       *float64 `json:"weightGb"`
	License        string   `json:"license"`
	LicenseNote    *string  `json:"licenseNote"`
	Gated          bool     `json:"gated"`
	VllmNative     bool     `json:"vllmNative"`
	Gpus           []string `json:"gpus"`
	Verified       bool     `json:"verified"`
	MaxConcurrency *int     `json:"maxConcurrency"`
	MeasuredGpu    *string  `json:"measuredGpu"`
	MeasuredGpus   *int     `json:"measuredGpus"`
}

// FavoritesResponse 는 클러스터의 즐겨찾기 모델 id(허깅페이스 org/name)다. 넣은 순서다 (Kotlin ModelFavoritesResponse).
type FavoritesResponse struct {
	Models []string `json:"models"`
}

// Settings 는 Kotlin HuggingFaceProperties 중 갱신이 쓰는 값이다.
type Settings struct {
	RefreshCooldown, RefreshLockTimeout time.Duration
}

// Service 는 모델 후보 조회·갱신과 즐겨찾기다 (Kotlin GetModelCandidatesService·RefreshModelCandidatesService·ModelFavoriteService).
type Service struct {
	db       *pgxpool.Pool
	rdb      *goredis.Client
	hf       HuggingFace
	settings Settings
	logger   *slog.Logger
	now      func() time.Time
}

// NewService 를 만든다.
func NewService(db *pgxpool.Pool, rdb *goredis.Client, hf HuggingFace, settings Settings, logger *slog.Logger) *Service {
	return &Service{db: db, rdb: rdb, hf: hf, settings: settings, logger: logger, now: time.Now}
}

// Candidates 는 저장된 목록이다. 허깅페이스를 부르지 않는다.
func (s *Service) Candidates(ctx context.Context) (CandidatesResponse, error) {
	rows, err := store.New(s.db).ListModelCandidates(ctx)
	if err != nil {
		return CandidatesResponse{}, err
	}
	return candidatesResponse(rows), nil
}

func candidatesResponse(rows []store.TblModelCandidate) CandidatesResponse {
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].DisplayOrder < rows[j].DisplayOrder })
	out := CandidatesResponse{Candidates: []CandidateResponse{}}
	var latest *time.Time
	for _, r := range rows {
		if latest == nil || r.CollectedAt.After(*latest) {
			at := r.CollectedAt
			latest = &at
		}
		c := CandidateResponse{ID: r.ModelID, ParamsB: r.ParamsB, SizeGb: r.SizeGb, WeightGb: r.WeightGb, License: r.License,
			LicenseNote: r.LicenseNote, Gated: r.Gated != string(GatedNone), VllmNative: r.VllmSupport == string(VllmUpstream), Gpus: []string{}}
		_ = json.Unmarshal(r.FitsGpus, &c.Gpus)
		if v, ok := verifiedModels[r.ModelID]; ok {
			gpu, gpus, concurrency := v.GPU, v.GPUs, v.MaxConcurrency
			c.Verified, c.MaxConcurrency, c.MeasuredGpu, c.MeasuredGpus = true, &concurrency, &gpu, &gpus
		}
		out.Candidates = append(out.Candidates, c)
	}
	// 검증된 모델을 앞으로 (Kotlin sortedBy { !it.verified }, 안정 정렬)
	sort.SliceStable(out.Candidates, func(i, j int) bool { return out.Candidates[i].Verified && !out.Candidates[j].Verified })
	if latest != nil {
		at := jsontime.InstantAt(*latest)
		out.GeneratedAt = &at
	}
	return out
}

// Refresh 는 허깅페이스에서 후보를 다시 모아 저장한다. 어느 팀이든 관리자만 부른다. 성공하면 RefreshCooldown 동안 다시 못 부른다.
func (s *Service) Refresh(ctx context.Context, userID uuid.UUID) (CandidatesResponse, error) {
	admin, err := store.New(s.db).IsAnyTeamAdmin(ctx, userID)
	if err != nil {
		return CandidatesResponse{}, err
	}
	if !admin {
		return CandidatesResponse{}, team.ErrNotTeamAdmin
	}
	token := uuid.NewString()
	acquired, err := s.rdb.SetNX(ctx, refreshLockKey, token, s.settings.RefreshLockTimeout).Result()
	if err != nil {
		return CandidatesResponse{}, err
	}
	if !acquired {
		return CandidatesResponse{}, ErrRefreshTooSoon
	}
	res, err := s.refresh(ctx)
	if err != nil {
		// 잠금을 못 풀어도 시간이 지나면 풀린다. 원래 실패가 가려지지 않게 삼킨다
		if rerr := releaseIfOwner.Run(context.WithoutCancel(ctx), s.rdb, []string{refreshLockKey}, token).Err(); rerr != nil {
			s.logger.WarnContext(ctx, "모델 후보 갱신 잠금을 풀지 못했습니다", "error", rerr)
		}
		return CandidatesResponse{}, err
	}
	// 이미 저장한 뒤라 실패로 돌리지 않는다. 그러면 잠금이 RefreshLockTimeout 까지 남는다
	if err := expireIfOwner.Run(context.WithoutCancel(ctx), s.rdb, []string{refreshLockKey}, token, s.settings.RefreshCooldown.Milliseconds()).Err(); err != nil {
		s.logger.WarnContext(ctx, "모델 후보 갱신 대기 시간을 정하지 못했습니다", "error", err)
	}
	return res, nil
}

// Kotlin RedisModelCandidateRefreshLock 의 스크립트. 토큰이 지금 잠금과 같을 때만 바꾸거나 푼다.
var (
	expireIfOwner  = goredis.NewScript(`if redis.call('get', KEYS[1]) == ARGV[1] then return redis.call('pexpire', KEYS[1], ARGV[2]) else return 0 end`)
	releaseIfOwner = goredis.NewScript(`if redis.call('get', KEYS[1]) == ARGV[1] then return redis.call('del', KEYS[1]) else return 0 end`)
)

func (s *Service) refresh(ctx context.Context) (CandidatesResponse, error) {
	collectedModels, err := s.collect(ctx)
	if err != nil {
		if errors.Is(err, errRefresh) {
			return CandidatesResponse{}, ErrRefreshFailed
		}
		return CandidatesResponse{}, err
	}
	collectedAt := s.now().UTC().Truncate(time.Microsecond)
	var rows []store.TblModelCandidate
	err = pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{}, func(tx pgx.Tx) error {
		rows, err = replaceAll(ctx, store.New(tx), collectedModels, collectedAt)
		return err
	})
	if err != nil {
		return CandidatesResponse{}, err
	}
	return candidatesResponse(rows), nil
}

func (s *Service) refreshFailed(ctx context.Context, reason string) error {
	s.logger.WarnContext(ctx, "모델 후보를 갱신하지 못해 저장된 목록을 그대로 둡니다", "reason", reason)
	return errRefresh
}

func (s *Service) collect(ctx context.Context) ([]CollectedModel, error) {
	// 전체 다운로드 순으로 한 번에 받으면 몇 회사가 자리를 다 차지해 나머지 회사가 목록에 들지 못한다
	var listing []HuggingFaceModel
	for _, author := range authorAccounts {
		models, err := s.hf.FetchPopular(ctx, author, perAuthorLimit)
		if err != nil {
			return nil, err
		}
		if len(models) == 0 {
			s.logger.WarnContext(ctx, "허깅페이스가 이 계정의 모델을 하나도 주지 않았습니다. 계정 이름이 바뀌었는지 확인하세요", "author", author)
		}
		listing = append(listing, models...)
	}
	if len(listing) == 0 {
		return nil, s.refreshFailed(ctx, "허깅페이스가 빈 목록을 돌려줬습니다")
	}
	favoriteIDs, err := store.New(s.db).ListFavoriteModelIDs(ctx)
	if err != nil {
		return nil, err
	}
	verified, err := s.verifiedOffTheList(ctx, listing)
	if err != nil {
		return nil, err
	}
	withVerified := append(append([]HuggingFaceModel{}, listing...), verified...)
	favorites, err := s.favoritesOffTheList(ctx, favoriteIDs, withVerified)
	if err != nil {
		return nil, err
	}
	selection := selectModels(append(withVerified, favorites...))
	for _, id := range verifiedOrder {
		if reason, ok := selection.Dropped[id]; ok {
			return nil, s.refreshFailed(ctx, "검증된 모델이 규칙에 걸렸습니다: "+id+": "+reason)
		}
	}
	pinned := map[string]bool{}
	for _, id := range verifiedOrder {
		pinned[id] = true
	}
	for _, id := range favoriteIDs {
		pinned[id] = true
	}
	spread := spreadAuthors(selection.Kept, perAuthor, pinned)
	s.logger.InfoContext(ctx, "모델 후보를 모았습니다", "candidates", len(spread), "dropped", len(selection.Dropped), "overAuthorLimit", len(selection.Kept)-len(spread))
	out := make([]CollectedModel, 0, len(spread))
	for _, m := range spread {
		details, err := s.hf.FetchModel(ctx, m.ID)
		if err != nil {
			return nil, err
		}
		out = append(out, withRepoFiles(m, details))
	}
	for _, m := range out {
		if v, ok := verifiedModels[m.ID]; ok && !fitsMeasured(m, v) {
			weight := "null"
			if m.WeightGb != nil {
				weight = javaDouble(*m.WeightGb)
			}
			return nil, s.refreshFailed(ctx, "검증된 모델이 실측한 GPU 에 들어가지 않는다고 나옵니다: "+m.ID+", 가중치 "+weight+"GB")
		}
	}
	return out, nil
}

func (s *Service) verifiedOffTheList(ctx context.Context, listing []HuggingFaceModel) ([]HuggingFaceModel, error) {
	listed := idsOf(listing)
	var out []HuggingFaceModel
	for _, id := range verifiedOrder {
		if listed[id] {
			continue
		}
		m, err := s.hf.FetchModel(ctx, id)
		if err != nil {
			return nil, err
		}
		if m.ID != id {
			return nil, s.refreshFailed(ctx, "검증된 모델의 이름이 다릅니다: "+id+" -> "+m.ID)
		}
		out = append(out, m)
	}
	return out, nil
}

// favoritesOffTheList 는 어느 클러스터든 즐겨찾기한 모델 중 목록에 없는 것을 따로 받는다. 검증 모델과 달리 하나를 못 읽어도
// (허깅페이스에서 지워짐·이름 바뀜) 갱신을 실패시키지 않고 그 모델만 뺀다. 규칙에 걸리면 다른 후보처럼 빠진다.
func (s *Service) favoritesOffTheList(ctx context.Context, favoriteIDs []string, listing []HuggingFaceModel) ([]HuggingFaceModel, error) {
	listed := idsOf(listing)
	var off []string
	for _, id := range favoriteIDs {
		if !listed[id] {
			off = append(off, id)
		}
	}
	if len(off) > maxFavoritesOffTheList {
		s.logger.WarnContext(ctx, "순위 밖 즐겨찾기가 많아 앞부분만 받습니다", "count", len(off), "limit", maxFavoritesOffTheList)
		off = off[:maxFavoritesOffTheList]
	}
	// 갱신은 잠금을 쥔 채 하나씩 부른다 — 수를 묶어 허깅페이스가 느려도 갱신이 끝없이 길어지지 않게
	var out []HuggingFaceModel
	for _, id := range off {
		m, err := s.hf.FetchModel(ctx, id)
		switch {
		case errors.Is(err, errRefresh):
			s.logger.WarnContext(ctx, "즐겨찾기 모델을 허깅페이스에서 읽지 못해 후보에서 뺍니다", "model", id)
		case err != nil:
			return nil, err
		case m.ID != id:
			s.logger.WarnContext(ctx, "즐겨찾기 모델의 이름이 달라 후보에서 뺍니다", "model", id)
		default:
			out = append(out, m)
		}
	}
	return out, nil
}

func idsOf(models []HuggingFaceModel) map[string]bool {
	out := make(map[string]bool, len(models))
	for _, m := range models {
		out[m.ID] = true
	}
	return out
}

// replaceAll 은 빠진 후보를 지우고, 있던 후보는 이전 수집 시각을 남기며 덮어쓰고, 새 후보는 넣는다 (Kotlin replaceAll).
func replaceAll(ctx context.Context, q *store.Queries, models []CollectedModel, collectedAt time.Time) ([]store.TblModelCandidate, error) {
	existing, err := q.ListModelCandidates(ctx)
	if err != nil {
		return nil, err
	}
	byModel := map[string]store.TblModelCandidate{}
	for _, e := range existing {
		byModel[e.ModelID] = e
	}
	kept := map[string]bool{}
	for _, m := range models {
		kept[m.ID] = true
	}
	for _, e := range existing {
		if !kept[e.ModelID] {
			if err := q.DeleteModelCandidate(ctx, e.ID); err != nil {
				return nil, err
			}
		}
	}
	saved := make([]store.TblModelCandidate, 0, len(models))
	for order, m := range models {
		fits, _ := json.Marshal(m.FitsGpus)
		var date pgtype.Date
		if m.RegisteredOn != nil {
			date = pgtype.Date{Time: *m.RegisteredOn, Valid: true}
		}
		row := store.TblModelCandidate{ModelID: m.ID, ParamsB: m.ParamsB, SizeGb: m.SizeGb, WeightGb: m.WeightGb, Architecture: m.Architecture,
			License: m.License, LicenseNote: m.LicenseNote, VllmSupport: string(m.VllmSupport), Gated: string(m.Gated), FitsGpus: fits,
			Likes: int32(m.Likes), RegisteredOn: date, DisplayOrder: int32(order), CollectedAt: collectedAt, UpdatedAt: collectedAt}
		if e, ok := byModel[m.ID]; ok {
			row.ID, row.CreatedAt = e.ID, e.CreatedAt
			previous := e.CollectedAt
			row.PreviousCollectedAt = &previous
			if err := q.RefreshModelCandidate(ctx, store.RefreshModelCandidateParams{ID: e.ID, ParamsB: row.ParamsB, SizeGb: row.SizeGb,
				WeightGb: row.WeightGb, Architecture: row.Architecture, License: row.License, LicenseNote: row.LicenseNote,
				VllmSupport: row.VllmSupport, Gated: row.Gated, FitsGpus: fits, Likes: row.Likes, RegisteredOn: date,
				DisplayOrder: row.DisplayOrder, CollectedAt: collectedAt, UpdatedAt: collectedAt}); err != nil {
				return nil, err
			}
		} else {
			row.ID, row.CreatedAt = uuid.Must(uuid.NewV7()), collectedAt
			if err := q.InsertModelCandidate(ctx, store.InsertModelCandidateParams{ID: row.ID, ModelID: m.ID, ParamsB: row.ParamsB,
				SizeGb: row.SizeGb, WeightGb: row.WeightGb, Architecture: row.Architecture, License: row.License, LicenseNote: row.LicenseNote,
				VllmSupport: row.VllmSupport, Gated: row.Gated, FitsGpus: fits, Likes: row.Likes, RegisteredOn: date,
				DisplayOrder: row.DisplayOrder, CollectedAt: collectedAt, CreatedAt: collectedAt}); err != nil {
				return nil, err
			}
		}
		saved = append(saved, row)
	}
	return saved, nil
}

// Favorites 는 클러스터를 볼 수 있는 사람이 본다.
func (s *Service) Favorites(ctx context.Context, clusterID, userID uuid.UUID) (FavoritesResponse, error) {
	q := store.New(s.db)
	if _, err := cluster.Readable(ctx, q, clusterID, userID); err != nil {
		return FavoritesResponse{}, err
	}
	return favoritesOf(ctx, q, clusterID)
}

// AddFavorite 은 팀 관리자가 넣는다. 이미 있으면 그대로다.
func (s *Service) AddFavorite(ctx context.Context, clusterID, userID uuid.UUID, model string) (FavoritesResponse, error) {
	q := store.New(s.db)
	if _, err := cluster.Writable(ctx, q, clusterID, userID); err != nil {
		return FavoritesResponse{}, err
	}
	if err := insertFavorite(ctx, q, clusterID, userID, model); err != nil {
		return FavoritesResponse{}, err
	}
	return favoritesOf(ctx, q, clusterID)
}

// RemoveFavorite 은 없는 모델을 빼도 실패하지 않는다 — 화면이 두 번 눌러도 같은 결과다.
func (s *Service) RemoveFavorite(ctx context.Context, clusterID, userID uuid.UUID, model string) (FavoritesResponse, error) {
	q := store.New(s.db)
	if _, err := cluster.Writable(ctx, q, clusterID, userID); err != nil {
		return FavoritesResponse{}, err
	}
	if err := q.DeleteModelFavorite(ctx, store.DeleteModelFavoriteParams{ClusterID: clusterID, ModelID: model}); err != nil {
		return FavoritesResponse{}, err
	}
	return favoritesOf(ctx, q, clusterID)
}

// RememberStarted 는 모델을 시작한 뒤에 부른다. 권한은 시작이 이미 확인했다. 즐겨찾기를 못 남겨도 시작은 성공이라
// 오류를 삼키고 남긴다 — 측정한 모델이 다운로드 순위에서 밀려도 후보에 남게.
func (s *Service) RememberStarted(ctx context.Context, clusterID, userID uuid.UUID, model string) {
	if !cluster.ValidModel(model) {
		return
	}
	if err := insertFavorite(ctx, store.New(s.db), clusterID, userID, model); err != nil {
		s.logger.WarnContext(ctx, "시작한 모델을 즐겨찾기에 남기지 못했습니다", "cluster", clusterID, "model", model, "error", err)
	}
}

func insertFavorite(ctx context.Context, q *store.Queries, clusterID, userID uuid.UUID, model string) error {
	return q.InsertModelFavoriteIfAbsent(ctx, store.InsertModelFavoriteIfAbsentParams{ID: uuid.Must(uuid.NewV7()), ClusterID: clusterID, ModelID: model, CreatedBy: userID})
}

func favoritesOf(ctx context.Context, q *store.Queries, clusterID uuid.UUID) (FavoritesResponse, error) {
	models, err := q.ListModelFavorites(ctx, clusterID)
	if err != nil {
		return FavoritesResponse{}, err
	}
	return FavoritesResponse{Models: models}, nil
}
