package serving

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/durokukie/kukie-api/internal/apperr"
	"github.com/durokukie/kukie-api/internal/auth"
	"github.com/durokukie/kukie-api/internal/validate"
)

// GatewayHandler 는 서빙 게이트웨이 내부 API 다 (Kotlin GatewayControlController). X-Kukie-Internal-Token 에 게이트웨이 토큰
// (KUKIE_GATEWAY_INTERNAL_TOKEN, 에이전트 토큰과 다르다)이 있어야 한다.
type GatewayHandler struct {
	svc   *Service
	guard *auth.InternalGuard
}

// NewGatewayHandler 를 만든다. guard 는 게이트웨이 토큰으로 만든 것이다.
func NewGatewayHandler(svc *Service, guard *auth.InternalGuard) *GatewayHandler {
	return &GatewayHandler{svc: svc, guard: guard}
}

// 본문은 직접 읽는다: Kotlin 은 칸마다 null 가능 여부(빠지면 본문 오류)와 Bean Validation 문구가 달라서다.
type rawInput struct {
	RawBody []byte
}

type (
	bindingsOutput struct {
		CacheControl string `header:"Cache-Control"`
		Body         Bindings
	}
	snapshotOutput struct {
		CacheControl string `header:"Cache-Control"`
		Body         KeySnapshot
	}
	renewOutput struct {
		CacheControl string `header:"Cache-Control"`
		Body         RenewedCredential
	}
)

// Register 는 경로를 올린다.
func (h *GatewayHandler) Register(api huma.API) {
	op := func(id, path, summary string, status int) huma.Operation {
		return huma.Operation{OperationID: id, Method: http.MethodPost, Path: "/internal/serving-gateway" + path, Summary: summary,
			Tags: []string{"serving-gateway"}, Middlewares: huma.Middlewares{h.guard.Required(api)}, DefaultStatus: status}
	}
	huma.Register(api, op("gateway-model-status", "/model-status", "커넥터가 본 모델 상태 (새 모델은 꺼진 채로 목록에 오른다)", http.StatusNoContent), h.modelStatus)
	huma.Register(api, op("gateway-connector-bindings", "/connector-bindings", "만료 전 커넥터 자격 (겹침 기간의 직전 자격 포함)", 0), h.bindings)
	huma.Register(api, op("gateway-key-snapshot", "/key-snapshot", "지금 쓸 수 있는 API 키와 클러스터별 모델", 0), h.snapshot)
	huma.Register(api, op("gateway-usage", "/usage", "게이트웨이가 끝낸 요청과 거절 수 (500건씩)", http.StatusNoContent), h.usage)
	huma.Register(api, op("gateway-renew-connector-credential", "/connector-credential/renew", "커넥터 자격 회전", 0), h.renew)
}

func (h *GatewayHandler) bindings(ctx context.Context, _ *struct{}) (*bindingsOutput, error) {
	res, err := h.svc.Bindings(ctx)
	if err != nil {
		return nil, noStore(err)
	}
	return &bindingsOutput{CacheControl: "no-store", Body: res}, nil
}

func (h *GatewayHandler) snapshot(ctx context.Context, _ *struct{}) (*snapshotOutput, error) {
	res, err := h.svc.KeySnapshot(ctx)
	if err != nil {
		return nil, noStore(err)
	}
	return &snapshotOutput{CacheControl: "no-store", Body: res}, nil
}

var tokenSHA256Pattern = regexp.MustCompile(`[0-9a-f]{64}`)

const tokenSHA256Message = `must match "[0-9a-f]{64}"`

// instant 는 Kotlin Instant 칸이다 (ISO-8601).
type instant struct{ time.Time }

func (i *instant) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	i.Time = t
	return err
}

func (h *GatewayHandler) renew(ctx context.Context, in *rawInput) (*renewOutput, error) {
	var body struct {
		ClusterID   *uuid.UUID `json:"clusterId"`
		TokenSHA256 *string    `json:"tokenSha256"`
	}
	if err := decode(in.RawBody, &body); err != nil {
		return nil, err
	}
	checks := []validate.Check{check(body.ClusterID != nil, "must not be null"), check(body.TokenSHA256 != nil, "must not be null")}
	if body.TokenSHA256 != nil {
		checks = append(checks, validate.Matches(*body.TokenSHA256, tokenSHA256Pattern, tokenSHA256Message))
	}
	if err := validate.First(checks...); err != nil {
		return nil, err
	}
	res, err := h.svc.RenewCredential(ctx, *body.ClusterID, *body.TokenSHA256)
	if err != nil {
		return nil, noStore(err)
	}
	return &renewOutput{CacheControl: "no-store", Body: res}, nil
}

