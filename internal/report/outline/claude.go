package outline

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"

	"github.com/durokukie/kukie-api/internal/report"
)

// 다시 시도까지 합쳐도 멈춘 보고서로 보는 시간(10분)보다 짧아야 같은 보고서를 두 번 만들지 않는다.
const (
	claudeTimeout    = 3 * time.Minute
	claudeMaxRetries = 1
	// 생각하는 데 쓰는 토큰도 여기에 든다
	claudeMaxTokens = 16_000
)

// Claude 는 Claude Messages API 로 정리한다 (Kotlin ClaudeReportOutlineClient, 공식 SDK).
type Claude struct {
	client anthropic.Client
	model  string
	effort string
}

// NewClaude 를 만든다. opts 는 시험에서 가짜 서버 주소를 넣을 때 쓴다.
func NewClaude(apiKey, model, effort string, opts ...option.RequestOption) *Claude {
	opts = append([]option.RequestOption{option.WithAPIKey(apiKey), option.WithRequestTimeout(claudeTimeout), option.WithMaxRetries(claudeMaxRetries)}, opts...)
	return &Claude{client: anthropic.NewClient(opts...), model: model, effort: effort}
}

// Outline 은 report.Outliner 다. 거절했거나(refusal) 다 쓰지 못한(max_tokens) 답은 오류다.
func (c *Claude) Outline(ctx context.Context, src report.Source) (*report.Outline, error) {
	msg, err := c.client.Beta.Messages.New(ctx, anthropic.BetaMessageNewParams{
		Model:     c.model,
		MaxTokens: claudeMaxTokens,
		System:    []anthropic.BetaTextBlockParam{{Text: report.OutlineSystem}},
		Messages:  []anthropic.BetaMessageParam{anthropic.NewBetaUserMessage(anthropic.NewBetaTextBlock(report.OutlinePrompt(src)))},
		OutputConfig: anthropic.BetaOutputConfigParam{
			Effort: anthropic.BetaOutputConfigEffort(c.effort),
			Format: anthropic.BetaJSONOutputFormatParam{Schema: report.OutlineSchema},
		},
		// 안전 분류기가 거절하면 Anthropic 이 권장하는 다른 모델로 서버에서 다시 돌린다
		Betas:     []anthropic.AnthropicBeta{anthropic.AnthropicBetaServerSideFallback2026_07_01},
		Fallbacks: anthropic.BetaFallbacksParamOfDefault(),
	})
	if err != nil {
		return nil, err
	}
	if msg.StopReason != anthropic.BetaStopReasonEndTurn {
		return nil, fmt.Errorf("보고서 정리 답을 받지 못했습니다: %s", msg.StopReason)
	}
	var text strings.Builder
	for _, block := range msg.Content {
		if t, ok := block.AsAny().(anthropic.BetaTextBlock); ok {
			text.WriteString(t.Text)
		}
	}
	return report.ReadOutlineAnswer(text.String(), src)
}
