package httpapi

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/stretchr/testify/assert"

	"github.com/durokukie/kukie-api/internal/apperr"
)

// pingFunc 는 함수 하나를 Pinger 로 쓰게 해 준다 (net/http 의 HandlerFunc 와 같은 요령).
type pingFunc func(ctx context.Context) error

func (f pingFunc) Ping(ctx context.Context) error { return f(ctx) }

var (
	up   = pingFunc(func(context.Context) error { return nil })
	down = pingFunc(func(context.Context) error { return errors.New("connection refused") })
)

type testServer struct {
	http.Handler
	api    huma.API
	health *Health
}

func newTestLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func newTestServer(checks map[string]Pinger, docs bool) testServer {
	logger := newTestLogger()
	h := NewHealth(checks, logger)
	e, api := New(Deps{Logger: logger, Health: h, APIDocs: docs})
	return testServer{e, api, h}
}

// do 는 실제 포트를 열지 않고 요청 하나를 흘려보낸다. httptest 는 표준 라이브러리에 들어 있다.
func do(t *testing.T, h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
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
			rec := do(t, newTestServer(tt.checks, false), http.MethodGet, tt.path, "")
			assert.Equal(t, tt.wantCode, rec.Code)
			// JSONEq 는 필드가 하나라도 더 있으면 실패한다 → Huma 의 "$schema" 가 끼지 않았는지도 본다
			assert.JSONEq(t, tt.wantBody, rec.Body.String())
			assert.Equal(t, "application/vnd.spring-boot.actuator.v3+json", rec.Header().Get("Content-Type"))
		})
	}
}

func TestReadinessDuringShutdown(t *testing.T) {
	srv := newTestServer(nil, false)
	srv.health.MarkShuttingDown()

	rec := do(t, srv, http.MethodGet, "/actuator/health/readiness", "")
	assert.Equal(t, 503, rec.Code)
	assert.JSONEq(t, `{"status":"OUT_OF_SERVICE"}`, rec.Body.String())
}

func TestRouterErrorsMatchKotlinShape(t *testing.T) {
	srv := newTestServer(nil, false)

	// 아직 옮기지 않은 도메인 경로도 Kotlin 처럼 NOT_FOUND 다.
	rec := do(t, srv, http.MethodGet, "/teams", "")
	assert.Equal(t, 404, rec.Code)
	assert.JSONEq(t, `{"code":"NOT_FOUND","message":"존재하지 않는 경로입니다."}`, rec.Body.String())

	rec = do(t, srv, http.MethodPost, "/actuator/health", "")
	assert.Equal(t, 405, rec.Code)
	assert.JSONEq(t, `{"code":"METHOD_NOT_ALLOWED","message":"허용되지 않는 HTTP 메서드입니다."}`, rec.Body.String())
}

// 도메인 핸들러가 생기면 이런 모양이 된다. 오류가 Huma 를 거쳐도 Kotlin 모양인지 본다.
func TestHumaErrorsMatchKotlinShape(t *testing.T) {
	srv := newTestServer(nil, false)

	type input struct {
		Body struct {
			_    struct{} `json:"-" additionalProperties:"true"` // 모르는 필드는 무시 (Jackson 과 같게)
			Name string   `json:"name" minLength:"1"`
		}
	}
	huma.Register(srv.api, huma.Operation{Method: http.MethodPost, Path: "/test/echo"},
		func(_ context.Context, in *input) (*struct{}, error) {
			if in.Body.Name == "boom" {
				return nil, errors.New("예상하지 못한 오류")
			}
			return nil, apperr.New(http.StatusForbidden, "TEAM_ACCESS_DENIED", "팀에 접근할 수 없습니다.")
		})

	tests := []struct {
		name, body string
		wantCode   int
		wantBody   string
	}{
		{"business error", `{"name":"a"}`, 403, `{"code":"TEAM_ACCESS_DENIED","message":"팀에 접근할 수 없습니다."}`},
		{"unknown field is ignored", `{"name":"a","extra":1}`, 403, `{"code":"TEAM_ACCESS_DENIED","message":"팀에 접근할 수 없습니다."}`},
		{"validation (huma 422 → 400)", `{"name":""}`, 400, `{"code":"BAD_REQUEST","message":"잘못된 요청입니다."}`},
		{"broken json", `{"name":`, 400, `{"code":"BAD_REQUEST","message":"잘못된 요청입니다."}`},
		{"unexpected error → 500", `{"name":"boom"}`, 500, `{"code":"INTERNAL_SERVER_ERROR","message":"서버에 문제가 발생했습니다."}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := do(t, srv, http.MethodPost, "/test/echo", tt.body)
			assert.Equal(t, tt.wantCode, rec.Code)
			assert.JSONEq(t, tt.wantBody, rec.Body.String())
		})
	}
}

func TestAPIDocsOnlyWhenEnabled(t *testing.T) {
	assert.Equal(t, 404, do(t, newTestServer(nil, false), http.MethodGet, "/openapi.json", "").Code)
	assert.Equal(t, 404, do(t, newTestServer(nil, false), http.MethodGet, "/docs", "").Code)

	rec := do(t, newTestServer(nil, true), http.MethodGet, "/openapi.json", "")
	assert.Equal(t, 200, rec.Code)
	assert.Contains(t, rec.Body.String(), `"/actuator/health"`)
}
