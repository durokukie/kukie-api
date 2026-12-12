package cluster

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Kotlin VllmChatLineTest 를 옮긴 것이다.
func TestVllmLine(t *testing.T) {
	str := func(s string) *string { return &s }
	n := func(v int64) *int64 { return &v }
	t.Run("답과 추론을 읽는다", func(t *testing.T) {
		line, err := parseVllmLine(`data: {"choices":[{"delta":{"content":"안녕","reasoning":"생각"}}]}`)
		require.NoError(t, err)
		assert.Equal(t, &vllmLine{content: str("안녕"), reasoning: str("생각")}, line)
	})
	t.Run("옛 vLLM 의 reasoning_content 도 추론으로 읽는다", func(t *testing.T) {
		line, err := parseVllmLine(`data:{"choices":[{"delta":{"reasoning_content":"생각"}}]}`)
		require.NoError(t, err)
		assert.Equal(t, str("생각"), line.reasoning)
	})
	t.Run("빈 내용은 없는 것으로 보고 끝난 이유와 사용량을 읽는다", func(t *testing.T) {
		line, err := parseVllmLine(`data: {"choices":[{"delta":{"content":""},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":4,"total_tokens":7}}`)
		require.NoError(t, err)
		assert.Nil(t, line.content)
		assert.Equal(t, str("stop"), line.finishReason)
		assert.Equal(t, &chatUsage{n(3), n(4), n(7)}, line.usage)
	})
	t.Run("choices 가 빈 사용량 청크를 읽는다", func(t *testing.T) {
		line, err := parseVllmLine(`data: {"choices":[],"usage":{"completion_tokens":4,"prompt_tokens":1.5}}`)
		require.NoError(t, err)
		assert.Equal(t, &chatUsage{CompletionTokens: n(4)}, line.usage)
	})
	t.Run("DONE 은 끝이다", func(t *testing.T) {
		line, err := parseVllmLine("data: [DONE]")
		require.NoError(t, err)
		assert.True(t, line.end)
	})
	t.Run("data 줄이 아니면 무시한다", func(t *testing.T) {
		for _, l := range []string{"", ": keep-alive", "event: message", "id: 1"} {
			line, err := parseVllmLine(l)
			assert.NoError(t, err)
			assert.Nil(t, line, l)
		}
	})
	t.Run("깨졌거나 오류인 줄은 원문과 원인 없이 실패한다", func(t *testing.T) {
		for _, l := range []string{"data: 깨진 JSON 비밀문구", `data: ["비밀문구"]`, `data: {"error":{"message":"비밀문구"}}`} {
			_, err := parseVllmLine(l)
			assert.True(t, errors.Is(err, ErrGPUClusterAPIFailed), l)
			assert.NotContains(t, err.Error(), "비밀문구")
		}
	})
}

// Kotlin ModelChatRelayTest 를 옮긴 것이다 (사용자 잠금은 Redis 라 app 시험에서 본다).
func TestModelChatSlots(t *testing.T) {
	t.Run("서버의 대화 수 상한을 넘으면 잡은 잠금을 풀고 거절한다", func(t *testing.T) {
		svc := &GPUService{settings: GPUSettings{ChatMaxStreams: 0}}
		chat := newModelChat(svc, nil)
		select {
		case chat.slots <- struct{}{}:
			t.Fatal("상한 0 인데 슬롯을 잡았다")
		default:
		}
	})
}
