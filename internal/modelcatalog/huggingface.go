package modelcatalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// HuggingFace 는 허깅페이스 모델 API 다 (Kotlin HuggingFaceClient).
type HuggingFace interface {
	// FetchPopular 는 author 계정의 텍스트 생성 모델을 최근 30일 다운로드 순으로 limit 개 준다. UsedStorageBytes 는 비어 있다.
	FetchPopular(ctx context.Context, author string, limit int) ([]HuggingFaceModel, error)
	// FetchModel 은 UsedStorageBytes 까지 채운다.
	FetchModel(ctx context.Context, modelID string) (HuggingFaceModel, error)
}

// errRefresh 는 허깅페이스를 읽지 못한 것이다. 서비스가 MODEL_CANDIDATES_REFRESH_FAILED 로 바꾼다.
var errRefresh = errors.New("허깅페이스를 읽지 못했습니다")

var (
	listExpand = []string{"safetensors", "config", "gated", "createdAt", "likes", "downloads", "tags", "siblings"}
	// usedStorage 는 hf download 가 받는 레포 전체 크기고 목록 API 는 이 값을 400 으로 거부한다. 파일 크기는 blobs 로 받는다
	modelExpand = append(append([]string{}, listExpand...), "usedStorage")
	// 요즘 레포는 템플릿을 tokenizer_config.json 대신 루트의 이 파일로 둔다(gpt-oss, EXAONE 4, kanana 2 등)
	chatTemplateFiles = map[string]bool{"chat_template.jinja": true, "chat_template.json": true}
)

// RestHuggingFace 는 HTTP 로 부르는 허깅페이스다 (Kotlin RestHuggingFaceClient). 토큰이 없으면 익명으로 부른다.
type RestHuggingFace struct {
	base   string
	token  string
	http   *http.Client
	logger *slog.Logger
}

// NewRestHuggingFace 를 만든다. 연결 5초, 응답 15초 (Kotlin CONNECT_TIMEOUT·READ_TIMEOUT).
func NewRestHuggingFace(baseURL, token string, logger *slog.Logger) *RestHuggingFace {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = (&net.Dialer{Timeout: 5 * time.Second}).DialContext
	transport.ResponseHeaderTimeout = 15 * time.Second
	return &RestHuggingFace{base: strings.TrimRight(baseURL, "/"), token: token, logger: logger,
		http: &http.Client{Transport: transport, Timeout: 60 * time.Second}}
}

// FetchPopular 는 HuggingFace 다.
func (h *RestHuggingFace) FetchPopular(ctx context.Context, author string, limit int) ([]HuggingFaceModel, error) {
	q := url.Values{"author": {author}, "pipeline_tag": {"text-generation"},
		// 최근 30일 다운로드 순 — 그날 뜬 모델(trendingScore)보다 덜 바뀌고, 꾸준히 쓰는 모델(Qwen 등)이 빠지지 않는다
		"sort": {"downloads"}, "direction": {"-1"}, "limit": {strconv.Itoa(limit)}, "expand[]": listExpand}
	var entries []modelEntry
	if err := h.get(ctx, "/models?"+q.Encode(), &entries); err != nil {
		return nil, err
	}
	out := make([]HuggingFaceModel, 0, len(entries))
	for _, e := range entries {
		m, err := e.model()
		if err != nil {
			return nil, h.failed(err.Error())
		}
		out = append(out, m)
	}
	return out, nil
}

// FetchModel 은 HuggingFace 다. id 에 / 가 없으면 /models/<id>/ 를 부른다 (Kotlin 과 같다).
func (h *RestHuggingFace) FetchModel(ctx context.Context, modelID string) (HuggingFaceModel, error) {
	author, name, _ := strings.Cut(modelID, "/")
	q := url.Values{"blobs": {"true"}, "expand[]": modelExpand}
	var entry *modelEntry
	if err := h.get(ctx, "/models/"+url.PathEscape(author)+"/"+url.PathEscape(name)+"?"+q.Encode(), &entry); err != nil {
		return HuggingFaceModel{}, err
	}
	if entry == nil {
		return HuggingFaceModel{}, h.failed("허깅페이스 응답이 비어 있습니다")
	}
	m, err := entry.model()
	if err != nil {
		return HuggingFaceModel{}, h.failed(err.Error())
	}
	return m, nil
}

