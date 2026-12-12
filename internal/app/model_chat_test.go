package app

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/durokukie/kukie-api/internal/testsupport"
)

// Kotlin ModelChatStreamIntegrationTest 와 GpuClusterIntegrationTest 의 대화 경우를 옮긴 것이다.
// 진짜 HTTP 서버로 브라우저 → 서버 → 가짜 Kubernetes API 서비스 프록시(EKS 토큰)를 잇는다. 끊김 전달은 녹음기로 알 수 없다.

const (
	chatBody = `{"messages":[{"role":"user","content":"안녕"}]}`
	canary   = "카나리아-비밀문구-7f3a"
)

type sseEvent struct{ name, data string }

func (e sseEvent) json(t *testing.T) map[string]any {
	var m map[string]any
	require.NoError(t, json.Unmarshal([]byte(e.data), &m), e.data)
	return m
}

// chatStream 은 브라우저 쪽이다. SSE 를 바이트 그대로 읽어 몰려서 오는지 볼 수 있게 한다.
type chatStream struct {
	res    *http.Response
	reader *bufio.Reader
}

func (c *chatStream) nextRaw() (string, bool) {
	line, err := c.reader.ReadString('\n')
	if err != nil && line == "" {
		return "", false
	}
	return strings.TrimRight(line, "\n"), true
}

// nextEvent 는 다음 이벤트다. 주석(keep-alive)은 건너뛴다. 끝나면 이름이 빈 이벤트다.
func (c *chatStream) nextEvent() sseEvent {
	var ev sseEvent
	for {
		line, ok := c.nextRaw()
		if !ok {
			return ev
		}
		switch {
		case line == "":
			if ev.name != "" || ev.data != "" {
				return ev
			}
		case strings.HasPrefix(line, "event:"):
			ev.name = strings.TrimPrefix(line, "event:")
		case strings.HasPrefix(line, "data:"):
			ev.data = strings.TrimPrefix(line, "data:")
		}
	}
}

func (c *chatStream) readAll() []sseEvent {
	var out []sseEvent
	for {
		ev := c.nextEvent()
		if ev.name == "" {
			return out
		}
		out = append(out, ev)
	}
}

func (c *chatStream) body() string {
	raw, _ := io.ReadAll(c.reader)
	return string(raw)
}

func (c *chatStream) close() { _ = c.res.Body.Close() }

