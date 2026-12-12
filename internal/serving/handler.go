package serving

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"
	"time"
	"unicode/utf16"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humaecho"
	"github.com/google/uuid"

	"github.com/durokukie/kukie-api/internal/apperr"
	"github.com/durokukie/kukie-api/internal/auth"
	"github.com/durokukie/kukie-api/internal/httpapi"
	"github.com/durokukie/kukie-api/internal/validate"
)

// Handler 는 관리자·초대받은 사람의 서빙 경로와 OpenAI 모양 입구다
// (Kotlin ServingEndpointController·ConnectorCredentialController·ServingAccessController·ServingApiKeyController·
// ServingInfoController·ServingModelAccessController·ServingUsageController·ServingRelayController).
type Handler struct {
	svc   *Service
	authn *auth.Authenticator
}

// NewHandler 를 만든다.
func NewHandler(svc *Service, authn *auth.Authenticator) *Handler {
	return &Handler{svc: svc, authn: authn}
}

// ClusterPath 는 {clusterId} 경로다. Huma 는 내보낸 타입을 묻어 둬야 경로 값을 채운다.
type ClusterPath struct {
	ClusterID string `path:"clusterId" format:"uuid"`
}

// AccessPath 는 {accessId} 경로다.
type AccessPath struct {
	AccessID string `path:"accessId" format:"uuid"`
}

// ClusterAccessPath 는 {clusterId}/…/{accessId} 경로다.
type ClusterAccessPath struct {
	ClusterPath
	AccessID string `path:"accessId" format:"uuid"`
}

// PageQuery 는 Spring Pageable 의 page·size 다.
type PageQuery struct {
	Page int `query:"page" default:"0" doc:"0부터"`
	Size int `query:"size" default:"20" doc:"1~100"`
}

// UsageQuery 는 사용량 기간이다.
type UsageQuery struct {
	From string `query:"from" format:"date" doc:"UTC 날짜 (기본: to 의 6일 전, 89일 전까지)"`
	To   string `query:"to" format:"date" doc:"UTC 날짜 (기본: 오늘)"`
}

type (
	endpointInput struct {
		ClusterPath
		Body struct {
			_            struct{} `json:"-" additionalProperties:"true"`
			BaseURL      string   `json:"baseUrl" doc:"https://<허용한 호스트>/v1"`
			ServiceToken string   `json:"serviceToken" doc:"카운터가 받는 Bearer 토큰 (보이는 ASCII)"`
			Models       []string `json:"models" doc:"1~100개"`
		}
	}
	credentialInput struct {
		ClusterPath
		Body struct {
			_      struct{}  `json:"-" additionalProperties:"true"`
			Models []*string `json:"models" doc:"1~100개, 이름은 1~200자 [A-Za-z0-9][A-Za-z0-9._/-]*"`
		}
	}
	inviteInput struct {
		ClusterPath
		Body struct {
			_     struct{} `json:"-" additionalProperties:"true"`
			Email string   `json:"email"`
		}
	}
	listAccessesInput struct {
		ClusterPath
		PageQuery
	}
	adminKeysInput struct {
		ClusterAccessPath
		PageQuery
	}
	adminKeyInput struct {
		ClusterAccessPath
		KeyID string `path:"keyId" format:"uuid"`
	}
	myKeysInput struct {
		AccessPath
		PageQuery
	}
	myKeyInput struct {
		AccessPath
		KeyID string `path:"keyId" format:"uuid"`
	}
	issueKeyInput struct {
		AccessPath
		Body struct {
			_             struct{} `json:"-" additionalProperties:"true"`
			Name          string   `json:"name" doc:"1~80자"`
			ExpiresInDays *int32   `json:"expiresInDays,omitempty" nullable:"true" doc:"1~365 (기본 90)"`
		}
	}
	modelAccessInput struct {
		ClusterPath
		Body struct {
			_       struct{} `json:"-" additionalProperties:"true"`
			Model   string   `json:"model"`
			Enabled *bool    `json:"enabled,omitempty" nullable:"true"`
		}
	}
	myUsageInput struct {
		AccessPath
		UsageQuery
	}
	adminUsageInput struct {
		ClusterPath
		User string `query:"user" format:"uuid" doc:"주면 그 사용자 것만"`
		UsageQuery
	}
	overviewInput struct {
		ClusterPath
		Model string `query:"model" doc:"주면 사용량·거절을 그 모델로 좁힌다"`
	}

	// endpointOutput 은 저장한 주소가 없으면 Kotlin 처럼 200 에 빈 본문(Content-Type 없음)이다.
	endpointOutput struct {
		ContentType string `header:"Content-Type"`
		Body        []byte
	}
	credentialOutput struct {
		CacheControl string `header:"Cache-Control"`
		Body         IssuedCredential
	}
	accessOutput      struct{ Body AccessResponse }
	accessPageOutput  struct{ Body AccessPage }
	myClustersOutput  struct{ Body []MyCluster }
	invitationsOutput struct{ Body []Invitation }
	keyPageOutput     struct{ Body KeyPage }
	issuedKeyOutput   struct {
		CacheControl string `header:"Cache-Control"`
		Body         IssuedKey
	}
	infoOutput        struct{ Body InfoResponse }
	modelAccessOutput struct{ Body []ModelAccess }
	usageOutput       struct{ Body UsageResponse }
	overviewOutput    struct{ Body OverviewResponse }
)

