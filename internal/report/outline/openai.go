package outline

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/durokukie/kukie-api/internal/report"
)

const (
	openAIResponsesURL   = "https://api.openai.com/v1/responses"
	openAIConnectTimeout = 5 * time.Second
	// 멈춘 보고서로 보는 시간(10분)보다 짧아야 같은 보고서를 두 번 만들지 않는다
	openAIReadTimeout = 3 * time.Minute
	// 추론 토큰도 여기에 든다
	openAIMaxOutputTokens = 16_000
)

// OpenAI 는 OpenAI Responses API 로 정리한다 (Kotlin OpenAiReportOutlineClient).
type OpenAI struct {
	apiKey, model, effort string
	// URL 은 Responses API 주소다. 시험에서 가짜 서버로 바꾼다.
	URL  string
	http *http.Client
}

// NewOpenAI 를 만든다.
func NewOpenAI(apiKey, model, effort string) *OpenAI {
	return &OpenAI{apiKey: apiKey, model: model, effort: effort, URL: openAIResponsesURL, http: &http.Client{
		Timeout:   openAIConnectTimeout + openAIReadTimeout,
		Transport: &http.Transport{DialContext: (&net.Dialer{Timeout: openAIConnectTimeout}).DialContext, Proxy: http.ProxyFromEnvironment},
	}}
}

// Outline 은 report.Outliner 다. 키가 없으면 부르지 않고 (nil, nil).
func (o *OpenAI) Outline(ctx context.Context, src report.Source) (*report.Outline, error) {
	if o.apiKey == "" {
		return nil, nil
	}
	body, err := json.Marshal(map[string]any{
		"model":             o.model,
		"instructions":      report.OutlineSystem,
		"input":             report.OutlinePrompt(src),
		"reasoning":         map[string]any{"effort": o.effort},
		"max_output_tokens": openAIMaxOutputTokens,
		"store":             false,
		"text": map[string]any{"format": map[string]any{
			"type": "json_schema", "name": "report_outline", "strict": true, "schema": report.OutlineSchema,
		}},
	})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.URL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+o.apiKey)
	req.Header.Set("Content-Type", "application/json")
	res, err := o.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode/100 != 2 {
		return nil, fmt.Errorf("OpenAI 가 %d 를 주었습니다", res.StatusCode)
	}
	var answer responsesAnswer
	if err := json.NewDecoder(res.Body).Decode(&answer); err != nil {
		return nil, err
	}
	text := answer.outputText()
	if strings.TrimSpace(text) == "" {
		return nil, errors.New("보고서 정리 답을 받지 못했습니다")
	}
	return report.ReadOutlineAnswer(text, src)
}

type responsesAnswer struct {
	Status string `json:"status"`
	Output []struct {
		Type    string `json:"type"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	} `json:"output"`
}

// outputText 는 message 의 output_text 를 잇는다. 다 쓰지 못했거나(incomplete) 거절한(refusal) 답은 "" 다.
func (a responsesAnswer) outputText() string {
	if a.Status != "completed" {
		return ""
	}
	var b strings.Builder
	for _, item := range a.Output {
		if item.Type != "message" {
			continue
		}
		for _, c := range item.Content {
			if c.Type == "output_text" {
				b.WriteString(c.Text)
			}
		}
	}
	return b.String()
}
