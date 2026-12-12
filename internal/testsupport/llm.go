package testsupport

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
)

// FakeLLM 은 오픈소스 모델 서버(OpenAI 호환 /v1/chat/completions) 흉내다. 받은 요청을 적고 정해 둔 답을 준다.
// 비교 잡에서 Kotlin·Go 서버를 각자 하나씩에 붙여, 두 서버가 AI 에 보낸 것(프롬프트·스키마)과 그 답으로 만든 보고서를 비교한다.
type FakeLLM struct {
	*httptest.Server
	mu       sync.Mutex
	requests []map[string]any
	// Answer 는 답의 content 다 (JSON 글자).
	Answer string
}

// StartFakeLLM 을 띄운다. 끝나면 Close 한다.
func StartFakeLLM(answer string) *FakeLLM {
	f := &FakeLLM{Answer: answer}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		if json.Unmarshal(raw, &body) != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		f.requests = append(f.requests, body)
		answer := f.Answer
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{
			"index": 0, "finish_reason": "stop", "message": map[string]any{"role": "assistant", "content": answer},
		}}})
	}))
	return f
}

// Take 는 지난번 Take 뒤로 받은 요청들을 주고 비운다.
func (f *FakeLLM) Take() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.requests
	f.requests = nil
	return out
}

// SetAnswer 는 다음 답을 바꾼다.
func (f *FakeLLM) SetAnswer(answer string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Answer = answer
}