type chatEnv struct {
	*awsEnv
	server *httptest.Server
	logs   *lockedBuffer
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func newChatEnv(t *testing.T) *chatEnv {
	e := newAWSEnv(t, map[string]string{"CLUSTER_GPU_CHATTIMEOUT": "PT6S", "CLUSTER_GPU_CHATHEARTBEAT": "PT0.2S"})
	logs := &lockedBuffer{}
	e.GPU.WithLogger(slog.New(slog.NewTextHandler(logs, nil)))
	server := httptest.NewServer(e.Echo)
	t.Cleanup(server.Close)
	return &chatEnv{awsEnv: e, server: server, logs: logs}
}

func (c *chatEnv) open(t *testing.T, s gpuSetup, body string) *chatStream {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, c.server.URL+"/clusters/"+s.clusterID+"/gpu/served-models/"+servedName+"/chat",
		strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set(s.h[0], s.h[1])
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	res, err := http.DefaultClient.Do(req) //nolint:bodyclose // chatStream.close 가 닫는다
	require.NoError(t, err)
	return &chatStream{res: res, reader: bufio.NewReader(res.Body)}
}

func (c *chatEnv) cluster(t *testing.T) gpuSetup {
	s := c.eksCluster("ADMIN", "full", false, star())
	c.readyModel()
	return s
}

func eventually(t *testing.T, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("시간 안에 되지 않았습니다: " + msg)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// 가짜 모델 쪽 도우미
func startSSE(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(200)
	w.(http.Flusher).Flush()
}

func sendData(w http.ResponseWriter, data string) bool {
	_, err := io.WriteString(w, "data: "+data+"\n\n")
	w.(http.Flusher).Flush()
	return err == nil
}

// sendUntilClosed 는 서버가 끊을 때까지 조각을 보내고 closed 를 닫는다.
func sendUntilClosed(w http.ResponseWriter, r *http.Request, closed chan struct{}, every time.Duration) {
	defer close(closed)
	for {
		select {
		case <-r.Context().Done():
			return
		case <-time.After(every):
		}
		if !sendData(w, `{"choices":[{"delta":{"content":"."}}]}`) {
			return
		}
	}
}

func (c *chatEnv) lockKeys(t *testing.T) []string {
	return c.rdb.Client.Keys(t.Context(), "model-chat:*").Val()
}

func TestModelChatStream(t *testing.T) {
	c := newChatEnv(t)

	t.Run("답을 받는 대로 흘려보내고 마지막에 사용량과 속도를 알린다", func(t *testing.T) {
		s := c.cluster(t)
		secondAllowed := make(chan struct{})
		c.kube.SetChat(func(w http.ResponseWriter, r *http.Request) {
			startSSE(w)
			sendData(w, `{"choices":[{"delta":{"reasoning":"생각"}}]}`)
			select {
			case <-secondAllowed:
			case <-time.After(5 * time.Second):
			}
			sendData(w, `{"choices":[{"delta":{"content":"안녕"}}]}`)
			sendData(w, `{"choices":[{"delta":{},"finish_reason":"stop"}]}`)
			sendData(w, `{"choices":[],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`)
			sendData(w, "[DONE]")
		})
		stream := c.open(t, s, `{"messages":[{"role":"system","content":"짧게"},{"role":"user","content":"안녕?"}]}`)
		defer stream.close()
		first := stream.nextEvent()
		// 다음 조각을 모델이 보내기 전에 첫 조각이 도착했다. 어딘가 모아 두었다면 여기서 멈춘다
		assert.Equal(t, "delta", first.name)
		close(secondAllowed)
		second, done := stream.nextEvent(), stream.nextEvent()
		assert.Equal(t, 200, stream.res.StatusCode)
		assert.Contains(t, stream.res.Header.Get("Content-Type"), "text/event-stream")
		assert.Equal(t, "no", stream.res.Header.Get("X-Accel-Buffering"))
		assert.Contains(t, stream.res.Header.Get("Cache-Control"), "no-cache")
		assert.Equal(t, `{"content":null,"reasoning":"생각"}`, first.data)
		assert.Equal(t, `{"content":"안녕","reasoning":null}`, second.data)
		assert.Equal(t, "done", done.name)
		d := done.json(t)
		assert.Equal(t, map[string]any{"promptTokens": 3.0, "completionTokens": 2.0, "totalTokens": 5.0}, d["usage"])
		assert.Equal(t, "stop", d["finishReason"])
		assert.IsType(t, 0.0, d["ttftMs"])
		assert.IsType(t, 0.0, d["tokensPerSecond"])
		assert.Equal(t, "", stream.nextEvent().name)

		calls := c.kube.ChatCalls()
		require.Len(t, calls, 1)
		var sent map[string]any
		require.NoError(t, json.Unmarshal(calls[0].Body, &sent))
		// 모델 이름은 서버가 ServedModel 에서 정하고 기본값을 넣는다
		assert.Equal(t, "openai/gpt-oss-20b", sent["model"])
		assert.Equal(t, 512.0, sent["max_tokens"])
		assert.NotContains(t, sent, "temperature")
		assert.Equal(t, true, sent["stream"])
		assert.Equal(t, map[string]any{"include_usage": true}, sent["stream_options"])
		assert.Len(t, sent["messages"], 2)
		assert.Equal(t, "/api/v1/namespaces/llm/services/gpt-oss-20b:http/proxy/v1/chat/completions", calls[0].Path)
		assert.Contains(t, calls[0].Authorization, "Bearer k8s-aws-v1.")
		eventually(t, func() bool {
			return strings.Contains(c.logs.String(), "outcome=done promptTokens=3 completionTokens=2")
		}, "끝난 로그")
	})

	t.Run("요청의 최대 토큰과 온도를 모델에 넘긴다", func(t *testing.T) {
		s := c.cluster(t)
		c.kube.SetChat(func(w http.ResponseWriter, _ *http.Request) { startSSE(w); sendData(w, "[DONE]") })
		stream := c.open(t, s, `{"messages":[{"role":"user","content":"x"}],"maxTokens":2048,"temperature":0.5}`)
		stream.readAll()
		stream.close()
		var sent map[string]any
		require.NoError(t, json.Unmarshal(c.kube.ChatCalls()[0].Body, &sent))
		assert.Equal(t, 2048.0, sent["max_tokens"])
		assert.Equal(t, 0.5, sent["temperature"])
	})

	t.Run("모델이 말이 없는 동안 keep-alive 를 보내 첫 바이트와 간격을 지킨다", func(t *testing.T) {
		s := c.cluster(t)
		answer := make(chan struct{})
		c.kube.SetChat(func(w http.ResponseWriter, _ *http.Request) {
			select {
			case <-answer:
			case <-time.After(5 * time.Second):
			}
			startSSE(w)
			sendData(w, "[DONE]")
		})
		stream := c.open(t, s, chatBody)
		defer stream.close()
		// 모델이 응답 헤더도 보내기 전에 keep-alive 가 먼저 온다
		for range 3 {
			line := ""
			for line == "" {
				line, _ = stream.nextRaw()
			}
			assert.Equal(t, ":keep-alive", line)
		}
		close(answer)
		var names []string
		for _, ev := range stream.readAll() {
			names = append(names, ev.name)
		}
		assert.Equal(t, []string{"done"}, names)
	})

	t.Run("브라우저가 끊으면 상위 연결도 끊고 잠금을 풀어 다시 대화할 수 있다", func(t *testing.T) {
		s := c.cluster(t)
		closed := make(chan struct{})
		c.kube.SetChat(func(w http.ResponseWriter, r *http.Request) {
			startSSE(w)
			sendUntilClosed(w, r, closed, 20*time.Millisecond)
		})
		stream := c.open(t, s, chatBody)
		assert.Equal(t, "delta", stream.nextEvent().name)
		stream.close()
		select {
		case <-closed:
		case <-time.After(5 * time.Second):
			t.Fatal("상위 연결이 끊기지 않았다")
		}
		// 잠금 만료(2분)를 기다리지 않고 바로 풀린다
		eventually(t, func() bool { return len(c.lockKeys(t)) == 0 }, "잠금 풀림")
		c.kube.SetChat(func(w http.ResponseWriter, _ *http.Request) { startSSE(w); sendData(w, "[DONE]") })
		again := c.open(t, s, chatBody)
		assert.Equal(t, 200, again.res.StatusCode)
		again.readAll()
		again.close()
		eventually(t, func() bool { return strings.Contains(c.logs.String(), "outcome=aborted") }, "aborted 로그")
		assert.NotContains(t, c.logs.String(), "잠금을 풀지 못했습니다")
	})

	t.Run("모델이 말이 없을 때 브라우저가 끊어도 keep-alive 쓰기로 알아채고 상위 연결을 끊는다", func(t *testing.T) {
		s := c.cluster(t)
		closed, answering := make(chan struct{}), make(chan struct{})
		c.kube.SetChat(func(w http.ResponseWriter, r *http.Request) {
			startSSE(w)
			close(answering)
			<-r.Context().Done()
			close(closed)
		})
		stream := c.open(t, s, chatBody)
		<-answering
		stream.close()
		select {
		case <-closed:
		case <-time.After(5 * time.Second):
			t.Fatal("상위 연결이 끊기지 않았다")
		}
		eventually(t, func() bool { return len(c.lockKeys(t)) == 0 }, "잠금 풀림")
	})

	t.Run("같은 사용자의 두 번째 대화는 MODEL_CHAT_BUSY 고 다른 사용자는 된다", func(t *testing.T) {
		s := c.cluster(t)
		other := c.eksCluster("ADMIN", "full", false, star())
		c.readyModel()
		finish, answering := make(chan struct{}), make(chan struct{}, 2)
		c.kube.SetChat(func(w http.ResponseWriter, _ *http.Request) {
			startSSE(w)
			answering <- struct{}{}
			select {
			case <-finish:
			case <-time.After(5 * time.Second):
			}
			sendData(w, "[DONE]")
		})
		first := c.open(t, s, chatBody)
		<-answering
		second := c.open(t, s, chatBody)
		otherStream := c.open(t, other, chatBody)
		assert.Equal(t, 429, second.res.StatusCode)
		assert.Contains(t, second.res.Header.Get("Content-Type"), "application/json")
		assert.Contains(t, second.body(), `"MODEL_CHAT_BUSY"`)
		second.close()
		assert.Equal(t, 200, otherStream.res.StatusCode)
		close(finish)
		first.readAll()
		otherStream.readAll()
		first.close()
		otherStream.close()
	})

	t.Run("응답 전체 시간 상한이 지나면 error 이벤트로 끝내고 상위 연결을 끊는다", func(t *testing.T) {
		s := c.cluster(t)
		closed := make(chan struct{})
		c.kube.SetChat(func(w http.ResponseWriter, r *http.Request) {
			startSSE(w)
			sendUntilClosed(w, r, closed, 200*time.Millisecond)
		})
		stream := c.open(t, s, chatBody)
		events := stream.readAll()
		stream.close()
		require.NotEmpty(t, events)
		last := events[len(events)-1]
		assert.Equal(t, "error", last.name)
		assert.Equal(t, "MODEL_CHAT_TIMEOUT", last.json(t)["code"])
		select {
		case <-closed:
		case <-time.After(5 * time.Second):
			t.Fatal("상위 연결이 끊기지 않았다")
		}
		eventually(t, func() bool { return strings.Contains(c.logs.String(), "outcome=timeout") }, "timeout 로그")
		eventually(t, func() bool { return len(c.lockKeys(t)) == 0 }, "잠금 풀림")
	})

	for status, code := range map[int]string{401: "GPU_SERVING_DENIED", 403: "GPU_SERVING_DENIED", 404: "MODEL_NOT_READY", 503: "MODEL_NOT_READY",
		400: "MODEL_CHAT_REJECTED", 429: "MODEL_CHAT_BUSY", 500: "GPU_CLUSTER_API_FAILED"} {
		t.Run("대화 요청을 상위가 거절하면 error 이벤트로 알리고 응답 본문을 옮기지 않는다: "+strconv.Itoa(status), func(t *testing.T) {
			s := c.cluster(t)
			c.kube.SetChat(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status); _, _ = io.WriteString(w, canary) })
			stream := c.open(t, s, chatBody)
			body := stream.body()
			stream.close()
			assert.Equal(t, 200, stream.res.StatusCode)
			assert.NotContains(t, body, canary)
			assert.Contains(t, body, "event:error")
			assert.Contains(t, body, code)
		})
	}

	t.Run("DONE 도 끝난 이유도 없이 응답이 끝나면 잘린 것으로 보고 error 이벤트로 끝난다", func(t *testing.T) {
		s := c.cluster(t)
		c.kube.SetChat(func(w http.ResponseWriter, _ *http.Request) {
			startSSE(w)
			sendData(w, `{"choices":[{"delta":{"content":"앞부분"}}]}`)
		})
		stream := c.open(t, s, chatBody)
		events := stream.readAll()
		stream.close()
		require.Len(t, events, 2)
		assert.Equal(t, [2]string{"delta", "error"}, [2]string{events[0].name, events[1].name})
		assert.Equal(t, "GPU_CLUSTER_API_FAILED", events[1].json(t)["code"])
	})

	t.Run("상위 연결이 도중에 끊기면 done 없이 error 이벤트로 끝난다", func(t *testing.T) {
		s := c.cluster(t)
		c.kube.SetChat(func(w http.ResponseWriter, _ *http.Request) {
			// 약속한 길이를 다 보내지 않고 연결을 닫는다
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Content-Length", "100000")
			w.WriteHeader(200)
			sendData(w, `{"choices":[{"delta":{"content":"앞부분"}}]}`)
		})
		stream := c.open(t, s, chatBody)
		events := stream.readAll()
		stream.close()
		require.Len(t, events, 2)
		assert.Equal(t, [2]string{"delta", "error"}, [2]string{events[0].name, events[1].name})
		assert.Equal(t, "GPU_CLUSTER_API_FAILED", events[1].json(t)["code"])
	})

	t.Run("대화 시작을 거절하면 일반 JSON 오류다", func(t *testing.T) {
		s := c.cluster(t)
		c.kube.SetServedModel(servedName, testsupport.ServedModel(servedName, "openai/gpt-oss-20b", "Loading"))
		stream := c.open(t, s, chatBody)
		defer stream.close()
		assert.Equal(t, 409, stream.res.StatusCode)
		assert.Contains(t, stream.res.Header.Get("Content-Type"), "application/json")
		assert.Contains(t, stream.body(), `"MODEL_NOT_READY"`)
		assert.Empty(t, c.kube.ChatCalls())
	})

	t.Run("메시지 내용은 어떤 흐름에서도 로그와 Redis 에 남지 않는다", func(t *testing.T) {
		s := c.cluster(t)
		chat := `{"messages":[{"role":"user","content":"` + canary + `"}]}`
		run := func(h http.HandlerFunc) {
			c.kube.SetChat(h)
			stream := c.open(t, s, chat)
			stream.body()
			stream.close()
			eventually(t, func() bool { return len(c.lockKeys(t)) == 0 }, "잠금 풀림")
		}
		run(func(w http.ResponseWriter, _ *http.Request) {
			startSSE(w)
			sendData(w, `{"choices":[{"delta":{"content":"`+canary+`","reasoning":"`+canary+`"},"finish_reason":"stop"}],"usage":{"completion_tokens":1}}`)
			sendData(w, "[DONE]")
		})
		run(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(500)
			_, _ = io.WriteString(w, `{"error":"`+canary+`"}`)
		})
		run(func(w http.ResponseWriter, _ *http.Request) {
			startSSE(w)
			sendData(w, `{"error":{"message":"`+canary+`"}}`)
		})
		run(func(w http.ResponseWriter, _ *http.Request) { startSSE(w); sendData(w, "{"+canary) })
		for _, body := range []string{`{"messages":[{"role":"tool","content":"` + canary + `"}]}`, `{"messages":[{"role":"user","content":"` + canary} {
			stream := c.open(t, s, body)
			assert.Equal(t, 400, stream.res.StatusCode)
			assert.NotContains(t, stream.body(), canary)
			stream.close()
		}
		assert.Contains(t, string(c.kube.ChatCalls()[0].Body), canary)
		assert.Contains(t, c.logs.String(), "GPU 조작 끝: user=")
		assert.NotContains(t, c.logs.String(), canary)
		assert.NotContains(t, c.logs.String(), "k8s-aws-v1.")
		for _, key := range c.rdb.Client.Keys(t.Context(), "*").Val() {
			assert.NotContains(t, key, canary)
			if c.rdb.Client.Type(t.Context(), key).Val() == "string" {
				assert.NotContains(t, c.rdb.Client.Get(t.Context(), key).Val(), canary)
			}
		}
	})
}

