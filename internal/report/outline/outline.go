// Package outline 은 보고서 자료를 AI 로 정리하는 클라이언트들이다 (Kotlin report.infrastructure.*ReportOutlineClient).
//
// 순서: 오픈소스 모델이 켜져 있으면 먼저 묻는다. 원래 모델은 Claude 키가 있으면 Claude, 없으면 OpenAI.
// 다 없으면 (nil, nil) 이라 보고서는 AI 없는 기본형으로 만들어진다.
package outline

import (
	"context"
	"log/slog"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/durokukie/kukie-api/internal/llm"
	"github.com/durokukie/kukie-api/internal/report"
)

// Config 는 AI 정리 설정이다.
type Config struct {
	AnthropicAPIKey string // ANTHROPIC_API_KEY
	OpenAIAPIKey    string // OPENAI_API_KEY
	OSS             llm.Config
	// OpenAIModel 은 REPORT_OUTLINE_MODEL (Kotlin report.outline-model, 기본 gpt-6-luna)
	OpenAIModel string
	// ClaudeModel 은 REPORT_CLAUDE_MODEL (Kotlin report.claude-model, 기본 claude-sonnet-5-5)
	ClaudeModel string
	// Effort 는 REPORT_OUTLINE_EFFORT (기본 medium). 세 제공사가 같은 이름(low·medium·high)을 받는다.
	Effort string
}

// 원래 모델(최대 3분)까지 합쳐도 멈춘 보고서로 보는 10분보다 짧게
const ossReadTimeout = 2 * time.Minute

// New 는 설정대로 정리 클라이언트를 짠다.
func New(cfg Config, rdb *redis.Client, logger *slog.Logger) report.Outliner {
	var primary report.Outliner
	if cfg.AnthropicAPIKey != "" {
		primary = NewClaude(cfg.AnthropicAPIKey, cfg.ClaudeModel, cfg.Effort)
	} else {
		primary = NewOpenAI(cfg.OpenAIAPIKey, cfg.OpenAIModel, cfg.Effort)
	}
	oss := &OSS{Client: llm.NewChatClient(llm.Targets{Redis: rdb, Config: cfg.OSS, Logger: logger}, ossReadTimeout), Effort: cfg.Effort}
	return &Fallback{OSS: oss, Primary: primary, Logger: logger}
}

// ossOutliner 는 Fallback 이 오픈소스 모델에 바라는 것이다 (시험에서 가짜를 넣는다).
type ossOutliner interface {
	Enabled(ctx context.Context) bool
	Outline(ctx context.Context, src report.Source) *report.Outline
}

// Fallback 은 켜 둔 오픈소스 모델에 먼저 묻고, 꺼져 있거나 답이 없으면 원래 모델(Claude·OpenAI)이 정리한다.
type Fallback struct {
	OSS     ossOutliner
	Primary report.Outliner
	Logger  *slog.Logger
}

// Outline 은 report.Outliner 다.
func (f *Fallback) Outline(ctx context.Context, src report.Source) (*report.Outline, error) {
	if f.OSS.Enabled(ctx) {
		started := time.Now()
		if o := f.OSS.Outline(ctx, src); o != nil {
			f.Logger.Info("보고서 정리 served_by=oss", "ms", time.Since(started).Milliseconds())
			return o, nil
		}
		f.Logger.Info("보고서 정리 oss 실패, 원래 모델로 넘어감", "ms", time.Since(started).Milliseconds())
	}
	return f.Primary.Outline(ctx, src)
}

// OSS 는 오픈소스 모델로 정리한다. 꺼져 있거나 답이 없으면 nil 이라 원래 모델이 이어 받는다.
type OSS struct {
	Client *llm.ChatClient
	Effort string
}

// 입력과 합쳐 모델 문맥 길이(32K)를 넘으면 vLLM 이 거절한다
const ossMaxTokens = 12_000

// Enabled 는 물어볼 모델이 있으면 true 다.
func (o *OSS) Enabled(ctx context.Context) bool { return o.Client.Enabled(ctx) }

// Outline 은 답을 읽지 못해도 오류 없이 nil 이다.
func (o *OSS) Outline(ctx context.Context, src report.Source) *report.Outline {
	text := o.Client.Complete(ctx, llm.Request{System: report.OutlineSystem, Prompt: report.OutlinePrompt(src),
		SchemaName: "report_outline", Schema: report.OutlineSchema, ReasoningEffort: o.Effort, MaxTokens: ossMaxTokens})
	if text == "" {
		return nil
	}
	out, err := report.ReadOutlineAnswer(text, src)
	if err != nil {
		return nil
	}
	return out
}
