package outline

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2/option"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/durokukie/kukie-api/internal/chat"
	"github.com/durokukie/kukie-api/internal/jsontime"
	"github.com/durokukie/kukie-api/internal/llm"
	"github.com/durokukie/kukie-api/internal/report"
)

// Kotlin ClaudeReportOutlineClientTest·OpenAiReportOutlineClientTest·FallbackReportOutlineClientTest 를 옮겼다.
// 오픈소스 모델 클라이언트는 Kotlin 에 시험이 없어 같은 모양으로 더했다.

const answer = `{
  "summary": "api 재시작 원인을 메모리 한도 초과로 확인함.",
  "tasks": [
    { "title": "api 재시작 원인 조사", "summary": "OOMKilled 반복.", "turns": [ { "conversation": 1, "seq": 2 } ], "followUps": [] }
  ]
}`

func source(conv uuid.UUID) report.Source {
	turn := func(seq int32, request string) chat.WorklogTurn {
		at := time.Date(2026, 11, 4, 12, 49, 0, 0, time.UTC).Add(time.Duration(seq) * time.Minute)
		return chat.WorklogTurn{Seq: seq, Kind: "chat", Status: "completed", Request: &request, StartedAt: jsontime.InstantAt(at)}
	}
	return report.Source{Kind: report.KindConversation, ClusterName: "운영", Conversations: []chat.Worklog{{
		Conversation: chat.WorklogConversation{ID: conv, Title: "api 점검"},
		Turns:        []chat.WorklogTurn{turn(1, "파드 목록 보여줘"), turn(2, "api 가 왜 죽어?")},
	}}}
}

func expected(conv uuid.UUID) *report.Outline {
	return &report.Outline{Summary: ptr("api 재시작 원인을 메모리 한도 초과로 확인함."), Tasks: []report.Task{
		{Title: "api 재시작 원인 조사", Summary: ptr("OOMKilled 반복."), Turns: []report.TurnRef{{ConversationID: conv, Seq: 2}}, FollowUps: []string{}},
	}}
}

func ptr[T any](v T) *T { return &v }

// fake 는 받은 요청을 적고 정해 둔 답을 주는 가짜 서버다.
type fake struct {
	*httptest.Server
	headers []http.Header
	bodies  []map[string]any
	status  int
	reply   string
}

func newFake(t *testing.T, path string) *fake {
	f := &fake{status: 200}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != path {
			http.NotFound(w, r)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		f.headers, f.bodies = append(f.headers, r.Header.Clone()), append(f.bodies, body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(f.status)
		_, _ = io.WriteString(w, f.reply)
	}))
	t.Cleanup(f.Close)
	return f
}

func claudeMessage(stopReason string, content ...map[string]any) string {
	b, _ := json.Marshal(map[string]any{"id": "msg_1", "type": "message", "role": "assistant", "model": "claude-sonnet-5-5",
		"content": content, "stop_reason": stopReason, "stop_sequence": nil, "usage": map[string]any{"input_tokens": 10, "output_tokens": 20}})
	return string(b)
}

