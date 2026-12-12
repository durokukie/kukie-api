package httpapi

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/danielgtaylor/huma/v2"
)

// Pinger 는 "Ping 으로 살아 있는지 물을 수 있는 것"이다. pgxpool.Pool 과 redis.Client 가 이 모양을 갖는다.
// Go 인터페이스는 쓰는 쪽(여기)이 필요한 만큼만 작게 정의한다. 만드는 쪽은 이 인터페이스를 몰라도 된다.
type Pinger interface {
	Ping(ctx context.Context) error
}

// HealthBody 는 Spring Actuator 가 주는 모양이다.
// 상세(show-details)를 끈 Spring 은 status 와, probe 그룹을 켰을 때 groups 만 준다.
type HealthBody struct {
	Status string   `json:"status" enum:"UP,DOWN,OUT_OF_SERVICE" example:"UP"`
	Groups []string `json:"groups,omitempty" example:"[\"liveness\",\"readiness\"]"`
}

// HealthOutput 은 Huma 의 출력 구조체다. 필드 이름에 뜻이 있다:
//   - Status int 는 응답 상태 코드가 된다 (Body 안의 status 와 다른 것)
//   - Body 는 JSON 본문이 된다
type HealthOutput struct {
	Status int
	// Spring Actuator 와 같은 미디어 타입 (Accept 가 없을 때 Spring 이 주는 값)
	ContentType string `header:"Content-Type"`
	Body        HealthBody
}

// actuatorJSON 은 Spring Boot Actuator v3 응답의 Content-Type 이다.
const actuatorJSON = "application/vnd.spring-boot.actuator.v3+json"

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

// register 는 Huma 에 작업(operation) 세 개를 올린다. 이 정보가 그대로 OpenAPI 문서가 된다.
func (h *Health) register(api huma.API) {
	tags := []string{"actuator"}
	huma.Register(api, huma.Operation{
		OperationID: "health",
		Method:      http.MethodGet,
		Path:        "/actuator/health",
		Summary:     "Postgres·Redis 상태 (하나라도 실패하면 503 DOWN)",
		Tags:        tags,
	}, h.aggregate)
	huma.Register(api, huma.Operation{
		OperationID: "health-liveness",
		Method:      http.MethodGet,
		Path:        "/actuator/health/liveness",
		Summary:     "쿠버네티스 liveness probe",
		Tags:        tags,
	}, h.liveness)
	huma.Register(api, huma.Operation{
		OperationID: "health-readiness",
		Method:      http.MethodGet,
		Path:        "/actuator/health/readiness",
		Summary:     "쿠버네티스 readiness probe (종료 중이면 503)",
		Tags:        tags,
	}, h.readiness)
}

// Huma 핸들러 모양: func(ctx, *입력) (*출력, error). 입력이 없으면 *struct{} 를 받는다.
func (h *Health) aggregate(ctx context.Context, _ *struct{}) (*HealthOutput, error) {
	ctx, cancel := context.WithTimeout(ctx, h.timeout)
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

	out := &HealthOutput{Status: http.StatusOK, ContentType: actuatorJSON, Body: HealthBody{Status: statusUp, Groups: []string{"liveness", "readiness"}}}
	if failed.Load() {
		out.Status = http.StatusServiceUnavailable
		out.Body.Status = statusDown
	}
	return out, nil
}

func (h *Health) liveness(_ context.Context, _ *struct{}) (*HealthOutput, error) {
	return &HealthOutput{Status: http.StatusOK, ContentType: actuatorJSON, Body: HealthBody{Status: statusUp}}, nil
}

func (h *Health) readiness(_ context.Context, _ *struct{}) (*HealthOutput, error) {
	if h.shuttingDown.Load() {
		return &HealthOutput{Status: http.StatusServiceUnavailable, ContentType: actuatorJSON, Body: HealthBody{Status: statusOutOfService}}, nil
	}
	return &HealthOutput{Status: http.StatusOK, ContentType: actuatorJSON, Body: HealthBody{Status: statusUp}}, nil
}