// Register 는 경로를 올린다.
func (h *Handler) Register(api huma.API) {
	mw := huma.Middlewares{h.authn.Required(api)}
	op := func(id, method, path, summary string, status int) huma.Operation {
		return huma.Operation{OperationID: id, Method: method, Path: path, Summary: summary, Tags: []string{"serving"},
			Security: httpapi.Authenticated, Middlewares: mw, DefaultStatus: status}
	}
	huma.Register(api, op("put-serving-endpoint", http.MethodPut, "/clusters/{clusterId}/serving/endpoint",
		"고객 카운터 주소·서비스 토큰·모델 저장 (팀 관리자, 허용한 공개 HTTPS 호스트만)", http.StatusNoContent), h.putEndpoint)
	huma.Register(api, op("get-serving-endpoint", http.MethodGet, "/clusters/{clusterId}/serving/endpoint",
		"저장한 카운터 주소와 모델 (없으면 빈 본문)", 0), h.getEndpoint)
	huma.Register(api, op("delete-serving-endpoint", http.MethodDelete, "/clusters/{clusterId}/serving/endpoint",
		"카운터 주소 지우기", http.StatusNoContent), h.deleteEndpoint)
	huma.Register(api, op("get-serving-info", http.MethodGet, "/clusters/{clusterId}/serving/info",
		"관리자가 보는 서빙 상태 (끈 모델 포함)", 0), h.adminInfo)
	huma.Register(api, op("issue-connector-credential", http.MethodPost, "/clusters/{clusterId}/serving/connector-credential",
		"커넥터 자격 새로 받기 (token 은 이때만 보인다)", http.StatusCreated), h.issueCredential)
	huma.Register(api, op("revoke-connector-credential", http.MethodDelete, "/clusters/{clusterId}/serving/connector-credential",
		"커넥터 자격 바로 만료", http.StatusNoContent), h.revokeCredential)
	huma.Register(api, op("invite-serving-user", http.MethodPost, "/clusters/{clusterId}/serving/invitations",
		"이메일로 API 이용 초대 (7일)", http.StatusCreated), h.invite)
	huma.Register(api, op("list-serving-accesses", http.MethodGet, "/clusters/{clusterId}/serving/accesses",
		"초대·권한 목록 (최근 것부터)", 0), h.accesses)
	huma.Register(api, op("revoke-serving-access", http.MethodDelete, "/clusters/{clusterId}/serving/accesses/{accessId}",
		"초대·권한 거두기 (PENDING·ACTIVE 만)", http.StatusNoContent), h.revokeAccess)
	huma.Register(api, op("list-serving-access-keys", http.MethodGet, "/clusters/{clusterId}/serving/accesses/{accessId}/keys",
		"관리자가 보는 권한의 API 키", 0), h.adminKeys)
	huma.Register(api, op("revoke-serving-access-key", http.MethodDelete, "/clusters/{clusterId}/serving/accesses/{accessId}/keys/{keyId}",
		"관리자가 API 키 폐기", http.StatusNoContent), h.revokeAdminKey)
	huma.Register(api, op("get-serving-model-access", http.MethodGet, "/clusters/{clusterId}/serving/model-access",
		"커넥터 모델과 공개 여부", 0), h.modelAccess)
	huma.Register(api, op("set-serving-model-access", http.MethodPatch, "/clusters/{clusterId}/serving/model-access",
		"커넥터 모델 하나 켜기·끄기", http.StatusNoContent), h.setModelAccess)
	huma.Register(api, op("get-serving-usage", http.MethodGet, "/clusters/{clusterId}/serving/usage",
		"클러스터 사용량 (날짜·키·모델·사용자별)", 0), h.adminUsage)
	huma.Register(api, op("get-serving-usage-overview", http.MethodGet, "/clusters/{clusterId}/serving/usage/overview",
		"최근 24시간 요약 (시간별·거절 사유·최근 20건)", 0), h.overview)

	huma.Register(api, op("list-my-serving-clusters", http.MethodGet, "/serving/clusters", "내가 쓸 수 있는 클러스터", 0), h.myClusters)
	huma.Register(api, op("list-my-serving-invitations", http.MethodGet, "/serving/invitations", "내 이메일로 온 초대", 0), h.myInvitations)
	huma.Register(api, op("accept-serving-invitation", http.MethodPost, "/serving/invitations/{accessId}/accept",
		"초대 받기", http.StatusNoContent), h.accept)
	huma.Register(api, op("decline-serving-invitation", http.MethodPost, "/serving/invitations/{accessId}/decline",
		"초대 거절", http.StatusNoContent), h.decline)
	huma.Register(api, op("get-my-serving-info", http.MethodGet, "/serving/accesses/{accessId}/info",
		"초대받은 사람이 보는 서빙 상태 (켠 모델만)", 0), h.myInfo)
	huma.Register(api, op("list-my-serving-keys", http.MethodGet, "/serving/accesses/{accessId}/keys", "내 API 키", 0), h.myKeys)
	huma.Register(api, op("issue-my-serving-key", http.MethodPost, "/serving/accesses/{accessId}/keys",
		"API 키 만들기 (token 은 이때만 보인다, 쓸 수 있는 키 5개까지)", http.StatusCreated), h.issueKey)
	huma.Register(api, op("revoke-my-serving-key", http.MethodDelete, "/serving/accesses/{accessId}/keys/{keyId}",
		"내 API 키 폐기", http.StatusNoContent), h.revokeMyKey)
	huma.Register(api, op("get-my-serving-usage", http.MethodGet, "/serving/accesses/{accessId}/usage", "내 사용량", 0), h.myUsage)

	h.registerRelay(api)
}