func TestClaude(t *testing.T) {
	conv := uuid.New()
	server := newFake(t, "/v1/messages")
	client := NewClaude("sk-ant-test", "claude-sonnet-5-5", "medium", option.WithBaseURL(server.URL), option.WithMaxRetries(0))

	t.Run("자료를 보내 받은 답을 대화·턴 번호로 읽는다", func(t *testing.T) {
		server.reply = claudeMessage("end_turn", map[string]any{"type": "thinking", "thinking": "", "signature": "sig"}, map[string]any{"type": "text", "text": answer})

		o, err := client.Outline(context.Background(), source(conv))

		require.NoError(t, err)
		assert.Equal(t, expected(conv), o)
		sent, header := server.bodies[0], server.headers[0]
		assert.Equal(t, "Bearer sk-ant-test", header.Get("Authorization"))
		assert.Equal(t, "server-side-fallback-2026-07-01", header.Get("Anthropic-Beta"))
		assert.Equal(t, "claude-sonnet-5-5", sent["model"])
		assert.Equal(t, "default", sent["fallbacks"])
		assert.EqualValues(t, 16000, sent["max_tokens"])
		assert.Contains(t, toJSON(sent["system"]), "Kubernetes 운영 기록")
		assert.Contains(t, toJSON(sent["messages"]), `## 대화 1: api 점검\n### 턴 1 (completed)`)
		config := sent["output_config"].(map[string]any)
		assert.Equal(t, "medium", config["effort"])
		format := config["format"].(map[string]any)
		assert.Equal(t, "json_schema", format["type"])
		assert.Equal(t, []any{"summary", "tasks"}, format["schema"].(map[string]any)["required"])
	})

	t.Run("거절했거나 다 쓰지 못했거나 부르지 못한 답은 오류다", func(t *testing.T) {
		for _, c := range []struct {
			status int
			reply  string
		}{
			{200, claudeMessage("refusal")},
			{200, claudeMessage("max_tokens", map[string]any{"type": "text", "text": `{"summary": "쓰다가`})},
			{400, `{"type": "error", "error": {"type": "invalid_request_error", "message": "bad"}}`},
		} {
			server.status, server.reply = c.status, c.reply
			_, err := client.Outline(context.Background(), source(conv))
			assert.Error(t, err, c.reply)
		}
	})
}

func responsesReply(text string) string {
	b, _ := json.Marshal(map[string]any{"status": "completed", "output": []any{
		map[string]any{"type": "reasoning", "summary": []any{}},
		map[string]any{"type": "message", "content": []any{map[string]any{"type": "output_text", "text": text}}},
	}})
	return string(b)
}

func TestOpenAI(t *testing.T) {
	conv := uuid.New()
	server := newFake(t, "/v1/responses")
	client := NewOpenAI("sk-test", "gpt-6-luna", "medium")
	client.URL = server.URL + "/v1/responses"

	t.Run("자료를 보내 받은 답을 대화·턴 번호로 읽는다", func(t *testing.T) {
		server.reply = responsesReply(answer)

		o, err := client.Outline(context.Background(), source(conv))

		require.NoError(t, err)
		assert.Equal(t, expected(conv), o)
		sent := server.bodies[0]
		assert.Equal(t, "Bearer sk-test", server.headers[0].Get("Authorization"))
		assert.Equal(t, "gpt-6-luna", sent["model"])
		assert.Contains(t, sent["input"], "## 대화 1: api 점검\n### 턴 1 (completed)")
		assert.Equal(t, false, sent["store"])
		assert.Equal(t, map[string]any{"effort": "medium"}, sent["reasoning"])
		format := sent["text"].(map[string]any)["format"].(map[string]any)
		assert.Equal(t, "json_schema", format["type"])
		assert.Equal(t, true, format["strict"])
		assert.Equal(t, "tasks", format["schema"].(map[string]any)["required"].([]any)[1])
	})

	t.Run("부르지 못했거나 다 쓰지 못했거나 JSON 이 아닌 답은 오류다", func(t *testing.T) {
		for _, c := range []struct {
			status int
			reply  string
		}{
			{429, `{}`},
			{200, `{"status": "incomplete", "output": []}`},
			{200, responsesReply("정리할 수 없습니다")},
		} {
			server.status, server.reply = c.status, c.reply
			_, err := client.Outline(context.Background(), source(conv))
			assert.Error(t, err, c.reply)
		}
	})

	t.Run("키가 없으면 부르지 않고 nil 을 준다", func(t *testing.T) {
		calls := len(server.bodies)
		off := NewOpenAI("", "gpt-6-luna", "medium")
		off.URL = server.URL + "/v1/responses"

		o, err := off.Outline(context.Background(), source(conv))

		assert.NoError(t, err)
		assert.Nil(t, o)
		assert.Len(t, server.bodies, calls)
	})
}

func completionReply(finish, content string) string {
	b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"finish_reason": finish, "message": map[string]any{"content": content}}}})
	return string(b)
}