func (h *RestHuggingFace) get(ctx context.Context, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.base+path, nil)
	if err != nil {
		return h.failed(err.Error())
	}
	req.Header.Set("Accept", "application/json")
	if strings.TrimSpace(h.token) != "" {
		req.Header.Set("Authorization", "Bearer "+h.token)
	}
	res, err := h.http.Do(req)
	if err != nil {
		return h.failed(err.Error())
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode < 200 || res.StatusCode > 299 {
		_, _ = io.Copy(io.Discard, res.Body)
		return h.failed(fmt.Sprintf("status %d", res.StatusCode))
	}
	if err := json.NewDecoder(res.Body).Decode(out); err != nil {
		return h.failed(err.Error())
	}
	return nil
}

func (h *RestHuggingFace) failed(reason string) error {
	h.logger.Warn("허깅페이스를 부르지 못했습니다", "reason", reason)
	return errRefresh
}

// modelEntry 는 허깅페이스 응답 한 건이다. 칸의 타입이 다르면(likes 가 글자 등) 읽기가 실패한다 (Kotlin ModelEntry).
type modelEntry struct {
	ID          *string  `json:"id"`
	Likes       *int     `json:"likes"`
	Downloads   *int64   `json:"downloads"`
	Gated       any      `json:"gated"`
	CreatedAt   *string  `json:"createdAt"`
	Tags        []string `json:"tags"`
	UsedStorage *int64   `json:"usedStorage"`
	Safetensors *struct {
		Total *int64 `json:"total"`
	} `json:"safetensors"`
	Config *struct {
		Architectures   []string `json:"architectures"`
		TokenizerConfig *struct {
			// 문자열이거나 이름 붙은 템플릿 목록이다. 있는지만 본다
			ChatTemplate any `json:"chat_template"`
		} `json:"tokenizer_config"`
	} `json:"config"`
	Siblings []struct {
		Rfilename *string `json:"rfilename"`
		Size      *int64  `json:"size"`
	} `json:"siblings"`
}

func (e modelEntry) model() (HuggingFaceModel, error) {
	if e.ID == nil {
		return HuggingFaceModel{}, errors.New("id 가 없습니다")
	}
	m := HuggingFaceModel{ID: *e.ID, UsedStorageBytes: e.UsedStorage, Architectures: []string{}, Tags: []string{}, CreatedAt: e.CreatedAt}
	if e.Safetensors != nil {
		m.TotalParams = e.Safetensors.Total
	}
	if e.Config != nil && e.Config.Architectures != nil {
		m.Architectures = e.Config.Architectures
	}
	if e.Tags != nil {
		m.Tags = e.Tags
	}
	switch e.Gated {
	case nil, false, "false":
		m.Gated = GatedNone
	case "manual":
		m.Gated = GatedManual
	default:
		m.Gated = GatedAuto
	}
	if e.Likes != nil {
		m.Likes = *e.Likes
	}
	if e.Downloads != nil {
		m.Downloads = *e.Downloads
	}
	m.HasChatTemplate = e.Config != nil && e.Config.TokenizerConfig != nil && e.Config.TokenizerConfig.ChatTemplate != nil
	// Mistral 레포는 같은 가중치를 consolidated 와 model 두 벌로 올린다. 둘 다 더하면 두 배가 된다
	var root, weights []int
	for i, s := range e.Siblings {
		if s.Rfilename == nil {
			return HuggingFaceModel{}, errors.New("rfilename 이 없습니다")
		}
		if chatTemplateFiles[*s.Rfilename] {
			m.HasChatTemplate = true
		}
		if strings.HasSuffix(*s.Rfilename, ".safetensors") && !strings.Contains(*s.Rfilename, "/") {
			root = append(root, i)
			if !strings.HasPrefix(*s.Rfilename, "consolidated") {
				weights = append(weights, i)
			}
		}
	}
	if len(weights) == 0 {
		weights = root
	}
	var sum int64
	sized := false
	for _, i := range weights {
		if s := e.Siblings[i].Size; s != nil {
			sum += *s
			sized = true
		}
	}
	if sized {
		m.WeightBytes = &sum
	}
	return m, nil
}
