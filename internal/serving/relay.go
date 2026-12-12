package serving

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/durokukie/kukie-api/internal/apperr"
	"github.com/durokukie/kukie-api/internal/store"
)

// 중계 상한 (Kotlin ServingRelay·ServingRelayController)
const (
	maxRelayBody   = 1024 * 1024
	maxRelayJSON   = 8 * 1024 * 1024
	maxRelayStream = 64 * 1024 * 1024
)

// relaySlots 는 이 서버의 동시 중계 수를 키별·전체로 센다 (Kotlin ServingRelaySlots).
type relaySlots struct {
	mu            sync.Mutex
	counts        map[uuid.UUID]int
	total         int
	limit, perKey int
}

func newRelaySlots(limit, perKey int) *relaySlots {
	return &relaySlots{counts: map[uuid.UUID]int{}, limit: limit, perKey: perKey}
}

// acquire 는 자리를 잡는다. 돌려준 함수는 여러 번 불러도 한 번만 비운다.
func (r *relaySlots) acquire(key uuid.UUID) (func(), error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.total >= r.limit || r.counts[key] >= r.perKey {
		return nil, ErrRelayBusy
	}
	r.total++
	r.counts[key]++
	var once sync.Once
	return func() {
		once.Do(func() {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.total--
			if r.counts[key]--; r.counts[key] == 0 {
				delete(r.counts, key)
			}
		})
	}, nil
}

// relayTarget 은 Kotlin ServingRelayTarget 이다. 서비스 토큰은 로그에 찍지 않는다.
type relayTarget struct {
	identity identity
	baseURL  string
	secret   string
	models   []string
}

// authenticate 는 API 키를 확인한다 (Kotlin AuthenticateServingApiKeyService). 어떤 까닭이든 SERVING_KEY_INVALID.
func (s *Service) authenticate(ctx context.Context, q *store.Queries, token string) (identity, error) {
	if !keyFormat.MatchString(token) {
		return identity{}, ErrKeyInvalid
	}
	k, err := q.GetServingAPIKeyByTokenHash(ctx, hashToken(token))
	if errors.Is(err, pgx.ErrNoRows) {
		return identity{}, ErrKeyInvalid
	} else if err != nil {
		return identity{}, err
	}
	if k.RevokedAt != nil || !k.ExpiresAt.After(s.now()) {
		return identity{}, ErrKeyInvalid
	}
	a, err := q.GetServingAccess(ctx, k.AccessID)
	if errors.Is(err, pgx.ErrNoRows) {
		return identity{}, ErrKeyInvalid
	} else if err != nil {
		return identity{}, err
	}
	if a.Status != StatusActive || a.UserID == nil {
		return identity{}, ErrKeyInvalid
	}
	return identity{KeyID: k.ID, AccessID: a.ID, ClusterID: a.ClusterID, UserID: *a.UserID}, nil
}

// prepare 는 키를 확인하고 그 클러스터의 카운터를 찾는다 (Kotlin PrepareServingRelayService).
func (s *Service) prepare(ctx context.Context, token string) (relayTarget, error) {
	q := store.New(s.db)
	id, err := s.authenticate(ctx, q, token)
	if err != nil {
		return relayTarget{}, err
	}
	e, err := q.GetServingEndpoint(ctx, id.ClusterID)
	if errors.Is(err, pgx.ErrNoRows) {
		return relayTarget{}, ErrEndpointNotConfigured
	} else if err != nil {
		return relayTarget{}, err
	}
	cred, err := s.cipher.Decrypt(e.EncryptedToken)
	if err != nil || cred["token"] == "" {
		return relayTarget{}, ErrUpstreamFailed
	}
	return relayTarget{identity: id, baseURL: e.BaseUrl, secret: cred["token"], models: jsonList(e.Models)}, nil
}

// writeRelayError 는 OpenAI 모양 오류다 (Kotlin ServingApiErrors.write). 이미 본문을 보냈으면 쓰지 않는다.
func writeRelayError(w *relayWriter, status int, code, message string) {
	if w.committed {
		return
	}
	h := w.w.Header()
	h.Del("X-Accel-Buffering")
	h.Set("Content-Type", "application/json")
	h.Set("Cache-Control", "no-store")
	if status == http.StatusUnauthorized {
		h.Set("WWW-Authenticate", "Bearer")
	}
	body, _ := json.Marshal(map[string]map[string]string{"error": {"message": message, "type": "kukie_error", "code": code}})
	w.status = status
	w.commit()
	_, _ = w.w.Write(body)
}