func TestOSS(t *testing.T) {
	conv := uuid.New()
	server := newFake(t, "/v1/chat/completions")
	logger := slog.New(slog.DiscardHandler)
	oss := &OSS{Client: llm.NewChatClient(llm.Targets{Config: llm.Config{BaseURL: server.URL + "/v1/", APIKey: "oss-key", Model: "qwen"}, Logger: logger}, time.Minute), Effort: "medium"}

	t.Run("Chat Completions 로 묻고 JSON Schema 로 답 모양을 강제한다", func(t *testing.T) {
		server.reply = completionReply("stop", answer)

		assert.True(t, oss.Enabled(context.Background()))
		assert.Equal(t, expected(conv), oss.Outline(context.Background(), source(conv)))
		sent := server.bodies[0]
		assert.Equal(t, "Bearer oss-key", server.headers[0].Get("Authorization"))
		assert.Equal(t, "qwen", sent["model"])
		assert.EqualValues(t, 12000, sent["max_tokens"])
		assert.Equal(t, "medium", sent["reasoning_effort"])
		messages := sent["messages"].([]any)
		assert.Equal(t, "system", messages[0].(map[string]any)["role"])
		assert.Contains(t, messages[1].(map[string]any)["content"], "<data>")
		format := sent["response_format"].(map[string]any)
		assert.Equal(t, "json_schema", format["type"])
		assert.Equal(t, "report_outline", format["json_schema"].(map[string]any)["name"])
	})

	t.Run("끊겼거나 부르지 못했거나 JSON 이 아닌 답은 오류 없이 nil", func(t *testing.T) {
		for _, c := range []struct {
			status int
			reply  string
		}{
			{200, completionReply("length", `{"summary": "쓰다`)},
			{500, `{}`},
			{200, completionReply("stop", "정리할 수 없습니다")},
			{200, `not json`},
		} {
			server.status, server.reply = c.status, c.reply
			assert.Nil(t, oss.Outline(context.Background(), source(conv)), c.reply)
		}
	})

	t.Run("주소나 모델이 없으면 꺼져 있다", func(t *testing.T) {
		off := &OSS{Client: llm.NewChatClient(llm.Targets{Config: llm.Config{BaseURL: server.URL}, Logger: logger}, time.Minute)}
		assert.False(t, off.Enabled(context.Background()))
	})
}

type fakeOSS struct {
	enabled bool
	out     *report.Outline
	calls   int
}

func (f *fakeOSS) Enabled(context.Context) bool { return f.enabled }
func (f *fakeOSS) Outline(context.Context, report.Source) *report.Outline {
	f.calls++
	return f.out
}

type fakePrimary struct {
	out   *report.Outline
	calls int
}

func (f *fakePrimary) Outline(context.Context, report.Source) (*report.Outline, error) {
	f.calls++
	return f.out, nil
}

func TestFallback(t *testing.T) {
	ossOutline, primaryOutline := &report.Outline{Summary: ptr("oss")}, &report.Outline{Summary: ptr("primary")}
	logger := slog.New(slog.DiscardHandler)

	t.Run("오픈소스 모델이 켜져 있으면 그 모델이 정리한다", func(t *testing.T) {
		primary := &fakePrimary{out: primaryOutline}
		o, _ := (&Fallback{OSS: &fakeOSS{enabled: true, out: ossOutline}, Primary: primary, Logger: logger}).Outline(context.Background(), report.Source{})
		assert.Same(t, ossOutline, o)
		assert.Zero(t, primary.calls)
	})

	t.Run("오픈소스 모델이 답하지 못하면 원래 모델이 정리한다", func(t *testing.T) {
		o, _ := (&Fallback{OSS: &fakeOSS{enabled: true}, Primary: &fakePrimary{out: primaryOutline}, Logger: logger}).Outline(context.Background(), report.Source{})
		assert.Same(t, primaryOutline, o)
	})

	t.Run("오픈소스 모델이 꺼져 있으면 부르지 않고 원래 모델이 정리한다", func(t *testing.T) {
		oss := &fakeOSS{enabled: false, out: ossOutline}
		o, _ := (&Fallback{OSS: oss, Primary: &fakePrimary{out: primaryOutline}, Logger: logger}).Outline(context.Background(), report.Source{})
		assert.Same(t, primaryOutline, o)
		assert.Zero(t, oss.calls)
	})
}

func toJSON(v any) string {
	b, _ := json.Marshal(v)
	return strings.ReplaceAll(string(b), `<`, "<")
}