func (h *GatewayHandler) modelStatus(ctx context.Context, in *rawInput) (*struct{}, error) {
	type item struct {
		ClusterID   *uuid.UUID `json:"clusterId"`
		TokenSHA256 *string    `json:"tokenSha256"`
		Connected   bool       `json:"connected"`
		CheckedAt   *instant   `json:"checkedAt"`
		ReadyModels *[]*string `json:"readyModels"`
	}
	var body struct {
		Statuses *[]*item `json:"statuses"`
	}
	if err := decode(in.RawBody, &body); err != nil {
		return nil, err
	}
	// Kotlin 의 non-null 칸(clusterId, tokenSha256)이 빠지면 본문을 읽지 못한 것이다
	if body.Statuses != nil {
		for _, it := range *body.Statuses {
			if it != nil && (it.ClusterID == nil || it.TokenSHA256 == nil) {
				return nil, apperr.BadRequest
			}
		}
	}
	checks := []validate.Check{check(body.Statuses != nil, "must not be null")}
	var items []ModelStatusItem
	if body.Statuses != nil {
		list := *body.Statuses
		checks = append(checks, sizeOf(len(list), 0, 256))
		allPresent := true
		for _, it := range list {
			if it == nil {
				allPresent = false
				continue
			}
			checks = append(checks, validate.Matches(*it.TokenSHA256, tokenSHA256Pattern, tokenSHA256Message), check(it.ReadyModels != nil, "must not be null"))
			var ready []string
			valid := it.ReadyModels != nil
			if it.ReadyModels != nil {
				checks = append(checks, sizeOf(len(*it.ReadyModels), 0, 100))
				for _, m := range *it.ReadyModels {
					if m == nil || utf16Len(*m) < 1 || utf16Len(*m) > 200 || validate.Matches(*m, modelNamePattern, "x") != "" {
						valid = false
						continue
					}
					ready = append(ready, *m)
				}
			}
			checks = append(checks, check(valid, "must be true"))
			var checked *time.Time
			if it.CheckedAt != nil {
				checked = &it.CheckedAt.Time
			}
			items = append(items, ModelStatusItem{ClusterID: *it.ClusterID, TokenSHA256: *it.TokenSHA256, Connected: it.Connected, CheckedAt: checked, ReadyModels: ready})
		}
		checks = append(checks, check(allPresent, "must be true"))
	} else {
		checks = append(checks, check(false, "must be true"))
	}
	if err := validate.First(checks...); err != nil {
		return nil, err
	}
	return nil, h.svc.ReportModelStatus(ctx, items)
}

const usageRecordsMessage = "사용량 기록에 빈 항목이 있습니다."

var (
	outcomePattern = regexp.MustCompile(`COMPLETED|FAILED|CANCELLED|TIMEOUT|INCOMPLETE`)
	reasonPattern  = regexp.MustCompile(`concurrency_limit|connector_busy|model_not_allowed|invalid_request|request_too_large|upstream_unavailable`)
)

func minCheck(v int64, lo int64) validate.Check {
	return check(v >= lo, "must be greater than or equal to "+strconv.FormatInt(lo, 10))
}

func maxCheck(v int64, hi int64) validate.Check {
	return check(v <= hi, "must be less than or equal to "+strconv.FormatInt(hi, 10))
}

func minPtr(v *int64, lo int64) validate.Check {
	if v == nil {
		return ""
	}
	return minCheck(*v, lo)
}