// registerRelay 는 OpenAI 모양 입구다. 로그인 대신 API 키(Authorization: Bearer kk_…)로 받고, 오류도 OpenAI 모양({"error":{…}})이다.
func (h *Handler) registerRelay(api huma.API) {
	responses := map[string]*huma.Response{"200": {Description: "카운터의 답 그대로 (stream 이면 SSE)", Content: map[string]*huma.MediaType{
		"application/json": {Schema: &huma.Schema{Type: huma.TypeObject}}, "text/event-stream": {Schema: &huma.Schema{Type: huma.TypeString}}}}}
	huma.Register(api, huma.Operation{OperationID: "serving-list-models", Method: http.MethodGet, Path: "/serving/v1/models", Tags: []string{"serving"},
		Summary: "이 키로 쓸 수 있는 모델 (OpenAI /v1/models)", Responses: responses}, h.relay(false))
	huma.Register(api, huma.Operation{OperationID: "serving-chat-completions", Method: http.MethodPost, Path: "/serving/v1/chat/completions", Tags: []string{"serving"},
		Summary: "카운터로 옮기는 대화 (OpenAI /v1/chat/completions, 본문 1MiB 까지)", Responses: responses}, h.relay(true))
}

func (h *Handler) relay(chat bool) func(context.Context, *struct{}) (*huma.StreamResponse, error) {
	return func(context.Context, *struct{}) (*huma.StreamResponse, error) {
		return &huma.StreamResponse{Body: func(hctx huma.Context) {
			c := humaecho.Unwrap(hctx)
			h.svc.ServeRelay(c.Response(), c.Request(), chat)
		}}, nil
	}
}

