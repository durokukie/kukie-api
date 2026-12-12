package cluster

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	goredis "github.com/redis/go-redis/v9"

	"github.com/durokukie/kukie-api/internal/apperr"
)

// 모델 대화 (Kotlin ModelChatRelay·RedisModelChatLock·AwsEksAccessGateway.openModelChat)
const (
	// chatLockTTL: 서버가 죽었을 때 사용자가 이만큼 기다린다. 멈춘 브라우저에 쓰느라 심장 박동이 늦어져도 풀리지 않을 만큼은 둔다
	chatLockTTL         = 2 * time.Minute
	chatMaxLineBytes    = 1024 * 1024
	chatMaxBytes        = 64 * 1024 * 1024
	chatDefaultMaxToken = 512
	// ChatMaxRequestBytes 는 대화 요청 본문 상한이다 (Kotlin ModelChatBodyLimit.MAX_BYTES).
	ChatMaxRequestBytes = 1024 * 1024
	servingPortName     = "http"
)

// ChatMessage 는 대화 한 줄이다. 내용은 로그·오류에 넣지 않는다.
type ChatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// ChatInput 은 Kotlin ModelChatCommand 다.
type ChatInput struct {
	Messages    []ChatMessage
	MaxTokens   *int
	Temperature *float64
}

// chatUsage 는 Kotlin ModelChatUsage 다.
type chatUsage struct {
	PromptTokens     *int64 `json:"promptTokens"`
	CompletionTokens *int64 `json:"completionTokens"`
	TotalTokens      *int64 `json:"totalTokens"`
}

// modelChat 은 사용자당 1건(Redis 잠금)과 서버 한 대의 대화 수(슬롯)를 지킨다.
type modelChat struct {
	svc    *GPUService
	rdb    *goredis.Client
	slots  chan struct{}
	logger *slog.Logger
}

func newModelChat(svc *GPUService, logger *slog.Logger) *modelChat {
	n := svc.settings.ChatMaxStreams
	if n < 0 {
		n = 0
	}
	return &modelChat{svc: svc, slots: make(chan struct{}, n), logger: logger}
}

// WithRedis 는 사용자당 대화 잠금을 둘 Redis 다.
func (s *GPUService) WithRedis(rdb *goredis.Client) *GPUService {
	s.chat.rdb = rdb
	return s
}

func chatLockKey(userID uuid.UUID) string { return "model-chat:lock:" + userID.String() }

// Kotlin RedisModelChatLock 의 스크립트
var (
	chatExpireIfOwner  = goredis.NewScript(`if redis.call('get', KEYS[1]) == ARGV[1] then return redis.call('pexpire', KEYS[1], ARGV[2]) else return 0 end`)
	chatReleaseIfOwner = goredis.NewScript(`if redis.call('get', KEYS[1]) == ARGV[1] then return redis.call('del', KEYS[1]) else return 0 end`)
)

// ChatRun 은 시작을 허락받은 대화 하나다. Stream 이 끝나면 잠금과 슬롯을 놓는다.
type ChatRun struct {
	chat         *modelChat
	userID       uuid.UUID
	clusterID    uuid.UUID
	cred         eksCredential
	endpoint     EKSEndpoint
	name, model  string
	body         []byte
	lease        string
	startedAt    time.Time
	firstTokenAt *time.Time
	lastTokenAt  *time.Time
	finishReason *string
	usage        *chatUsage
	writeMu      sync.Mutex
	clientGone   bool
	timedOut     bool
	stateMu      sync.Mutex
	releaseOnce  sync.Once
}

// StartChat 은 시작하기 전에 알 수 있는 거절을 오류(일반 JSON)로 준다. 시작한 뒤의 실패는 SSE error 이벤트다.
func (s *GPUService) StartChat(ctx context.Context, clusterID, userID uuid.UUID, name string, in ChatInput) (*ChatRun, error) {
	c, access, err := s.servingAccess(ctx, clusterID, userID, name)
	if err != nil {
		return nil, err
	}
	maxTokens := chatDefaultMaxToken
	if in.MaxTokens != nil {
		maxTokens = *in.MaxTokens
	}
	var run *ChatRun
	action := fmt.Sprintf("start-chat namespace=%s name=%s maxTokens=%d", servingNamespace, name, maxTokens)
	err = s.audit.Record(ctx, userID, clusterID, action, func() error {
		if !access.serving {
			return ErrGPUServingDenied
		}
		endpoint, err := endpointOf(c)
		if err != nil {
			return err
		}
		state, err := s.getServedModel(ctx, access.cred, endpoint, name)
		if err != nil {
			return err
		}
		if deref(state.phase) != phaseReady || state.deleting {
			return ErrModelNotReady
		}
		if state.model == nil || !ValidModel(*state.model) {
			return ErrGPUClusterAPIFailed
		}
		body, err := chatRequestBody(*state.model, in, maxTokens)
		if err != nil {
			return err
		}
		run = &ChatRun{chat: s.chat, userID: userID, clusterID: clusterID, cred: access.cred, endpoint: endpoint, name: name,
			model: *state.model, body: body}
		return s.chat.acquire(ctx, run)
	})
	if err != nil {
		return nil, err
	}
	return run, nil
}

