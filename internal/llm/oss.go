// Package llm 은 직접 서빙하는 오픈소스 모델(OSS)을 부른다 (Kotlin llmmodel.infrastructure).
// 보고서 정리와 (나중에 옮길) 배포 실패 분석이 같이 쓴다.
package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

// Config 는 환경 변수의 오픈소스 모델이다 (OSS_LLM_BASE_URL·OSS_LLM_API_KEY·OSS_LLM_MODEL, Kotlin oss-llm.*).
type Config struct {
	// BaseURL 은 /v1 까지 포함한 주소다. 예: https://<pod>-8000.proxy.runpod.net/v1
	BaseURL, APIKey, Model string
}

// Enabled 는 주소와 모델이 둘 다 있으면 true 다.
func (c Config) Enabled() bool { return c.BaseURL != "" && c.Model != "" }

// Target 은 지금 물어볼 모델이다.
type Target struct{ BaseURL, Model string }

// settingsKey 는 서버·에이전트를 다시 띄우지 않고 바꾸는 Kukie 전체 LLM 설정이다 (Kotlin RedisLlmModelSettings).
const settingsKey = "llm:model"

// saved 는 Redis 에 저장된 설정이다 (Kotlin LlmModel). provider 는 OSS 또는 OPENAI.
type saved struct {
	Provider string  `json:"provider"`
	BaseURL  *string `json:"baseUrl"`
	Model    *string `json:"model"`
}

// Targets 는 지금 물어볼 오픈소스 모델을 정한다 (Kotlin OssLlmTarget).
type Targets struct {
	Redis  *redis.Client
	Config Config
	Logger *slog.Logger
}

// Current 는 저장된 설정이 있으면 그것을, 없으면 환경 변수를 쓴다. 저장된 provider 가 OSS 가 아니면 nil.
func (t Targets) Current(ctx context.Context) *Target {
	s := t.saved(ctx)
	if s == nil {
		if !t.Config.Enabled() {
			return nil
		}
		return &Target{t.Config.BaseURL, t.Config.Model}
	}
	if s.Provider != "OSS" {
		return nil
	}
	target := Target{t.Config.BaseURL, t.Config.Model}
	if s.BaseURL != nil {
		target.BaseURL = *s.BaseURL
	}
	if s.Model != nil {
		target.Model = *s.Model
	}
	if strings.TrimSpace(target.BaseURL) == "" || strings.TrimSpace(target.Model) == "" {
		return nil
	}
	return &target
}

// saved 는 저장된 값이다. 없거나 읽지 못하면 nil: Redis 가 잠깐 안 돼도 환경 변수 설정으로 계속 돈다.
func (t Targets) saved(ctx context.Context) *saved {
	if t.Redis == nil {
		return nil
	}
	raw, err := t.Redis.Get(ctx, settingsKey).Result()
	if errors.Is(err, redis.Nil) {
		return nil
	}
	var s saved
	if err == nil {
		err = json.Unmarshal([]byte(raw), &s)
	}
	// Jackson 은 모르는 provider 값을 읽지 못하고 예외를 던진다. 같은 결과(환경 변수)로 간다
	if err == nil && s.Provider != "OSS" && s.Provider != "OPENAI" {
		err = errors.New("모르는 provider: " + s.Provider)
	}
	if err != nil {
		t.Logger.Warn("모델 설정을 읽지 못해 기본값을 씁니다", "reason", err)
		return nil
	}
	return &s
}

// Request 는 한 번의 물음이다. 답 모양은 vLLM structured outputs(JSON Schema)로 강제한다.
type Request struct {
	System, Prompt  string
	SchemaName      string
	Schema          any
	ReasoningEffort string
	MaxTokens       int
}

// ChatClient 는 오픈소스 모델을 OpenAI 호환 Chat Completions 로 부른다 (Kotlin OssChatClient).
type ChatClient struct {
	targets Targets
	apiKey  string
	http    *http.Client
	logger  *slog.Logger
}

// connectTimeout: 꺼진 Pod 는 접속에서 바로 걸러야 원래 모델로 넘어갈 시간이 남는다.
const connectTimeout = 2 * time.Second

// NewChatClient 를 만든다. readTimeout 은 답을 기다리는 시간이다.
func NewChatClient(targets Targets, readTimeout time.Duration) *ChatClient {
	return &ChatClient{targets: targets, apiKey: targets.Config.APIKey, logger: targets.Logger, http: &http.Client{
		Timeout:   connectTimeout + readTimeout,
		Transport: &http.Transport{DialContext: (&net.Dialer{Timeout: connectTimeout}).DialContext, Proxy: http.ProxyFromEnvironment},
	}}
}

// Enabled 는 지금 물어볼 모델이 있으면 true 다.
func (c *ChatClient) Enabled(ctx context.Context) bool { return c.targets.Current(ctx) != nil }

// Complete 는 JSON 답 본문이다. 꺼져 있거나 부르지 못했거나 끊긴 답이면 "" 다 (Kotlin 은 null).
func (c *ChatClient) Complete(ctx context.Context, r Request) string {
	target := c.targets.Current(ctx)
	if target == nil {
		return ""
	}
	body, _ := json.Marshal(map[string]any{
		"model": target.Model,
		"messages": []map[string]string{
			{"role": "system", "content": r.System},
			{"role": "user", "content": r.Prompt},
		},
		"max_tokens":       r.MaxTokens,
		"reasoning_effort": r.ReasoningEffort,
		"response_format": map[string]any{
			"type":        "json_schema",
			"json_schema": map[string]any{"name": r.SchemaName, "strict": true, "schema": r.Schema},
		},
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(target.BaseURL, "/")+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		c.logger.Warn("오픈소스 모델을 부르지 못했습니다", "reason", err)
		return ""
	}
	req.Header.Set("Content-Type", "application/json")
	if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	res, err := c.http.Do(req)
	if err != nil {
		c.logger.Warn("오픈소스 모델을 부르지 못했습니다", "reason", err)
		return ""
	}
	defer func() { _ = res.Body.Close() }()
	var answer struct {
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content *string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if res.StatusCode/100 != 2 {
		c.logger.Warn("오픈소스 모델을 부르지 못했습니다", "status", res.StatusCode)
		return ""
	}
	if err := json.NewDecoder(res.Body).Decode(&answer); err != nil {
		c.logger.Warn("오픈소스 모델을 부르지 못했습니다", "reason", err)
		return ""
	}
	// 길이 제한에 걸려 끊긴(length) 답은 JSON 이 깨져 있으니 버린다. 생각(reasoning)은 content 에 들지 않는다
	if len(answer.Choices) == 0 || answer.Choices[0].FinishReason != "stop" || answer.Choices[0].Message.Content == nil {
		return ""
	}
	if text := *answer.Choices[0].Message.Content; strings.TrimSpace(text) != "" {
		return text
	}
	return ""
}