func (h *GatewayHandler) usage(ctx context.Context, in *rawInput) (*struct{}, error) {
	type record struct {
		RequestID      *uuid.UUID `json:"requestId"`
		KeyID          *uuid.UUID `json:"keyId"`
		Model          *string    `json:"model"`
		StartedAt      *instant   `json:"startedAt"`
		DurationMillis int64      `json:"durationMillis"`
		Outcome        *string    `json:"outcome"`
		Status         int32      `json:"status"`
		TokensKnown    bool       `json:"tokensKnown"`
		InputTokens    *int64     `json:"inputTokens"`
		OutputTokens   *int64     `json:"outputTokens"`
		TtfbMillis     *int64     `json:"ttfbMillis"`
	}
	type rejection struct {
		ID     *uuid.UUID `json:"id"`
		KeyID  *uuid.UUID `json:"keyId"`
		Model  *string    `json:"model"`
		Reason *string    `json:"reason"`
		Minute *instant   `json:"minute"`
		Count  int32      `json:"count"`
	}
	empty := []*rejection{}
	body := struct {
		Records    *[]*record    `json:"records"`
		Rejections *[]*rejection `json:"rejections"`
	}{Rejections: &empty}
	if err := decode(in.RawBody, &body); err != nil {
		return nil, err
	}
	// Kotlin 의 non-null 칸이 빠지면 본문을 읽지 못한 것이다
	if body.Records != nil {
		for _, r := range *body.Records {
			if r != nil && (r.RequestID == nil || r.KeyID == nil || r.StartedAt == nil || r.Outcome == nil) {
				return nil, apperr.BadRequest
			}
		}
	}
	if body.Rejections != nil {
		for _, r := range *body.Rejections {
			if r != nil && (r.ID == nil || r.KeyID == nil || r.Reason == nil || r.Minute == nil) {
				return nil, apperr.BadRequest
			}
		}
	}
	checks := []validate.Check{check(body.Records != nil, "must not be null")}
	var records []UsageRecord
	var rejections []RejectionRecord
	noNull := true
	if body.Records != nil {
		checks = append(checks, sizeOf(len(*body.Records), 0, 500))
		for _, r := range *body.Records {
			if r == nil {
				noNull = false
				continue
			}
			checks = append(checks, validate.SizePtr(r.Model, 1, 200), minCheck(r.DurationMillis, 0), maxCheck(r.DurationMillis, 86_400_000),
				validate.Matches(*r.Outcome, outcomePattern, `must match "COMPLETED|FAILED|CANCELLED|TIMEOUT|INCOMPLETE"`),
				minCheck(int64(r.Status), 0), maxCheck(int64(r.Status), 599), minPtr(r.InputTokens, 0), minPtr(r.OutputTokens, 0), minPtr(r.TtfbMillis, 0),
				check((r.Status == 0 || (r.Status >= 100 && r.Status <= 599)) && (*r.Outcome != "COMPLETED" || r.Status == 200) &&
					(!r.TokensKnown || (r.InputTokens != nil && r.OutputTokens != nil)), "완료 상태와 HTTP 상태 또는 토큰 정보가 일치하지 않습니다."))
			records = append(records, UsageRecord{RequestID: *r.RequestID, KeyID: *r.KeyID, Model: r.Model, StartedAt: r.StartedAt.Time,
				DurationMillis: r.DurationMillis, Outcome: *r.Outcome, Status: int(r.Status), TokensKnown: r.TokensKnown, InputTokens: r.InputTokens,
				OutputTokens: r.OutputTokens, TtfbMillis: r.TtfbMillis})
		}
	}
	if body.Rejections != nil {
		checks = append(checks, sizeOf(len(*body.Rejections), 0, 500))
		for _, r := range *body.Rejections {
			if r == nil {
				noNull = false
				continue
			}
			checks = append(checks, validate.SizePtr(r.Model, 1, 200),
				validate.Matches(*r.Reason, reasonPattern, `must match "concurrency_limit|connector_busy|model_not_allowed|invalid_request|request_too_large|upstream_unavailable"`),
				minCheck(int64(r.Count), 1))
			rejections = append(rejections, RejectionRecord{ID: *r.ID, KeyID: *r.KeyID, Model: r.Model, Reason: *r.Reason, Minute: r.Minute.Time, Count: int(r.Count)})
		}
	}
	hasAny := body.Records != nil && len(*body.Records) > 0 || body.Rejections != nil && len(*body.Rejections) > 0
	checks = append(checks, check(body.Records != nil && noNull && hasAny, usageRecordsMessage))
	if err := validate.First(checks...); err != nil {
		return nil, err
	}
	return nil, h.svc.RecordGatewayUsage(ctx, records, rejections)
}

// decode 는 JSON 본문을 읽는다. 비었거나 깨졌거나 칸 모양이 틀리면 Kotlin 처럼 BAD_REQUEST 기본 문구다.
func decode(raw []byte, v any) error {
	if t := strings.TrimSpace(string(raw)); t == "" || t == "null" || json.Unmarshal(raw, v) != nil {
		return apperr.BadRequest
	}
	return nil
}