func writeAppError(w *relayWriter, err error) {
	var ae *apperr.Error
	if errors.As(err, &ae) {
		writeRelayError(w, ae.Status, ae.Code, ae.Message)
		return
	}
	writeRelayError(w, http.StatusBadGateway, "SERVING_UPSTREAM_FAILED", "API 중계가 완료되지 않았습니다.")
}

// relayWriter 는 상태 줄을 늦게 보낸다. Kotlin 은 첫 flush 전까지 응답을 오류로 바꿀 수 있다.
type relayWriter struct {
	w         http.ResponseWriter
	status    int
	committed bool
	failed    bool
}

func (r *relayWriter) commit() {
	if !r.committed {
		r.committed = true
		r.w.WriteHeader(r.status)
	}
}

// write 는 바로 내보낸다. 실패하면 클라이언트가 끊은 것이다.
func (r *relayWriter) write(p []byte) error {
	r.commit()
	if _, err := r.w.Write(p); err != nil {
		r.failed = true
		return err
	}
	if err := http.NewResponseController(r.w).Flush(); err != nil {
		r.failed = true
		return err
	}
	return nil
}

// ServeRelay 는 OpenAI 모양 입구다 (Kotlin ServingRelayController): GET /serving/v1/models, POST /serving/v1/chat/completions.
func (s *Service) ServeRelay(w http.ResponseWriter, r *http.Request, chat bool) {
	out := &relayWriter{w: w}
	headers := r.Header.Values("Authorization")
	if len(headers) != 1 || len(headers[0]) < 7 || !strings.EqualFold(headers[0][:7], "Bearer ") {
		writeAppError(out, ErrKeyInvalid)
		return
	}
	target, err := s.prepare(r.Context(), headers[0][7:])
	if err != nil {
		writeAppError(out, err)
		return
	}
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		relayBadRequest(out)
		return
	}
	var body []byte
	var model *string
	stream := false
	if chat {
		body, err = io.ReadAll(io.LimitReader(r.Body, maxRelayBody+1))
		if err != nil {
			writeAppError(out, err)
			return
		}
		if len(body) > maxRelayBody {
			writeRelayError(out, http.StatusRequestEntityTooLarge, "SERVING_BODY_TOO_LARGE", "요청 본문이 너무 큽니다.")
			return
		}
		ct, _, _ := strings.Cut(r.Header.Get("Content-Type"), ";")
		if strings.ToLower(strings.TrimSpace(ct)) != "application/json" {
			relayBadRequest(out)
			return
		}
		m, st, ok := chatFields(body)
		if !ok {
			relayBadRequest(out)
			return
		}
		model, stream = &m, st
		if !contains(target.models, m) {
			writeAppError(out, ErrModelDenied)
			return
		}
	}
	s.relay(r, out, target, body, model, stream)
}

func relayBadRequest(w *relayWriter) {
	writeRelayError(w, http.StatusBadRequest, "SERVING_BAD_REQUEST", "지원하지 않는 API 요청입니다.")
}