func me(ctx context.Context) (uuid.UUID, error) {
	sub, ok := auth.UserFrom(ctx)
	if !ok {
		return uuid.Nil, auth.ErrUnauthorized
	}
	return sub.UserID, nil
}

func ids(ctx context.Context, raw ...string) (uuid.UUID, []uuid.UUID, error) {
	userID, err := me(ctx)
	if err != nil {
		return uuid.Nil, nil, err
	}
	out := make([]uuid.UUID, len(raw))
	for i, s := range raw {
		if out[i], err = uuid.Parse(s); err != nil {
			return uuid.Nil, nil, apperr.BadRequest
		}
	}
	return userID, out, nil
}

// 요청 검사 (Kotlin DTO 의 Bean Validation 문구)
var (
	modelNamePattern = regexp.MustCompile(`[A-Za-z0-9][A-Za-z0-9._/-]*`)
	modelNameMessage = `must match "[A-Za-z0-9][A-Za-z0-9._/-]*"`
)

func notEmpty(n int) validate.Check {
	if n == 0 {
		return "must not be empty"
	}
	return ""
}

func sizeOf(n, lo, hi int) validate.Check {
	if n < lo || n > hi {
		return validate.Check("size must be between " + itoa(lo) + " and " + itoa(hi))
	}
	return ""
}

func check(ok bool, msg string) validate.Check {
	if ok {
		return ""
	}
	return validate.Check(msg)
}

func (h *Handler) putEndpoint(ctx context.Context, in *endpointInput) (*struct{}, error) {
	userID, id, err := ids(ctx, in.ClusterID)
	if err != nil {
		return nil, err
	}
	b := in.Body
	if err := validate.First(validate.NotBlank(b.BaseURL), validate.Size(b.BaseURL, 0, 512), validate.NotBlank(b.ServiceToken),
		validate.Size(b.ServiceToken, 0, 4096), notEmpty(len(b.Models)), sizeOf(len(b.Models), 0, 100)); err != nil {
		return nil, err
	}
	return nil, h.svc.ConfigureEndpoint(ctx, id[0], userID, b.BaseURL, b.ServiceToken, b.Models)
}

func (h *Handler) getEndpoint(ctx context.Context, in *ClusterPath) (*endpointOutput, error) {
	userID, id, err := ids(ctx, in.ClusterID)
	if err != nil {
		return nil, err
	}
	res, err := h.svc.Endpoint(ctx, id[0], userID)
	if err != nil || res == nil {
		return &endpointOutput{}, err
	}
	body, err := json.Marshal(res)
	return &endpointOutput{ContentType: "application/json", Body: body}, err
}

func (h *Handler) deleteEndpoint(ctx context.Context, in *ClusterPath) (*struct{}, error) {
	userID, id, err := ids(ctx, in.ClusterID)
	if err != nil {
		return nil, err
	}
	return nil, h.svc.DeleteEndpoint(ctx, id[0], userID)
}

func (h *Handler) adminInfo(ctx context.Context, in *ClusterPath) (*infoOutput, error) {
	userID, id, err := ids(ctx, in.ClusterID)
	if err != nil {
		return nil, err
	}
	res, err := h.svc.AdminInfo(ctx, id[0], userID)
	return &infoOutput{Body: res}, err
}

func (h *Handler) issueCredential(ctx context.Context, in *credentialInput) (*credentialOutput, error) {
	userID, id, err := ids(ctx, in.ClusterID)
	if err != nil {
		return nil, err
	}
	models := in.Body.Models
	valid := true
	list := make([]string, 0, len(models))
	for _, m := range models {
		if m == nil {
			valid = false
			continue
		}
		if n := utf16Len(*m); n < 1 || n > 200 || validate.Matches(*m, modelNamePattern, "x") != "" {
			valid = false
		}
		list = append(list, *m)
	}
	if err := validate.First(notEmpty(len(models)), sizeOf(len(models), 0, 100), check(valid, "모델 이름이 올바르지 않습니다.")); err != nil {
		return nil, err
	}
	res, err := h.svc.IssueCredential(ctx, id[0], userID, list)
	if err != nil {
		return nil, noStore(err)
	}
	return &credentialOutput{CacheControl: "no-store", Body: res}, nil
}