// chatRequestBody 는 vLLM(OpenAI 호환) 요청이다. 모델 이름은 서버가 ServedModel 에서 정한다.
func chatRequestBody(model string, in ChatInput, maxTokens int) ([]byte, error) {
	type options struct {
		IncludeUsage bool `json:"include_usage"`
	}
	body := struct {
		Model         string        `json:"model"`
		Messages      []ChatMessage `json:"messages"`
		MaxTokens     int           `json:"max_tokens"`
		Temperature   *float64      `json:"temperature,omitempty"`
		Stream        bool          `json:"stream"`
		StreamOptions options       `json:"stream_options"`
	}{model, in.Messages, maxTokens, in.Temperature, true, options{true}}
	return marshalNoEscape(body)
}

// marshalNoEscape 는 Jackson 처럼 <, >, & 를 그대로 둔 JSON 이다 (끝의 줄바꿈 없이).
func marshalNoEscape(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// acquire 는 사용자당 1건을 넘거나 이 서버의 대화 수 상한을 넘으면 MODEL_CHAT_BUSY 다.
func (m *modelChat) acquire(ctx context.Context, run *ChatRun) error {
	if m.rdb == nil {
		return errors.New("모델 대화 잠금에 쓸 Redis 가 없습니다")
	}
	token := uuid.NewString()
	ok, err := m.rdb.SetNX(ctx, chatLockKey(run.userID), token, chatLockTTL).Result()
	if err != nil {
		return err
	}
	if !ok {
		return ErrModelChatBusy
	}
	select {
	case m.slots <- struct{}{}:
	default:
		m.releaseLock(ctx, run.userID, token)
		return ErrModelChatBusy
	}
	run.lease, run.startedAt = token, time.Now()
	return nil
}

func (m *modelChat) releaseLock(ctx context.Context, userID uuid.UUID, token string) bool {
	if err := chatReleaseIfOwner.Run(context.WithoutCancel(ctx), m.rdb, []string{chatLockKey(userID)}, token).Err(); err != nil {
		m.logger.WarnContext(ctx, "모델 대화 잠금을 풀지 못했습니다", "reason", reasonOf(err))
		return false
	}
	return true
}

// Release 는 잠금과 슬롯을 놓는다. 여러 번 불러도 한 번만 놓는다.
func (r *ChatRun) Release(ctx context.Context) {
	r.releaseOnce.Do(func() {
		<-r.chat.slots
		r.chat.releaseLock(ctx, r.userID, r.lease)
	})
}

// errClientGone 은 브라우저가 끊은 것이다.
var errClientGone = errors.New("브라우저가 끊었습니다")

// sseWriter 는 브라우저 쪽 SSE 쓰기다. 쓰기마다 바로 내보낸다.
type sseWriter struct {
	w     io.Writer
	flush func() error
}

// Stream 은 모델의 응답을 브라우저로 그대로 옮긴다 (Kotlin ModelChatRelay.Run). ctx 는 브라우저 요청의 것이라 끊기면 취소된다.
// 내용은 흘려보내기만 한다. 로그에는 토큰 수와 오류 코드만 남긴다.
func (r *ChatRun) Stream(ctx context.Context, out sseWriter) {
	settings := r.chat.svc.settings
	pumpCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	deadline := r.startedAt.Add(settings.ChatTimeout)
	finished := make(chan struct{})
	beat := make(chan struct{})
	go func() {
		defer close(beat)
		r.heartbeat(pumpCtx, out, finished, deadline, cancel)
	}()
	outcome := "done"
	err := r.pump(pumpCtx, out)
	if err != nil {
		outcome = r.endWithError(ctx, out, err)
	}
	close(finished)
	<-beat
	// 끊는 취소를 받은 ctx 로 Redis 를 부르지 않는다. 받으면 Redis 호출이 실패해 사용자가 잠금 만료까지 막힌다
	r.Release(context.WithoutCancel(ctx))
	var prompt, completion *int64
	if r.usage != nil {
		prompt, completion = r.usage.PromptTokens, r.usage.CompletionTokens
	}
	r.chat.svc.audit.Finished(context.WithoutCancel(ctx), r.userID, r.clusterID, fmt.Sprintf("chat namespace=%s name=%s model=%s outcome=%s promptTokens=%s completionTokens=%s",
		servingNamespace, r.name, r.model, outcome, nullable(prompt), nullable(completion)))
}

func nullable(n *int64) string {
	if n == nil {
		return "null"
	}
	return fmt.Sprint(*n)
}

func (r *ChatRun) pump(ctx context.Context, out sseWriter) error {
	// CloudFront 는 첫 바이트도 60초 안에 받아야 한다. 받는 쪽도 연결이 열린 것을 바로 안다
	if err := r.send(out, ":keep-alive\n\n"); err != nil {
		return err
	}
	stream, err := r.chat.svc.eks.openModelChat(ctx, r.cred, r.endpoint, r.name, r.body, r.chat.svc.settings.ChatTimeout)
	if err != nil {
		return err
	}
	defer stream.Close()
	ended := false
	for !ended {
		line, ok, err := stream.readLine()
		if err != nil {
			if ctx.Err() == nil {
				r.chat.logger.WarnContext(ctx, "모델 응답을 끝까지 읽지 못했습니다", "reason", reasonOf(err))
			}
			return ErrGPUClusterAPIFailed
		}
		if !ok {
			break
		}
		parsed, err := parseVllmLine(line)
		switch {
		case err != nil:
			return err
		case parsed == nil:
		case parsed.end:
			ended = true
		default:
			if err := r.forward(out, parsed); err != nil {
				return err
			}
		}
	}
	// 프록시를 지나다 잘리면 오류 없이 끝날 수 있다
	if !ended && r.finishReason == nil {
		return ErrGPUClusterAPIFailed
	}
	done := struct {
		Usage           *chatUsage `json:"usage"`
		TTFTMs          *int64     `json:"ttftMs"`
		TokensPerSecond *float64   `json:"tokensPerSecond"`
		FinishReason    *string    `json:"finishReason"`
	}{r.usage, r.ttftMillis(), r.tokensPerSecond(), r.finishReason}
	return r.sendEvent(out, "done", done)
}

func (r *ChatRun) forward(out sseWriter, c *vllmLine) error {
	if c.finishReason != nil {
		r.finishReason = c.finishReason
	}
	if c.usage != nil {
		r.usage = c.usage
	}
	if c.content == nil && c.reasoning == nil {
		return nil
	}
	now := time.Now()
	if r.firstTokenAt == nil {
		r.firstTokenAt = &now
	}
	r.lastTokenAt = &now
	return r.sendEvent(out, "delta", struct {
		Content   *string `json:"content"`
		Reasoning *string `json:"reasoning"`
	}{c.content, c.reasoning})
}

func (r *ChatRun) ttftMillis() *int64 {
	if r.firstTokenAt == nil {
		return nil
	}
	ms := r.firstTokenAt.Sub(r.startedAt).Milliseconds()
	return &ms
}

func (r *ChatRun) tokensPerSecond() *float64 {
	if r.usage == nil || r.usage.CompletionTokens == nil || r.firstTokenAt == nil {
		return nil
	}
	last := *r.firstTokenAt
	if r.lastTokenAt != nil {
		last = *r.lastTokenAt
	}
	seconds := last.Sub(*r.firstTokenAt).Seconds()
	if seconds <= 0 {
		return nil
	}
	v := float64(*r.usage.CompletionTokens) / seconds
	return &v
}

// endWithError 는 왜 멈췄는지를 먼저 본다: 끊는 취소가 상위 호출의 실패로 나타나기 때문이다.
func (r *ChatRun) endWithError(ctx context.Context, out sseWriter, err error) string {
	r.stateMu.Lock()
	gone, timedOut := r.clientGone || ctx.Err() != nil, r.timedOut
	r.stateMu.Unlock()
	if gone || errors.Is(err, errClientGone) {
		return "aborted"
	}
	code, outcome := ErrGPUClusterAPIFailed, "failed reason="
	var appErr *apperr.Error
	switch {
	case timedOut:
		code, outcome = ErrModelChatTimeout, "timeout"
	case errors.As(err, &appErr):
		code, outcome = appErr, outcome+appErr.Code
	default:
		r.chat.logger.WarnContext(ctx, "모델 대화를 옮기지 못했습니다", "cluster", r.clusterID, "reason", reasonOf(err))
		outcome += fmt.Sprintf("%T", err)
	}
	_ = r.sendEvent(out, "error", struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}{code.Code, code.Message})
	return outcome
}