// chatFields 는 본문이 중복 키 없는 JSON 객체이고 model 이 글자, stream 이 없거나 불린인지 본다.
func chatFields(body []byte) (model string, stream bool, ok bool) {
	if !strictJSON(body) {
		return "", false, false
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal(body, &root); err != nil || root == nil {
		return "", false, false
	}
	raw, has := root["model"]
	if !has || len(raw) == 0 || raw[0] != '"' || json.Unmarshal(raw, &model) != nil {
		return "", false, false
	}
	if s, has := root["stream"]; has {
		if string(s) != "true" && string(s) != "false" {
			return "", false, false
		}
		stream = string(s) == "true"
	}
	return model, stream, true
}

// strictJSON 은 JSON 값 하나이고 어느 객체에도 같은 키가 두 번 없는지 본다 (Jackson STRICT_DUPLICATE_DETECTION, 뒤에 남은 글자 거절).
func strictJSON(body []byte) bool {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := walkJSON(dec); err != nil {
		return false
	}
	_, err := dec.Token()
	return errors.Is(err, io.EOF)
}

var errDuplicateKey = errors.New("duplicate key")

func walkJSON(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	switch tok {
	case json.Delim('{'):
		seen := map[string]bool{}
		for dec.More() {
			k, err := dec.Token()
			if err != nil {
				return err
			}
			key, _ := k.(string)
			if seen[key] {
				return errDuplicateKey
			}
			seen[key] = true
			if err := walkJSON(dec); err != nil {
				return err
			}
		}
		_, err = dec.Token()
		return err
	case json.Delim('['):
		for dec.More() {
			if err := walkJSON(dec); err != nil {
				return err
			}
		}
		_, err = dec.Token()
		return err
	}
	return nil
}

// relay 는 카운터로 요청을 보내고 답을 옮긴다 (Kotlin ServingRelay.start).
// 끝나면 결과(상태·토큰 수·걸린 시간)를 사용량 행에 적는다. 총 시간·무응답 시간을 넘으면 504, 클라이언트가 끊으면 499(cancelled).
func (s *Service) relay(r *http.Request, out *relayWriter, target relayTarget, body []byte, model *string, stream bool) {
	release, err := s.slots.acquire(target.identity.KeyID)
	if err != nil {
		writeAppError(out, err)
		return
	}
	defer release()
	path, method := "/models", http.MethodGet
	if body != nil {
		path, method = "/chat/completions", http.MethodPost
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	var reqBody io.Reader
	if body != nil {
		reqBody = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target.baseURL+path, reqBody)
	if err != nil {
		writeAppError(out, ErrUpstreamFailed)
		return
	}
	req.Header.Set("Authorization", "Bearer "+target.secret)
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Accept-Encoding", "identity")
	if body != nil {
		req.Header.Set("Content-Type", "application/json; charset=UTF-8")
	}
	requestID, err := s.beginUsage(r.Context(), target.identity, model)
	if err != nil {
		writeAppError(out, ErrUsageUnavailable)
		return
	}
	var timedOut atomic.Bool
	total := time.AfterFunc(time.Duration(s.settings.TotalSeconds)*time.Second, func() { timedOut.Store(true); cancel() })
	defer total.Stop()
	idle := time.AfterFunc(time.Duration(s.settings.IdleSeconds)*time.Second, func() { timedOut.Store(true); cancel() })
	defer idle.Stop()
	resetIdle := func() { idle.Reset(time.Duration(s.settings.IdleSeconds) * time.Second) }

	started := time.Now()
	usage := &usageReader{}
	status, outcome := http.StatusBadGateway, "failed"
	err = func() error {
		resp, err := s.client.Do(req)
		if err != nil {
			return err
		}
		defer func() { _ = resp.Body.Close() }()
		resetIdle()
		if resp.StatusCode != http.StatusOK {
			code := "SERVING_UPSTREAM_FAILED"
			switch resp.StatusCode {
			case 400:
				status, code = 400, "SERVING_UPSTREAM_BAD_REQUEST"
			case 429:
				status, code = 429, "SERVING_UPSTREAM_RATE_LIMITED"
			case 404, 503:
				status, code = 503, "SERVING_MODEL_UNAVAILABLE"
			case 401, 403:
				status, code = 502, "SERVING_UPSTREAM_AUTH_FAILED"
			default:
				status = 502
			}
			writeRelayError(out, status, code, "고객 카운터가 요청을 처리하지 못했습니다.")
			return nil
		}
		want := "application/json"
		if stream {
			want = "text/event-stream"
		}
		ct, _, _ := strings.Cut(resp.Header.Get("Content-Type"), ";")
		if strings.ToLower(strings.TrimSpace(ct)) != want {
			return errors.New("content type")
		}
		h := out.w.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("X-Accel-Buffering", "no")
		h.Set("Content-Type", want)
		out.status = http.StatusOK
		if !stream {
			data, err := io.ReadAll(io.LimitReader(idleReader{resp.Body, resetIdle}, maxRelayJSON+1))
			if err != nil {
				return err
			}
			if len(data) > maxRelayJSON {
				return errors.New("too large")
			}
			result := data
			if body == nil {
				if result, err = filterModels(data, target.models); err != nil {
					return err
				}
			} else {
				usage.json(data)
			}
			if err := out.write(result); err != nil {
				return err
			}
		} else {
			buf := make([]byte, 8192)
			var n int64
			for {
				size, err := resp.Body.Read(buf)
				if size > 0 {
					resetIdle()
					if n += int64(size); n > maxRelayStream {
						return errors.New("too large")
					}
					usage.sse(buf[:size])
					if err := out.write(buf[:size]); err != nil {
						return err
					}
				}
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					return err
				}
			}
			out.commit()
		}
		status = http.StatusOK
		outcome = "completed"
		if stream && !usage.finished {
			outcome = "incomplete"
		}
		return nil
	}()
	idle.Stop()
	total.Stop()
	if err != nil {
		stopped := out.failed || r.Context().Err() != nil
		switch {
		case timedOut.Load():
			status, outcome = http.StatusGatewayTimeout, "timeout"
		case stopped:
			status, outcome = 499, "cancelled"
		default:
			status, outcome = http.StatusBadGateway, "failed"
		}
		code := "SERVING_UPSTREAM_FAILED"
		if status == http.StatusGatewayTimeout {
			code = "SERVING_UPSTREAM_TIMEOUT"
		}
		if !stopped {
			writeRelayError(out, status, code, "API 중계가 완료되지 않았습니다.")
		}
	}
	var wire *int32
	switch {
	case out.committed:
		wire = ptr(int32(out.status))
	case status != 499:
		wire = ptr(int32(status))
	}
	missing := body != nil && (outcome != "completed" || usage.inputTokens == nil || usage.outputTokens == nil)
	s.completeUsage(r.Context(), requestID, target.identity, time.Since(started).Milliseconds(), status, wire, outcome, usage.inputTokens, usage.outputTokens, missing)
}

// idleReader 는 읽을 때마다 무응답 시계를 되돌린다.
type idleReader struct {
	r     io.Reader
	reset func()
}

func (i idleReader) Read(p []byte) (int, error) {
	n, err := i.r.Read(p)
	if n > 0 {
		i.reset()
	}
	return n, err
}

// beginUsage 는 IN_PROGRESS 행을 먼저 넣는다 (Kotlin BeginServingUsageService). 마감은 총 시간 + 60초.
func (s *Service) beginUsage(ctx context.Context, id identity, model *string) (uuid.UUID, error) {
	now := s.now()
	requestID := uuid.Must(uuid.NewV7())
	err := store.New(s.db).BeginServingUsage(ctx, store.BeginServingUsageParams{ID: requestID, KeyID: id.KeyID, AccessID: id.AccessID, ClusterID: id.ClusterID,
		UserID: id.UserID, Model: model, StartedAt: now, DeadlineAt: now.Add(time.Duration(s.settings.TotalSeconds+60) * time.Second), UsageMissing: model != nil})
	return requestID, err
}

// completeUsage 는 행을 끝낸다 (Kotlin CompleteServingUsageService·ServingUsageListener). 요청이 끊겨도 적도록 요청 문맥의 취소를 떼어 낸다.
func (s *Service) completeUsage(ctx context.Context, requestID uuid.UUID, id identity, millis int64, status int, wire *int32, outcome string,
	in, out *int64, missing bool) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	now := s.now()
	err := store.New(s.db).CompleteServingUsage(ctx, store.CompleteServingUsageParams{ID: requestID, FinishedAt: &now, DurationMillis: ptr(max(0, millis)),
		HttpStatus: ptr(int32(status)), WireStatus: wire, Outcome: normalizeOutcome(outcome), InputTokens: nonNegative(in), OutputTokens: nonNegative(out),
		UsageMissing: missing, KeyID: id.KeyID, AccessID: id.AccessID, ClusterID: id.ClusterID, UserID: id.UserID})
	if err != nil {
		s.logger.Warn("API 사용량 완료 기록 실패: 시작 기록은 유지되며 미완료로 표시합니다.")
	}
}

