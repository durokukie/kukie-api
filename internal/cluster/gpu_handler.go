package cluster

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humaecho"
	"github.com/google/uuid"

	"github.com/durokukie/kukie-api/internal/apperr"
	"github.com/durokukie/kukie-api/internal/auth"
	"github.com/durokukie/kukie-api/internal/httpapi"
	"github.com/durokukie/kukie-api/internal/validate"
)

// GPUHandler 는 /clusters/{clusterId}/gpu 의 노드 그룹·사전 검사·모델 띄우기 경로다 (Kotlin GpuClusterController). 모두 로그인해야 한다.
type GPUHandler struct {
	svc   *GPUService
	authn *auth.Authenticator
}

// NewGPUHandler 를 만든다.
func NewGPUHandler(svc *GPUService, authn *auth.Authenticator) *GPUHandler {
	return &GPUHandler{svc: svc, authn: authn}
}

type nodeGroupInput struct {
	ClusterPath
	Name string `path:"name"`
	Body struct {
		_ struct{} `json:"-" additionalProperties:"true"`
		// Kotlin 은 Int (null 불가) 라 없거나 null 이면 본문을 읽지 못한다(400 BAD_REQUEST)
		Desired int32 `json:"desired"`
	}
}

type precheckInput struct {
	ClusterPath
	Name string `path:"name"`
}

type nodeGroupsOutput struct{ Body NodeGroupsResponse }
type nodeGroupOutput struct{ Body NodeGroupResponse }
type precheckStartOutput struct{ Body PrecheckStartResponse }
type precheckOutput struct{ Body PrecheckResponse }

// Register 는 노드 그룹·사전 검사·모델 띄우기 작업을 올린다.
func (h *GPUHandler) Register(api huma.API) {
	mw := huma.Middlewares{h.authn.Required(api)}
	op := func(id, method, path, summary string, status int) huma.Operation {
		return huma.Operation{OperationID: id, Method: method, Path: path, Summary: summary, Tags: []string{"gpu"},
			Security: httpapi.Authenticated, Middlewares: mw, DefaultStatus: status}
	}
	huma.Register(api, op("get-gpu-node-groups", http.MethodGet, "/clusters/{clusterId}/gpu/node-groups",
		"EKS 의 GPU 노드 그룹과 노드 수를 바꿀 수 있는지 (EKS 가 아니면 supported=false)", 0), h.nodeGroups)
	huma.Register(api, op("update-gpu-node-group", http.MethodPut, "/clusters/{clusterId}/gpu/node-groups/{name}",
		"GPU 노드 그룹의 desired 바꾸기 (팀 관리자, 스택의 GpuNodeControl·GpuClusterPattern 필요)", 0), h.updateNodeGroup)
	huma.Register(api, op("start-gpu-precheck", http.MethodPost, "/clusters/{clusterId}/gpu/precheck",
		"애드온을 깔기 전 고객 클러스터에서 바깥으로 나갈 수 있는지 보는 Job 띄우기 (팀 관리자, AccessLevel full)", http.StatusAccepted), h.startPrecheck)
	huma.Register(api, op("get-gpu-precheck", http.MethodGet, "/clusters/{clusterId}/gpu/precheck/{name}",
		"사전 검사 결과 (RUNNING·DONE·FAILED·EXPIRED·IMAGE_PULL_FAILED·UNSCHEDULABLE)", 0), h.precheck)
	h.registerServedModels(api, op)
}

func (h *GPUHandler) nodeGroups(ctx context.Context, in *ClusterPath) (*nodeGroupsOutput, error) {
	userID, clusterID, err := userAndCluster(ctx, in.ClusterID)
	if err != nil {
		return nil, err
	}
	res, err := h.svc.NodeGroups(ctx, clusterID, userID)
	return &nodeGroupsOutput{Body: res}, err
}

func (h *GPUHandler) updateNodeGroup(ctx context.Context, in *nodeGroupInput) (*nodeGroupOutput, error) {
	userID, clusterID, err := userAndCluster(ctx, in.ClusterID)
	if err != nil {
		return nil, err
	}
	res, err := h.svc.UpdateNodeGroup(ctx, clusterID, userID, in.Name, in.Body.Desired)
	return &nodeGroupOutput{Body: res}, err
}

