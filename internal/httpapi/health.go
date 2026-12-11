package httpapi

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/labstack/echo/v5"
)

// Pinger 는 "Ping 으로 살아 있는지 물을 수 있는 것"이다. pgxpool.Pool 과 redis.Client 가 이 모양을 갖는다.
// Go 인터페이스는 쓰는 쪽(여기)이 필요한 만큼만 작게 정의한다. 만드는 쪽은 이 인터페이스를 몰라도 된다.
type Pinger interface {
	Ping(ctx context.Context) error
}

// healthResponse 는 Spring Actuator 가 주는 모양이다.
// 상세(show-details)를 끈 Spring 은 status 와, probe 그룹을 켰을 때 groups 만 준다.
type healthResponse struct {
	Status string   `json:"status"`
	Groups []string `json:"groups,omitempty"`
}

const (
	statusUp           = "UP"
	statusDown         = "DOWN"
	statusOutOfService = "OUT_OF_SERVICE"
)

// Health 는 /actuator/health 와 쿠버네티스 probe 두 개를 맡는다.
//
//   - /actuator/health           : Postgres · Redis 를 모두 묻는다. 하나라도 실패하면 503 DOWN.
//   - /actuator/health/liveness  : 프로세스가 살아 있으면 UP. 외부 의존성은 보지 않는다.
//   - /actuator/health/readiness : 종료 중이 아니면 UP. 종료가 시작되면 503 OUT_OF_SERVICE.
//
// probe 두 개가 DB·Redis 를 보지 않는 까닭은 kukie-manifest base/member/deployment.yaml 주석과 같다:
// Redis 가 재시작하는 동안 API 서버까지 재시작 루프에 빠지면 안 된다.
type Health struct {
	checks       map[string]Pinger
	timeout      time.Duration
	logger       *slog.Logger
	shuttingDown atomic.Bool
}

// NewHealth 는 이름 → 검사 대상을 받는다. 이름은 로그에만 쓴다 (Spring 처럼 응답에는 내보내지 않는다).
func NewHealth(checks map[string]Pinger, logger *slog.Logger) *Health {
	return &Health{checks: checks, timeout: 2 * time.Second, logger: logger}
}

// MarkShuttingDown 은 readiness 를 내려 새 요청이 들어오지 않게 한다.
func (h *Health) MarkShuttingDown() { h.shuttingDown.Store(true) }

func (h *Health) register(e *echo.Echo) {
	e.GET("/actuator/health", h.aggregate)
	e.GET("/actuator/health/liveness", h.liveness)
	e.GET("/actuator/health/readiness", h.readiness)
}

func (h *Health) aggregate(c *echo.Context) error {
	ctx, cancel := context.WithTimeout(c.Request().Context(), h.timeout)
	defer cancel()

	// 검사를 동시에 돌린다. goroutine 은 가벼운 스레드이고, WaitGroup.Go 는 "띄우고 끝날 때까지 세기"를 한 번에 한다.
	var wg sync.WaitGroup
	var failed atomic.Bool
	for name, p := range h.checks {
		wg.Go(func() {
			if err := p.Ping(ctx); err != nil {
				failed.Store(true)
				h.logger.WarnContext(ctx, "health 검사 실패", "component", name, "err", err)
			}
		})
	}
	wg.Wait()

	resp := healthResponse{Status: statusUp, Groups: []string{"liveness", "readiness"}}
	code := http.StatusOK
	if failed.Load() {
		resp.Status = statusDown
		code = http.StatusServiceUnavailable
	}
	return c.JSON(code, resp)
}

func (h *Health) liveness(c *echo.Context) error {
	return c.JSON(http.StatusOK, healthResponse{Status: statusUp})
}

func (h *Health) readiness(c *echo.Context) error {
	if h.shuttingDown.Load() {
		return c.JSON(http.StatusServiceUnavailable, healthResponse{Status: statusOutOfService})
	}
	return c.JSON(http.StatusOK, healthResponse{Status: statusUp})
}