// filterModels 는 카운터의 모델 목록에서 이 클러스터에 등록한 것만 OpenAI 모양으로 남긴다.
func filterModels(data []byte, models []string) ([]byte, error) {
	var root struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(data, &root); err != nil {
		return nil, err
	}
	var items []map[string]json.RawMessage
	if len(root.Data) == 0 || root.Data[0] != '[' {
		return nil, errors.New("data")
	}
	if err := json.Unmarshal(root.Data, &items); err != nil {
		// 배열 안에 객체가 아닌 값이 있어도 Jackson 은 id 가 없는 것으로 본다
		var raw []json.RawMessage
		if json.Unmarshal(root.Data, &raw) != nil {
			return nil, err
		}
		items = make([]map[string]json.RawMessage, len(raw))
		for i, r := range raw {
			_ = json.Unmarshal(r, &items[i])
		}
	}
	type model struct {
		ID      string `json:"id"`
		Object  string `json:"object"`
		OwnedBy string `json:"owned_by"`
	}
	out := struct {
		Object string  `json:"object"`
		Data   []model `json:"data"`
	}{Object: "list", Data: []model{}}
	for _, it := range items {
		id, ok := it["id"]
		if !ok {
			continue
		}
		text := nodeText(id)
		if contains(models, text) {
			out.Data = append(out.Data, model{ID: text, Object: "model", OwnedBy: "provider"})
		}
	}
	return json.Marshal(out)
}