func (h *GPUHandler) startPrecheck(ctx context.Context, in *ClusterPath) (*precheckStartOutput, error) {
	userID, clusterID, err := userAndCluster(ctx, in.ClusterID)
	if err != nil {
		return nil, err
	}
	res, err := h.svc.StartPrecheck(ctx, clusterID, userID)
	return &precheckStartOutput{Body: res}, err
}

func (h *GPUHandler) precheck(ctx context.Context, in *precheckInput) (*precheckOutput, error) {
	userID, clusterID, err := userAndCluster(ctx, in.ClusterID)
	if err != nil {
		return nil, err
	}
	res, err := h.svc.Precheck(ctx, clusterID, userID, in.Name)
	return &precheckOutput{Body: res}, err
}

func userAndCluster(ctx context.Context, clusterID string) (userID, id uuid.UUID, err error) {
	if userID, err = me(ctx); err != nil {
		return
	}
	id, err = parse(clusterID)
	return
}

// 모델 띄우기 요청 검사 (Kotlin CreateServedModelRequest·ExtendServedModelRequest·ModelChatRequest 의 Bean Validation 문구)
var (
	servedModelPattern = regexp.MustCompile(ModelPattern)
	chatRolePattern    = regexp.MustCompile(`^(system|user|assistant)$`)
	allowedGPUs        = map[int]bool{1: true, 2: true, 4: true, 8: true}
)

// GPUCount 는 gpus 칸이다. Jackson 기본값은 2.5 를 2 로, "2" 를 2 로 바꿔 받아 다른 장수로 시작하게 되므로
// Kotlin WholeNumberDeserializer 처럼 정수 토큰만 받는다. null 이나 없으면 1장이다.
type GPUCount struct{ Value *int }

// UnmarshalJSON 은 정수 토큰(32비트)만 받는다.
func (g *GPUCount) UnmarshalJSON(raw []byte) error {
	s := strings.TrimSpace(string(raw))
	if s == "null" {
		g.Value = nil
		return nil
	}
	if !wholeNumber.MatchString(s) {
		return errors.New("gpus 는 정수여야 합니다")
	}
	n, err := strconv.ParseInt(s, 10, 32)
	if err != nil {
		return err
	}
	v := int(n)
	g.Value = &v
	return nil
}

var wholeNumber = regexp.MustCompile(`^-?[0-9]+$`)

// Schema 는 설명서에 적을 모양이다. 검사는 UnmarshalJSON 이 한다.
func (GPUCount) Schema(huma.Registry) *huma.Schema {
	return &huma.Schema{Description: "GPU 장수 1, 2, 4, 8 (null 이나 없으면 1)", Examples: []any{1}}
}

// ServedModelPath 는 {clusterId}/served-models/{name} 경로다.
type ServedModelPath struct {
	ClusterPath
	Name string `path:"name"`
}

type createServedModelInput struct {
	ClusterPath
	Body struct {
		_         struct{} `json:"-" additionalProperties:"true"`
		Model     string   `json:"model" doc:"허깅페이스 org/name"`
		StorageGi int32    `json:"storageGi" doc:"모델 저장 공간 Gi (20~500)"`
		GPUs      GPUCount `json:"gpus,omitempty" required:"false"`
	}
}

type extendInput struct {
	ServedModelPath
	Body struct {
		_     struct{} `json:"-" additionalProperties:"true"`
		Hours int32    `json:"hours" doc:"지금부터 미룰 시간 (1~4)"`
	}
}

type chatMessageBody struct {
	_       struct{} `json:"-" additionalProperties:"true"`
	Role    string   `json:"role" doc:"system, user, assistant"`
	Content string   `json:"content"`
}

type chatInput struct {
	ServedModelPath
	Body struct {
		_           struct{}          `json:"-" additionalProperties:"true"`
		Messages    []chatMessageBody `json:"messages" doc:"1~200개"`
		MaxTokens   *int              `json:"maxTokens,omitempty" doc:"1~2048 (기본 512)"`
		Temperature *float64          `json:"temperature,omitempty" doc:"0~2"`
	}
}

type servedModelOutput struct{ Body ServedModelResponse }
type extendOutput struct{ Body ExtendResponse }
type measureOutput struct{ Body MeasureResponse }

