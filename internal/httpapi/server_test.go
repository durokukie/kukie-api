package httpapi

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
)

// pingFunc 는 함수 하나를 Pinger 로 쓰게 해 준다 (net/http 의 HandlerFunc 와 같은 요령).
type pingFunc func(ctx context.Context) error

func (f pingFunc) Ping(ctx context.Context) error { return f(ctx) }

var (
	up   = pingFunc(func(context.Context) error { return nil })
	down = pingFunc(func(context.Context) error { return errors.New("connection refused") })
)

func newTestServer(checks map[string]Pinger) (http.Handler, *Health) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	h := NewHealth(checks, logger)
	return New(Deps{Logger: logger, Health: h}), h
}

// do 는 실제 포트를 열지 않고 요청 하나를 흘려보낸다. httptest 는 표준 라이브러리에 들어 있다.
func do(t *testing.T, h http.Handler, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), method, path, nil))
	return rec
}

func TestHealth(t *testing.T) {
	tests := []struct {
		name     string
		checks   map[string]Pinger
		path     string
		wantCode int
		wantBody string
	}{
		{"all up", map[string]Pinger{"db": up, "redis": up}, "/actuator/health", 200, `{"status":"UP","groups":["liveness","readiness"]}`},
		{"redis down", map[string]Pinger{"db": up, "redis": down}, "/actuator/health", 503, `{"status":"DOWN","groups":["liveness","readiness"]}`},
		{"liveness ignores deps", map[string]Pinger{"db": down}, "/actuator/health/liveness", 200, `{"status":"UP"}`},
		{"readiness ignores deps", map[string]Pinger{"db": down}, "/actuator/health/readiness", 200, `{"status":"UP"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, _ := newTestServer(tt.checks)
			rec := do(t, srv, http.MethodGet, tt.path)
			assert.Equal(t, tt.wantCode, rec.Code)
			assert.JSONEq(t, tt.wantBody, rec.Body.String())
		})
	}
}

func TestReadinessDuringShutdown(t *testing.T) {
	srv, h := newTestServer(nil)
	h.MarkShuttingDown()

	rec := do(t, srv, http.MethodGet, "/actuator/health/readiness")
	assert.Equal(t, 503, rec.Code)
	assert.JSONEq(t, `{"status":"OUT_OF_SERVICE"}`, rec.Body.String())
}

func TestErrorsMatchKotlinShape(t *testing.T) {
	srv, _ := newTestServer(nil)

	// 아직 옮기지 않은 도메인 경로도 Kotlin 처럼 NOT_FOUND 다.
	rec := do(t, srv, http.MethodGet, "/teams")
	assert.Equal(t, 404, rec.Code)
	assert.JSONEq(t, `{"code":"NOT_FOUND","message":"존재하지 않는 경로입니다."}`, rec.Body.String())

	rec = do(t, srv, http.MethodPost, "/actuator/health")
	assert.Equal(t, 405, rec.Code)
	assert.JSONEq(t, `{"code":"METHOD_NOT_ALLOWED","message":"허용되지 않는 HTTP 메서드입니다."}`, rec.Body.String())
}