// nodeText 는 Jackson JsonNode.asString 이다: 글자는 그 값, 숫자·불린·null 은 그 글자, 객체·배열은 빈 글자.
func nodeText(raw json.RawMessage) string {
	s := strings.TrimSpace(string(raw))
	if s == "" {
		return ""
	}
	switch s[0] {
	case '"':
		var v string
		_ = json.Unmarshal(raw, &v)
		return v
	case '{', '[':
		return ""
	}
	return s
}

// usageReader 는 카운터 답에서 토큰 수를 읽는다 (Kotlin ServingUsageReader).
type usageReader struct {
	finished                  bool
	inputTokens, outputTokens *int64
	line                      []byte
	overflow                  bool
}

func (u *usageReader) json(data []byte) {
	var root map[string]json.RawMessage
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if dec.Decode(&root) != nil || root == nil {
		return
	}
	raw, ok := root["usage"]
	if !ok {
		return
	}
	var usage map[string]json.RawMessage
	_ = json.Unmarshal(raw, &usage)
	u.inputTokens = tokenCount(usage["prompt_tokens"])
	u.outputTokens = tokenCount(usage["completion_tokens"])
}

func (u *usageReader) sse(chunk []byte) {
	for _, b := range chunk {
		if b == '\n' {
			if !u.overflow {
				text := strings.TrimRight(toValidUTF8(u.line), "\r")
				if rest, ok := strings.CutPrefix(text, "data:"); ok {
					data := strings.TrimLeftFunc(rest, isKotlinWhitespace)
					if data == "[DONE]" {
						u.finished = true
					} else {
						u.json([]byte(data))
					}
				}
			}
			u.line = u.line[:0]
			u.overflow = false
		} else if !u.overflow {
			if len(u.line) >= 65536 {
				u.overflow = true
				u.line = u.line[:0]
			} else {
				u.line = append(u.line, b)
			}
		}
	}
}

func toValidUTF8(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	return strings.ToValidUTF8(string(b), "�")
}

// tokenCount 는 0 이상인 정수 토큰만 받는다 (5.0·"5" 는 아니다).
func tokenCount(raw json.RawMessage) *int64 {
	s := strings.TrimSpace(string(raw))
	if s == "" || strings.ContainsAny(s, ".eE\"") || s[0] == '{' || s[0] == '[' {
		return nil
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 {
		return nil
	}
	return &n
}

// counterClient 는 카운터로 가는 HTTP 클라이언트다 (Kotlin counterHttpClient): 허용한 호스트의 공인 주소로만 붙고,
// 리다이렉트·재시도·압축·쿠키·프록시 없이 연결 시간 상한을 둔다. 무응답·총 시간은 relay 가 본다.
func (s *Service) counterClient(roots *x509.CertPool) *http.Client {
	connect := time.Duration(s.settings.ConnectSeconds) * time.Second
	dialer := &net.Dialer{Timeout: connect}
	transport := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(address)
			if err != nil {
				return nil, err
			}
			if strings.Contains(host, ":") {
				host = "[" + host + "]"
			}
			addrs, err := s.resolve(ctx, host)
			if err != nil {
				return nil, err
			}
			var last error
			for _, a := range addrs {
				dial := dialer.DialContext
				if s.dial != nil {
					dial = s.dial
				}
				conn, err := dial(ctx, network, net.JoinHostPort(a.String(), port))
				if err == nil {
					return conn, nil
				}
				last = err
			}
			// 연결 시간 초과는 Kotlin 에서도 무응답(504)이 아니라 실패(502)다
			return nil, fmt.Errorf("connect: %s", last.Error())
		},
		TLSClientConfig:       &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:   connect,
		DisableCompression:    true,
		MaxConnsPerHost:       s.settings.MaxConnections,
		MaxIdleConnsPerHost:   s.settings.MaxConnections,
		IdleConnTimeout:       time.Minute,
		ResponseHeaderTimeout: 0,
	}
	return &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}