// registerServedModels 는 모델 띄우기·중지·대화·연장·측정을 올린다.
func (h *GPUHandler) registerServedModels(api huma.API, op func(id, method, path, summary string, status int) huma.Operation) {
	huma.Register(api, op("create-served-model", http.MethodPost, "/clusters/{clusterId}/gpu/served-models",
		"llm namespace 에 서버 설정의 엔진으로 ServedModel 만들기 (팀 관리자, AccessLevel full). 클러스터에 모델 하나", http.StatusCreated), h.createServedModel)
	huma.Register(api, op("delete-served-model", http.MethodDelete, "/clusters/{clusterId}/gpu/served-models/{name}",
		"ServedModel 지우기 (팀 관리자)", http.StatusNoContent), h.deleteServedModel)
	chat := op("chat-with-served-model", http.MethodPost, "/clusters/{clusterId}/gpu/served-models/{name}/chat",
		"모델과 대화 (SSE: delta·done·error 이벤트, 말이 없으면 keep-alive). 시작 전 거절은 JSON 오류", 0)
	chat.MaxBodyBytes = 2 * ChatMaxRequestBytes
	chat.Middlewares = append(chat.Middlewares, chatBodyLimit(api))
	chat.Responses = map[string]*huma.Response{"200": {Description: "SSE", Content: map[string]*huma.MediaType{
		"text/event-stream": {Schema: &huma.Schema{Type: huma.TypeString}}}}}
	huma.Register(api, chat, h.chat)
	huma.Register(api, op("extend-served-model", http.MethodPost, "/clusters/{clusterId}/gpu/served-models/{name}/extend",
		"자동 중지를 지금부터 hours 뒤로 미루기 (더 늦게 멈출 예정이면 그대로)", 0), h.extend)
	huma.Register(api, op("measure-served-model", http.MethodPost, "/clusters/{clusterId}/gpu/served-models/{name}/measure",
		"오븐에 측정 요청 (Ready 인 모델만)", 0), h.measure)
}

// chatBodyLimit 은 JSON 으로 풀어 메모리에 올리기 전에 크기를 본다 (Kotlin ModelChatBodyLimit). Content-Length 가 없는 요청도 있어 실제로 읽어서 잰다.
func chatBodyLimit(api huma.API) func(huma.Context, func(huma.Context)) {
	return func(ctx huma.Context, next func(huma.Context)) {
		req := humaecho.Unwrap(ctx).Request()
		body, err := io.ReadAll(io.LimitReader(req.Body, ChatMaxRequestBytes+1))
		if err == nil && len(body) > ChatMaxRequestBytes {
			err = ErrModelChatTooLarge
		}
		if err != nil {
			appErr := ErrModelChatTooLarge
			if !errors.Is(err, ErrModelChatTooLarge) {
				appErr = apperr.BadRequest
			}
			_ = huma.WriteErr(api, ctx, appErr.Status, appErr.Message, appErr)
			return
		}
		req.Body = io.NopCloser(bytes.NewReader(body))
		next(ctx)
	}
}

func (h *GPUHandler) createServedModel(ctx context.Context, in *createServedModelInput) (*servedModelOutput, error) {
	userID, clusterID, err := userAndCluster(ctx, in.ClusterID)
	if err != nil {
		return nil, err
	}
	b := in.Body
	gpus := 1
	if b.GPUs.Value != nil {
		gpus = *b.GPUs.Value
	}
	if err := validate.First(
		message(validate.Size(b.Model, 3, 200), "모델 이름은 3자 이상 200자 이하여야 합니다."),
		validate.Matches(b.Model, servedModelPattern, "모델은 허깅페이스의 조직/이름 형식이어야 합니다."),
		ruleCheck(b.StorageGi >= 20, "저장 공간은 20Gi 이상이어야 합니다."),
		ruleCheck(b.StorageGi <= 500, "저장 공간은 500Gi 이하여야 합니다."),
		ruleCheck(allowedGPUs[gpus], "GPU 수는 1, 2, 4, 8 중 하나여야 합니다."),
	); err != nil {
		return nil, err
	}
	res, err := h.svc.CreateServedModel(ctx, clusterID, userID, b.Model, int(b.StorageGi), gpus)
	return &servedModelOutput{Body: res}, err
}