func TestModelChatStart(t *testing.T) {
	e := newAWSEnv(t, nil)
	post := func(s gpuSetup, name, body string, accept ...string) (int, map[string]any) {
		h := append([]string{}, s.h...)
		h = append(h, accept...)
		return e.json("POST", e.servedPath(s, name, "chat"), body, h)
	}

	t.Run("모델이 Ready 가 아니거나 지우는 중이면 대화를 시작하지 않고 MODEL_NOT_READY 다", func(t *testing.T) {
		s := e.eksCluster("ADMIN", "full", false, star())
		for _, state := range []map[string]any{
			testsupport.ServedModel(servedName, "openai/gpt-oss-20b", "Loading"),
			testsupport.ServedModel(servedName, "openai/gpt-oss-20b", "Stopped"),
			testsupport.ServedModel(servedName, "openai/gpt-oss-20b", ""),
			withState(func(o map[string]any) { o["metadata"].(map[string]any)["deletionTimestamp"] = "2026-12-12T00:00:00Z" }),
		} {
			e.kube.SetServedModel(servedName, state)
			status, body := post(s, servedName, chatBody)
			assert.Equal(t, [2]any{409, "MODEL_NOT_READY"}, [2]any{status, body["code"]})
		}
	})

	t.Run("스트림을 기다리는 요청의 거절도 JSON 본문으로 받는다", func(t *testing.T) {
		s := e.eksCluster("ADMIN", "limited", false, star())
		rec := e.do("POST", e.servedPath(s, servedName, "chat"), chatBody, append(append([]string{}, s.h...), "Accept", "text/event-stream")...)
		assert.Equal(t, 403, rec.Code)
		assert.Contains(t, rec.Header().Get("Content-Type"), "application/json")
		assert.Contains(t, rec.Body.String(), `"GPU_SERVING_DENIED"`)
	})

	t.Run("없는 모델과 대화하면 404 다", func(t *testing.T) {
		s := e.eksCluster("ADMIN", "full", false, star())
		status, body := post(s, servedName, chatBody)
		assert.Equal(t, [2]any{404, "SERVED_MODEL_NOT_FOUND"}, [2]any{status, body["code"]})
	})

	t.Run("쿠버네티스 이름이 아니면 쿠버네티스를 부르지 않고 대화가 404 다", func(t *testing.T) {
		s := e.eksCluster("ADMIN", "full", false, star())
		before := e.kube.Calls()
		status, body := post(s, "Bad_Name", chatBody)
		assert.Equal(t, [2]any{404, "SERVED_MODEL_NOT_FOUND"}, [2]any{status, body["code"]})
		assert.Equal(t, before, e.kube.Calls())
	})

	t.Run("ServedModel 의 모델 이름이 규칙에 맞지 않으면 그 값을 쓰지 않고 실패로 알린다", func(t *testing.T) {
		s := e.eksCluster("ADMIN", "full", false, star())
		e.kube.SetServedModel(servedName, testsupport.ServedModel(servedName, "bad model\nforged=log", "Ready"))
		status, body := post(s, servedName, chatBody)
		assert.Equal(t, [2]any{502, "GPU_CLUSTER_API_FAILED"}, [2]any{status, body["code"]})
	})

	t.Run("팀 Admin 이 아니거나 limited 면 대화를 거부한다", func(t *testing.T) {
		member := e.eksCluster("MEMBER", "full", false, star())
		status, body := post(member, servedName, chatBody)
		assert.Equal(t, [2]any{403, "NOT_TEAM_ADMIN"}, [2]any{status, body["code"]})
		limited := e.eksCluster("ADMIN", "limited", false, star())
		status, body = post(limited, servedName, chatBody)
		assert.Equal(t, [2]any{403, "GPU_SERVING_DENIED"}, [2]any{status, body["code"]})
	})

	t.Run("대화 요청 형식이 틀리면 쿠버네티스를 부르지 않고 400 이다", func(t *testing.T) {
		s := e.eksCluster("ADMIN", "full", false, star())
		before := e.kube.Calls()
		for _, body := range []string{
			`{"messages":[]}`, `{}`, `{"messages":[null]}`, `{"messages":[{"role":"tool","content":"x"}]}`, `{"messages":[{"role":"user"}]}`,
			`{"messages":[{"content":"x"}]}`, `{"messages":[{"role":"user","content":"x"}],"maxTokens":0}`,
			`{"messages":[{"role":"user","content":"x"}],"maxTokens":2049}`, `{"messages":[{"role":"user","content":"x"}],"temperature":-0.1}`,
			`{"messages":[{"role":"user","content":"x"}],"temperature":2.1}`,
		} {
			status, out := post(s, servedName, body)
			assert.Equal(t, [2]any{400, "BAD_REQUEST"}, [2]any{status, out["code"]}, body)
		}
		assert.Equal(t, before, e.kube.Calls())
		_, out := post(s, servedName, `{"messages":[]}`)
		assert.Equal(t, "메시지가 하나 이상 있어야 합니다.", out["message"])
		_, out = post(s, servedName, `{"messages":[{"role":"tool","content":"x"}]}`)
		assert.Equal(t, "role 은 system, user, assistant 중 하나여야 합니다.", out["message"])
	})

	t.Run("대화 요청이 크기 상한을 넘으면 413 이다", func(t *testing.T) {
		s := e.eksCluster("ADMIN", "full", false, star())
		huge := strings.Repeat("가", 1024*1024/3+1)
		status, body := post(s, servedName, `{"messages":[{"role":"user","content":"`+huge+`"}]}`)
		assert.Equal(t, [2]any{413, "MODEL_CHAT_TOO_LARGE"}, [2]any{status, body["code"]})
	})
}