func (h *Handler) revokeCredential(ctx context.Context, in *ClusterPath) (*struct{}, error) {
	userID, id, err := ids(ctx, in.ClusterID)
	if err != nil {
		return nil, err
	}
	return nil, h.svc.RevokeCredential(ctx, id[0], userID)
}

func (h *Handler) invite(ctx context.Context, in *inviteInput) (*accessOutput, error) {
	userID, id, err := ids(ctx, in.ClusterID)
	if err != nil {
		return nil, err
	}
	e := in.Body.Email
	if err := validate.First(validate.NotBlank(e), validate.Email(e), validate.Size(e, 0, 255)); err != nil {
		return nil, err
	}
	res, err := h.svc.Invite(ctx, id[0], userID, e)
	return &accessOutput{Body: res}, err
}

func (h *Handler) accesses(ctx context.Context, in *listAccessesInput) (*accessPageOutput, error) {
	userID, id, err := ids(ctx, in.ClusterID)
	if err != nil {
		return nil, err
	}
	res, err := h.svc.Accesses(ctx, id[0], userID, in.Page, in.Size)
	return &accessPageOutput{Body: res}, err
}

func (h *Handler) revokeAccess(ctx context.Context, in *ClusterAccessPath) (*struct{}, error) {
	userID, id, err := ids(ctx, in.ClusterID, in.AccessID)
	if err != nil {
		return nil, err
	}
	return nil, h.svc.Revoke(ctx, id[0], id[1], userID)
}

func (h *Handler) adminKeys(ctx context.Context, in *adminKeysInput) (*keyPageOutput, error) {
	userID, id, err := ids(ctx, in.ClusterID, in.AccessID)
	if err != nil {
		return nil, err
	}
	res, err := h.svc.AdminKeys(ctx, id[0], id[1], userID, in.Page, in.Size)
	return &keyPageOutput{Body: res}, err
}

func (h *Handler) revokeAdminKey(ctx context.Context, in *adminKeyInput) (*struct{}, error) {
	userID, id, err := ids(ctx, in.ClusterID, in.AccessID, in.KeyID)
	if err != nil {
		return nil, err
	}
	return nil, h.svc.RevokeAdminKey(ctx, id[0], id[1], userID, id[2])
}

func (h *Handler) modelAccess(ctx context.Context, in *ClusterPath) (*modelAccessOutput, error) {
	userID, id, err := ids(ctx, in.ClusterID)
	if err != nil {
		return nil, err
	}
	res, err := h.svc.ModelAccessList(ctx, id[0], userID)
	return &modelAccessOutput{Body: res}, err
}

func (h *Handler) setModelAccess(ctx context.Context, in *modelAccessInput) (*struct{}, error) {
	userID, id, err := ids(ctx, in.ClusterID)
	if err != nil {
		return nil, err
	}
	b := in.Body
	if err := validate.First(validate.NotBlank(b.Model), validate.Size(b.Model, 0, 200), validate.Matches(b.Model, modelNamePattern, modelNameMessage),
		check(b.Enabled != nil, "must not be null")); err != nil {
		return nil, err
	}
	return nil, h.svc.SetModelAccess(ctx, id[0], userID, b.Model, *b.Enabled)
}

func (h *Handler) adminUsage(ctx context.Context, in *adminUsageInput) (*usageOutput, error) {
	userID, id, err := ids(ctx, in.ClusterID)
	if err != nil {
		return nil, err
	}
	var filter *uuid.UUID
	if in.User != "" {
		u, err := uuid.Parse(in.User)
		if err != nil {
			return nil, apperr.BadRequest
		}
		filter = &u
	}
	from, to, err := in.dates()
	if err != nil {
		return nil, err
	}
	res, err := h.svc.AdminUsage(ctx, id[0], userID, filter, from, to)
	return &usageOutput{Body: res}, err
}

func (h *Handler) overview(ctx context.Context, in *overviewInput) (*overviewOutput, error) {
	userID, id, err := ids(ctx, in.ClusterID)
	if err != nil {
		return nil, err
	}
	var model *string
	if in.Model != "" {
		model = &in.Model
	}
	res, err := h.svc.Overview(ctx, id[0], userID, model)
	return &overviewOutput{Body: res}, err
}