func (h *GPUHandler) deleteServedModel(ctx context.Context, in *ServedModelPath) (*struct{}, error) {
	userID, clusterID, err := userAndCluster(ctx, in.ClusterID)
	if err != nil {
		return nil, err
	}
	return nil, h.svc.DeleteServedModel(ctx, clusterID, userID, in.Name)
}

func (h *GPUHandler) extend(ctx context.Context, in *extendInput) (*extendOutput, error) {
	userID, clusterID, err := userAndCluster(ctx, in.ClusterID)
	if err != nil {
		return nil, err
	}
	hours := in.Body.Hours
	if err := validate.First(ruleCheck(hours >= 1, "연장 시간은 1시간 이상이어야 합니다."), ruleCheck(hours <= 4, "연장 시간은 4시간 이하여야 합니다.")); err != nil {
		return nil, err
	}
	res, err := h.svc.ExtendServedModel(ctx, clusterID, userID, in.Name, int(hours))
	return &extendOutput{Body: res}, err
}

func (h *GPUHandler) measure(ctx context.Context, in *ServedModelPath) (*measureOutput, error) {
	userID, clusterID, err := userAndCluster(ctx, in.ClusterID)
	if err != nil {
		return nil, err
	}
	res, err := h.svc.MeasureServedModel(ctx, clusterID, userID, in.Name)
	return &measureOutput{Body: res}, err
}

func (h *GPUHandler) chat(ctx context.Context, in *chatInput) (*huma.StreamResponse, error) {
	userID, clusterID, err := userAndCluster(ctx, in.ClusterID)
	if err != nil {
		return nil, err
	}
	b := in.Body
	checks := []validate.Check{
		ruleCheck(len(b.Messages) > 0, "메시지가 하나 이상 있어야 합니다."),
		ruleCheck(len(b.Messages) <= 200, "메시지는 200개 이하여야 합니다."),
		ruleCheck(b.MaxTokens == nil || *b.MaxTokens >= 1, "최대 토큰은 1 이상이어야 합니다."),
		ruleCheck(b.MaxTokens == nil || *b.MaxTokens <= 2048, "최대 토큰은 2048 이하여야 합니다."),
		ruleCheck(b.Temperature == nil || *b.Temperature >= 0, "온도는 0 이상이어야 합니다."),
		ruleCheck(b.Temperature == nil || *b.Temperature <= 2, "온도는 2 이하여야 합니다."),
	}
	messages := make([]ChatMessage, 0, len(b.Messages))
	for _, m := range b.Messages {
		checks = append(checks, validate.Matches(m.Role, chatRolePattern, "role 은 system, user, assistant 중 하나여야 합니다."))
		messages = append(messages, ChatMessage{Role: m.Role, Content: m.Content})
	}
	if err := validate.First(checks...); err != nil {
		return nil, err
	}
	run, err := h.svc.StartChat(ctx, clusterID, userID, in.Name, ChatInput{Messages: messages, MaxTokens: b.MaxTokens, Temperature: b.Temperature})
	if err != nil {
		return nil, err
	}
	return &huma.StreamResponse{Body: func(hctx huma.Context) {
		hctx.SetHeader("Content-Type", "text/event-stream")
		hctx.SetHeader("Cache-Control", "no-cache")
		// 프록시가 모았다가 한 번에 보내지 않게 한다
		hctx.SetHeader("X-Accel-Buffering", "no")
		hctx.SetStatus(http.StatusOK)
		w := hctx.BodyWriter()
		out := sseWriter{w: w}
		if rw, ok := w.(http.ResponseWriter); ok {
			rc := http.NewResponseController(rw)
			out.flush = rc.Flush
		}
		run.Stream(hctx.Context(), out)
	}}, nil
}

// ruleCheck 는 조건이 거짓이면 그 문구다 (@Min·@Max·@AssertTrue 등).
func ruleCheck(ok bool, msg string) validate.Check {
	if ok {
		return ""
	}
	return validate.Check(msg)
}

// message 는 걸린 검사의 문구를 바꾼다 (@Size(message = …)).
func message(c validate.Check, msg string) validate.Check {
	if c == "" {
		return ""
	}
	return validate.Check(msg)
}