// heartbeat 는 말이 없는 동안에도 바이트를 보내 CloudFront 의 60초 제한을 넘기고, 쓰기 실패로 브라우저가 끊은 것을 안다.
// 시간 상한이 지나면 상위 연결을 끊는다.
func (r *ChatRun) heartbeat(ctx context.Context, out sseWriter, finished <-chan struct{}, deadline time.Time, cancel context.CancelFunc) {
	ticker := time.NewTicker(r.chat.svc.settings.ChatHeartbeat)
	defer ticker.Stop()
	for {
		select {
		case <-finished:
			return
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if !time.Now().Before(deadline) {
			r.stateMu.Lock()
			r.timedOut = true
			r.stateMu.Unlock()
			cancel()
			return
		}
		if err := r.send(out, ":keep-alive\n\n"); err != nil {
			cancel()
			return
		}
		if err := chatExpireIfOwner.Run(context.WithoutCancel(ctx), r.chat.rdb, []string{chatLockKey(r.userID)}, r.lease, chatLockTTL.Milliseconds()).Err(); err != nil {
			r.chat.logger.WarnContext(ctx, "모델 대화 잠금을 늘리지 못했습니다", "reason", reasonOf(err))
		}
	}
}

func (r *ChatRun) sendEvent(out sseWriter, name string, data any) error {
	raw, err := marshalNoEscape(data)
	if err != nil {
		return err
	}
	return r.send(out, "event:"+name+"\ndata:"+string(raw)+"\n\n")
}

func (r *ChatRun) send(out sseWriter, text string) error {
	r.writeMu.Lock()
	defer r.writeMu.Unlock()
	if r.clientGone {
		return errClientGone
	}
	_, err := io.WriteString(out.w, text)
	if err == nil && out.flush != nil {
		err = out.flush()
	}
	if err != nil {
		r.stateMu.Lock()
		r.clientGone = true
		r.stateMu.Unlock()
		return errClientGone
	}
	return nil
}

// vllmLine 은 vLLM(OpenAI 호환) SSE 한 줄이다 (Kotlin VllmChatLine). 대화 내용이 든 줄이라 파싱에 실패해도 원문을 싣지 않는다.
type vllmLine struct {
	end                              bool
	content, reasoning, finishReason *string
	usage                            *chatUsage
}

// parseVllmLine 은 data 줄이 아니면(빈 줄, 주석, event 줄) nil 이다. 모델이 오류를 보냈거나 JSON 이 깨졌으면 GPU_CLUSTER_API_FAILED.
func parseVllmLine(line string) (*vllmLine, error) {
	data, ok := strings.CutPrefix(line, "data:")
	if !ok {
		return nil, nil
	}
	data = strings.TrimSpace(data)
	if data == "[DONE]" {
		return &vllmLine{end: true}, nil
	}
	dec := json.NewDecoder(strings.NewReader(data))
	dec.UseNumber()
	var root any
	if dec.Decode(&root) != nil {
		return nil, ErrGPUClusterAPIFailed
	}
	obj, isObj := root.(map[string]any)
	if !isObj {
		return nil, ErrGPUClusterAPIFailed
	}
	if _, has := obj["error"]; has {
		return nil, ErrGPUClusterAPIFailed
	}
	var choice map[string]any
	if choices, ok := obj["choices"].([]any); ok && len(choices) > 0 {
		choice = object(choices[0])
	}
	delta := object(choice["delta"])
	out := &vllmLine{content: nonEmptyText(delta["content"]), finishReason: nonEmptyText(choice["finish_reason"])}
	// vLLM 버전에 따라 이름이 다르다
	if out.reasoning = nonEmptyText(delta["reasoning"]); out.reasoning == nil {
		out.reasoning = nonEmptyText(delta["reasoning_content"])
	}
	if usage, ok := obj["usage"].(map[string]any); ok {
		out.usage = &chatUsage{PromptTokens: integral(usage["prompt_tokens"]), CompletionTokens: integral(usage["completion_tokens"]),
			TotalTokens: integral(usage["total_tokens"])}
	}
	return out, nil
}

func nonEmptyText(v any) *string {
	s, ok := v.(string)
	if !ok || s == "" {
		return nil
	}
	return &s
}

// integral 은 Jackson isIntegralNumber 다: 소수점·지수 없는 수.
func integral(v any) *int64 {
	n, ok := v.(json.Number)
	if !ok || strings.ContainsAny(string(n), ".eE") {
		return nil
	}
	i, err := n.Int64()
	if err != nil {
		return nil
	}
	return &i
}

// chatStream 은 모델이 보내는 SSE 응답을 줄 단위로 읽는다. 줄과 전체 크기를 제한한다. 대화 내용이 지나가므로 줄을 오류에 넣지 않는다.
type chatStream struct {
	body   io.ReadCloser
	reader *bufio.Reader
	total  int64
}

// readLine 은 다음 줄이다. 끝나면 ok 가 false.
func (s *chatStream) readLine() (string, bool, error) {
	var line []byte
	for {
		b, err := s.reader.ReadByte()
		if errors.Is(err, io.EOF) {
			if len(line) == 0 {
				return "", false, nil
			}
			return strings.TrimSuffix(string(line), "\r"), true, nil
		}
		if err != nil {
			return "", false, err
		}
		s.total++
		if s.total > chatMaxBytes || len(line) >= chatMaxLineBytes {
			return "", false, errors.New("모델 응답이 상한을 넘었습니다")
		}
		if b == '\n' {
			return strings.TrimSuffix(string(line), "\r"), true, nil
		}
		line = append(line, b)
	}
}

// Close 는 상위 연결을 끊는다. 모델도 생성을 멈춘다.
func (s *chatStream) Close() { _ = s.body.Close() }

// openModelChat 은 API 서버의 Service 프록시로 그 모델에 /v1/chat/completions 를 보낸다 (Kotlin openModelChat).
// timeout 은 응답 헤더까지의 시간이다. ctx 를 취소하면 멈춘다.
func (e *EKSTokens) openModelChat(ctx context.Context, cred eksCredential, endpoint EKSEndpoint, name string, body []byte, timeout time.Duration) (*chatStream, error) {
	pool, ok := trusting(endpoint.CAData)
	if !ok {
		return nil, ErrGPUClusterAPIFailed
	}
	creds, err := e.assume(ctx, cred.target)
	if err != nil {
		return nil, e.gpuCall(ctx, err)
	}
	token, err := signEKSToken(ctx, creds, cred.region, cred.clusterName, e.now())
	if err != nil {
		return nil, e.gpuCall(ctx, err)
	}
	client := &http.Client{
		Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
			DialContext: (&net.Dialer{Timeout: kubeConnectTimeout}).DialContext, ResponseHeaderTimeout: timeout, DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	path := "/api/v1/namespaces/" + servingNamespace + "/services/" + name + ":" + servingPortName + "/proxy/v1/chat/completions"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint.Endpoint+path, bytes.NewReader(body))
	if err != nil {
		return nil, e.kubeFailed(ctx, cred, err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	res, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ErrGPUClusterAPIFailed
		}
		return nil, e.kubeFailed(ctx, cred, err)
	}
	if res.StatusCode < 200 || res.StatusCode > 299 {
		// 응답 본문은 읽지 않는다
		_ = res.Body.Close()
		return nil, e.modelChatRefused(ctx, res.StatusCode)
	}
	return &chatStream{body: res.Body, reader: bufio.NewReader(res.Body)}, nil
}

func (e *EKSTokens) modelChatRefused(ctx context.Context, status int) error {
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return ErrGPUServingDenied
	// 없는 Service, 준비된 파드가 없는 Service, 엔진이 아직 뜨는 중
	case http.StatusNotFound, http.StatusServiceUnavailable:
		return ErrModelNotReady
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
		return ErrModelChatRejected
	case http.StatusTooManyRequests:
		return ErrModelChatBusy
	}
	e.logWarn(ctx, "쿠버네티스 API 가 모델 대화를 처리하지 못했습니다", "status", status)
	return ErrGPUClusterAPIFailed
}
