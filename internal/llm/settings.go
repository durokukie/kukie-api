package llm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/durokukie/kukie-api/internal/apperr"
	"github.com/durokukie/kukie-api/internal/auth"
	"github.com/durokukie/kukie-api/internal/httpapi"
	"github.com/durokukie/kukie-api/internal/validate"
)

// ErrInvalid 는 오픈소스 모델로 바꾸는데 https 주소나 모델 이름이 없을 때다 (Kotlin LLM_MODEL_INVALID).
var ErrInvalid = apperr.New(http.StatusBadRequest, "LLM_MODEL_INVALID", "오픈소스 모델로 바꾸려면 https 주소와 모델 이름이 필요합니다.")

// ModelResponse 는 지금 쓰는 모델이다 (Kotlin LlmModelResponse). 키 값은 주지 않는다.
type ModelResponse struct {
	Provider     string  `json:"provider" doc:"OSS 또는 OPENAI"`
	BaseURL      *string `json:"baseUrl" doc:"실제로 쓰는 오픈소스 모델 주소. OPENAI 면 null"`
	Model        *string `json:"model" doc:"실제로 쓰는 오픈소스 모델 이름. OPENAI 면 null"`
	Source       string  `json:"source" doc:"SAVED 면 이 API 로 바꾼 값, DEFAULT 면 환경 변수"`
	OSSAPIKeySet bool    `json:"ossApiKeySet" doc:"오픈소스 모델 키(OSS_LLM_API_KEY)가 서버에 있는지"`
}

// View 는 저장된 값과 환경 변수로 지금 설정을 만든다 (Kotlin viewOf).
func (t Targets) view(s *saved) ModelResponse {
	keySet := strings.TrimSpace(t.Config.APIKey) != ""
	if s == nil {
		if t.Config.Enabled() {
			return ModelResponse{"OSS", &t.Config.BaseURL, &t.Config.Model, "DEFAULT", keySet}
		}
		return ModelResponse{"OPENAI", nil, nil, "DEFAULT", keySet}
	}
	if s.Provider == "OPENAI" {
		return ModelResponse{"OPENAI", nil, nil, "SAVED", keySet}
	}
	base, model := t.Config.BaseURL, t.Config.Model
	if s.BaseURL != nil {
		base = *s.BaseURL
	}
	if s.Model != nil {
		model = *s.Model
	}
	return ModelResponse{"OSS", &base, &model, "SAVED", keySet}
}

// Get 은 지금 설정이다.
func (t Targets) Get(ctx context.Context) ModelResponse { return t.view(t.saved(ctx)) }

// Update 는 설정을 저장한다 (Kotlin UpdateLlmModelService). baseUrl·model 이 nil 이면 환경 변수 값을 쓴다.
// 오픈소스 모델 키를 그 주소로 보내므로 평문 http 는 받지 않는다.
func (t Targets) Update(ctx context.Context, provider string, baseURL, model *string) (ModelResponse, error) {
	s := saved{Provider: provider}
	if provider == "OSS" {
		base, name := t.Config.BaseURL, t.Config.Model
		if baseURL != nil {
			base = *baseURL
		}
		if model != nil {
			name = *model
		}
		if !isHTTPS(base) || strings.TrimSpace(name) == "" {
			return ModelResponse{}, ErrInvalid
		}
		s.BaseURL, s.Model = baseURL, model
	}
	// Jackson 처럼 null 칸도 적는다 ({"provider":"OSS","baseUrl":null,"model":null}) — 에이전트도 이 값을 읽는다
	raw, err := json.Marshal(s)
	if err != nil {
		return ModelResponse{}, err
	}
	if err := t.Redis.Set(ctx, settingsKey, raw, 0).Err(); err != nil {
		return ModelResponse{}, err
	}
	return t.view(&s), nil
}

// Reset 은 저장한 값을 지우고 환경 변수 설정으로 돌아간다.
func (t Targets) Reset(ctx context.Context) (ModelResponse, error) {
	if err := t.Redis.Del(ctx, settingsKey).Err(); err != nil {
		return ModelResponse{}, err
	}
	return t.view(nil), nil
}

func isHTTPS(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && strings.TrimSpace(u.Hostname()) != ""
}

// Handler 는 /internal/llm-model 이다 (Kotlin InternalLlmModelController). 내부 토큰이 필요하다.
type Handler struct {
	targets  Targets
	internal *auth.InternalGuard
}

// NewHandler 를 만든다.
func NewHandler(targets Targets, internal *auth.InternalGuard) *Handler {
	return &Handler{targets: targets, internal: internal}
}

type updateInput struct {
	Body struct {
		_        struct{} `json:"-" additionalProperties:"true"`
		Provider string   `json:"provider" doc:"OSS 면 오픈소스 모델에 먼저 묻고 실패하면 원래 모델, OPENAI 면 원래 모델만"`
		BaseURL  *string  `json:"baseUrl,omitempty" doc:"OpenAI 호환 주소(/v1 까지). 비우면 환경 변수 OSS_LLM_BASE_URL"`
		Model    *string  `json:"model,omitempty" doc:"모델 이름. 비우면 환경 변수 OSS_LLM_MODEL"`
	}
}

type modelOutput struct{ Body ModelResponse }

var providerPattern = regexp.MustCompile(`OSS|OPENAI`)

// Register 는 경로 셋을 올린다.
func (h *Handler) Register(api huma.API) {
	mw := huma.Middlewares{h.internal.Required(api)}
	op := func(id, method, summary string) huma.Operation {
		return huma.Operation{OperationID: id, Method: method, Path: "/internal/llm-model", Summary: summary, Tags: []string{"internal"},
			Security: httpapi.Internal, Middlewares: mw}
	}
	huma.Register(api, op("get-llm-model", http.MethodGet, "Kukie LLM 모델 보기 (키 값은 주지 않는다)"), func(ctx context.Context, _ *struct{}) (*modelOutput, error) {
		return &modelOutput{Body: h.targets.Get(ctx)}, nil
	})
	huma.Register(api, op("update-llm-model", http.MethodPut, "Kukie LLM 모델 바꾸기 (서버·에이전트를 다시 띄우지 않는다)"), func(ctx context.Context, in *updateInput) (*modelOutput, error) {
		if err := validate.First(
			validate.NotBlank(in.Body.Provider),
			validate.Matches(in.Body.Provider, providerPattern, "provider 는 OSS 나 OPENAI 입니다."),
		); err != nil {
			return nil, err
		}
		res, err := h.targets.Update(ctx, in.Body.Provider, trimToNil(in.Body.BaseURL), trimToNil(in.Body.Model))
		if err != nil {
			return nil, err
		}
		return &modelOutput{Body: res}, nil
	})
	huma.Register(api, op("reset-llm-model", http.MethodDelete, "Kukie LLM 모델 되돌리기 (환경 변수 설정으로)"), func(ctx context.Context, _ *struct{}) (*modelOutput, error) {
		res, err := h.targets.Reset(ctx)
		if err != nil {
			return nil, err
		}
		return &modelOutput{Body: res}, nil
	})
}

// trimToNil 은 Kotlin baseUrl?.trim()?.takeIf { it.isNotEmpty() } 다.
func trimToNil(s *string) *string {
	if s == nil {
		return nil
	}
	t := strings.TrimSpace(*s)
	if t == "" {
		return nil
	}
	return &t
}