func (h *Handler) myClusters(ctx context.Context, _ *struct{}) (*myClustersOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	res, err := h.svc.MyClusters(ctx, userID)
	return &myClustersOutput{Body: res}, err
}

func (h *Handler) myInvitations(ctx context.Context, _ *struct{}) (*invitationsOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	res, err := h.svc.MyInvitations(ctx, userID)
	return &invitationsOutput{Body: res}, err
}

func (h *Handler) accept(ctx context.Context, in *AccessPath) (*struct{}, error) {
	userID, id, err := ids(ctx, in.AccessID)
	if err != nil {
		return nil, err
	}
	return nil, h.svc.Accept(ctx, id[0], userID)
}

func (h *Handler) decline(ctx context.Context, in *AccessPath) (*struct{}, error) {
	userID, id, err := ids(ctx, in.AccessID)
	if err != nil {
		return nil, err
	}
	return nil, h.svc.Decline(ctx, id[0], userID)
}

func (h *Handler) myInfo(ctx context.Context, in *AccessPath) (*infoOutput, error) {
	userID, id, err := ids(ctx, in.AccessID)
	if err != nil {
		return nil, err
	}
	res, err := h.svc.MyInfo(ctx, id[0], userID)
	return &infoOutput{Body: res}, err
}

func (h *Handler) myKeys(ctx context.Context, in *myKeysInput) (*keyPageOutput, error) {
	userID, id, err := ids(ctx, in.AccessID)
	if err != nil {
		return nil, err
	}
	res, err := h.svc.MyKeys(ctx, id[0], userID, in.Page, in.Size)
	return &keyPageOutput{Body: res}, err
}

func (h *Handler) issueKey(ctx context.Context, in *issueKeyInput) (*issuedKeyOutput, error) {
	userID, id, err := ids(ctx, in.AccessID)
	if err != nil {
		return nil, err
	}
	b := in.Body
	if err := validate.First(validate.NotBlank(b.Name), validate.Size(b.Name, 0, 80)); err != nil {
		return nil, err
	}
	days := defaultExpiryDays
	if b.ExpiresInDays != nil {
		days = int(*b.ExpiresInDays)
	}
	res, err := h.svc.IssueKey(ctx, id[0], userID, trim(b.Name), days)
	if err != nil {
		return nil, err
	}
	return &issuedKeyOutput{CacheControl: "no-store", Body: res}, nil
}

func (h *Handler) revokeMyKey(ctx context.Context, in *myKeyInput) (*struct{}, error) {
	userID, id, err := ids(ctx, in.AccessID, in.KeyID)
	if err != nil {
		return nil, err
	}
	return nil, h.svc.RevokeMyKey(ctx, id[0], userID, id[1])
}

func (h *Handler) myUsage(ctx context.Context, in *myUsageInput) (*usageOutput, error) {
	userID, id, err := ids(ctx, in.AccessID)
	if err != nil {
		return nil, err
	}
	from, to, err := in.dates()
	if err != nil {
		return nil, err
	}
	res, err := h.svc.MyUsage(ctx, id[0], userID, from, to)
	return &usageOutput{Body: res}, err
}

// dates 는 ISO 날짜(yyyy-MM-dd)다. 비면 주지 않은 것으로 본다 (Spring 도 빈 값은 null).
func (q UsageQuery) dates() (from, to *time.Time, err error) {
	parse := func(s string) (*time.Time, error) {
		if s == "" {
			return nil, nil
		}
		t, err := time.Parse(time.DateOnly, s)
		if err != nil {
			return nil, apperr.BadRequest
		}
		return &t, nil
	}
	if from, err = parse(q.From); err != nil {
		return nil, nil, err
	}
	to, err = parse(q.To)
	return from, to, err
}

func utf16Len(s string) int { return len(utf16.Encode([]rune(s))) }

func itoa(n int) string { return strconv.Itoa(n) }

// noStore 는 오류에도 Cache-Control: no-store 를 붙인다. Kotlin 은 본문 검사 뒤 서비스를 부르기 전에 이 헤더를 둔다.
func noStore(err error) error {
	return huma.ErrorWithHeaders(err, http.Header{"Cache-Control": {"no-store"}})
}
