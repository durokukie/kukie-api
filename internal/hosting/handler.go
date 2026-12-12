package hosting

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/durokukie/kukie-api/internal/apperr"
	"github.com/durokukie/kukie-api/internal/auth"
	"github.com/durokukie/kukie-api/internal/httpapi"
	"github.com/durokukie/kukie-api/internal/validate"
)

// textPlain 은 Spring MediaType.parseMediaType("text/plain;charset=UTF-8") 의 글자다.
const textPlain = "text/plain;charset=UTF-8"

// Handler 는 /hosting 경로 묶음이다 (Kotlin HostingController·HostingAgentController·HostingAgentKeyController·
// HostingDbExportController·HostingHistoryController·HostingMembershipController).
type Handler struct {
	svc   *Service
	authn *auth.Authenticator
}

// NewHandler 를 만든다.
func NewHandler(svc *Service, authn *auth.Authenticator) *Handler {
	return &Handler{svc: svc, authn: authn}
}

type appPath struct {
	App string `path:"app" doc:"앱 이름"`
}

type deploymentLogPath struct {
	App          string `path:"app"`
	DeploymentID string `path:"deploymentId" doc:"배포 id (yyyyMMdd'T'HHmmss'Z'-<7자리 hex>)"`
}

type pastLogPath struct {
	App          string `path:"app"`
	Generation   string `path:"generation" doc:"앱 세대 (앱을 처음 만든 시각)"`
	DeploymentID string `path:"deploymentId"`
}

type runtimeLogInput struct {
	App  string `path:"app"`
	From string `query:"from" doc:"ISO-8601 시각. 없으면 to 의 1시간 전"`
	To   string `query:"to" doc:"ISO-8601 시각. 없으면 지금"`
}

type codePath struct {
	Code string `path:"code" doc:"허용 화면의 코드 (ABCD-EFGH, 대소문자·하이픈 무시)"`
}

type keyPath struct {
	KeyID string `path:"keyId" format:"uuid"`
}

type startInput struct {
	Body struct {
		Repository string `json:"repository" doc:"배포할 레포. 목록의 installation.repositories 에 있는 fullName" example:"Recklehs/shop"`
	}
}

type connectInput struct {
	App  string `path:"app"`
	Body struct {
		Repository string `json:"repository" doc:"연결할 레포. 목록의 installation.repositories 에 있는 fullName"`
	}
}

type joinInput struct {
	Body struct {
		Agreed *bool `json:"agreed,omitempty" required:"false" doc:"서비스 종료일(closesOn)에 앱과 데이터가 지워진다는 안내에 동의했는지. true 여야 신청됩니다"`
	}
}

type formInput struct {
	PollToken string `query:"pollToken" doc:"로그인 시작이 준 pollToken (폼 본문으로 보낸다)"`
	RawBody   []byte `contentType:"application/x-www-form-urlencoded" required:"false"`
}

type (
	appsOutput     struct{ Body *HostingAppsResponse }
	commandOutput  struct{ Body *HostingCommandResponse }
	keysOutput     struct{ Body []HostingAgentKeyResponse }
	exportsOutput  struct{ Body *HostingDbExportsResponse }
	historyOutput  struct{ Body *HostingHistoryResponse }
	loginReqOutput struct {
		Body *HostingAgentLoginRequestResponse
	}
	loginOutput struct {
		CacheControl string `header:"Cache-Control"`
		Body         *HostingAgentLoginResponse
	}
	recordOutput struct {
		ContentDisposition string `header:"Content-Disposition"`
		Body               *HostingAppRecordResponse
	}
	// TextOutput 은 글(text/plain) 응답이다. 토큰 받기는 202 면 JSON 이다.
	TextOutput struct {
		Status       int
		ContentType  string `header:"Content-Type"`
		CacheControl string `header:"Cache-Control"`
		Body         []byte
	}
)

func text(s string) *TextOutput {
	return &TextOutput{Status: http.StatusOK, ContentType: textPlain, Body: []byte(s)}
}

// Register 는 경로를 올린다.
func (h *Handler) Register(api huma.API) {
	mw := huma.Middlewares{h.authn.Required(api)}
	op := func(id, method, path, summary string, status int) huma.Operation {
		return huma.Operation{OperationID: id, Method: method, Path: path, Summary: summary, Tags: []string{"hosting"},
			Security: httpapi.Authenticated, Middlewares: mw, DefaultStatus: status}
	}
	public := func(id, method, path, summary string, status int) huma.Operation {
		return huma.Operation{OperationID: id, Method: method, Path: path, Summary: summary, Tags: []string{"hosting-agent"}, DefaultStatus: status}
	}
	huma.Register(api, op("get-hosting-apps", http.MethodGet, "/hosting/apps", "내 호스팅 앱 목록 (가입 여부, 허용한 레포, 건너뛴 push)", 0), h.apps)
	huma.Register(api, op("start-hosting-app", http.MethodPost, "/hosting/apps", "허용한 레포로 앱 시작 (배포기에 deploy 명령)", http.StatusAccepted), h.start)
	huma.Register(api, op("get-hosting-app", http.MethodGet, "/hosting/apps/{app}",
		"앱 상세 (배포 20건·실행 상태·시작 명령 재시도). 마지막 배포가 시작하지 못했으면 재시도를 시작한다", 0), h.app)
	huma.Register(api, op("analyze-hosting-failure", http.MethodPost, "/hosting/apps/{app}/deployments/{deploymentId}/analysis",
		"실패한 배포의 원인 AI 분석 (같은 배포는 저장한 답, 하루 10번)", 0), h.analyze)
	huma.Register(api, op("delete-hosting-app", http.MethodDelete, "/hosting/apps/{app}", "앱 지우기 (배포기에 delete 명령)", http.StatusAccepted), h.delete)
	huma.Register(api, op("redeploy-hosting-app", http.MethodPost, "/hosting/apps/{app}/redeploy",
		"다시 배포 (업로드 앱은 마지막 업로드를 다시 보낸다)", http.StatusAccepted), h.redeploy)
	huma.Register(api, op("connect-hosting-app", http.MethodPost, "/hosting/apps/{app}/connect", "업로드 앱에 레포 잇기", http.StatusAccepted), h.connect)
	huma.Register(api, op("get-hosting-build-log", http.MethodGet, "/hosting/apps/{app}/deployments/{deploymentId}/log", "빌드 로그 (text/plain)", 0), h.buildLog)
	huma.Register(api, op("get-hosting-runtime-log", http.MethodGet, "/hosting/apps/{app}/logs",
		"실행 로그 (text/plain, 기본 최근 1시간, 31일까지, 10MB 까지)", 0), h.runtimeLog)
	huma.Register(api, op("export-hosting-app-record", http.MethodGet, "/hosting/apps/{app}/record", "앱 기록 내려받기 (앱·상태·배포 기록 전부)", 0), h.record)
	huma.Register(api, op("start-hosting-db-export", http.MethodPost, "/hosting/db/exports", "팀 DB 내보내기 요청 (팀마다 10분에 한 번)", http.StatusAccepted), h.startExport)
	huma.Register(api, op("get-hosting-db-exports", http.MethodGet, "/hosting/db/exports", "팀 DB 내보내기 목록 (최신 10건)", 0), h.exports)
	huma.Register(api, op("get-hosting-history", http.MethodGet, "/hosting/history", "지운 앱의 배포 기록", 0), h.history)
	huma.Register(api, op("get-hosting-past-build-log", http.MethodGet, "/hosting/history/{app}/{generation}/deployments/{deploymentId}/log",
		"지운 앱의 빌드 로그 (text/plain)", 0), h.pastLog)
	huma.Register(api, op("join-hosting", http.MethodPost, "/hosting/membership", "호스팅 사용 신청 (배포기에 join 명령)", http.StatusAccepted), h.join)
	huma.Register(api, op("get-hosting-agent-keys", http.MethodGet, "/hosting/agent-keys", "연결한 코딩 에이전트 (쓸 수 있는 키, 최근에 쓴 것부터)", 0), h.keys)
	huma.Register(api, op("revoke-hosting-agent-key", http.MethodDelete, "/hosting/agent-keys/{keyId}", "에이전트 끊기 (남의 키여도 204)", http.StatusNoContent), h.revoke)
	huma.Register(api, op("get-hosting-agent-login", http.MethodGet, "/hosting/agent/login/{code}", "허용 화면이 보여 줄 로그인 요청", 0), h.getLogin)
	huma.Register(api, op("approve-hosting-agent-login", http.MethodPost, "/hosting/agent/login/{code}/approve", "에이전트 로그인 허용", http.StatusNoContent), h.approve)
	huma.Register(api, op("deny-hosting-agent-login", http.MethodPost, "/hosting/agent/login/{code}/deny", "에이전트 로그인 거부", http.StatusNoContent), h.deny)
	huma.Register(api, public("start-hosting-agent-login", http.MethodPost, "/hosting/agent/login",
		"코딩 에이전트 로그인 시작 (코드·허용 화면 주소·pollToken, 서버 전체 1분 120번)", 0), h.startLogin)
	huma.Register(api, public("poll-hosting-agent-token", http.MethodPost, "/hosting/agent/token",
		"허용을 기다려 에이전트 키 받기. 허용되면 200 text/plain 'Authorization: Bearer hk_…', 아직이면 202 {\"status\":\"pending\"}", 0), h.token)
	agent := func(id, method, path, summary string, status int) huma.Operation {
		return huma.Operation{OperationID: id, Method: method, Path: path, Summary: summary, Tags: []string{"hosting-agent"},
			Security: httpapi.Authenticated, Middlewares: huma.Middlewares{h.authn.RequiredAgent(api)}, DefaultStatus: status}
	}
	huma.Register(api, agent("create-hosting-agent-deploy", http.MethodPost, "/hosting/agent/deploys",
		"폴더를 올릴 주소 받기 (폼: name, bytes). 에이전트 키로 부른다", http.StatusCreated), h.createDeploy)
	huma.Register(api, agent("start-hosting-agent-deploy", http.MethodPost, "/hosting/agent/deploys/{deployId}/start",
		"올라온 폴더로 배포 시작 (겹쳐 불러도 명령은 하나)", http.StatusAccepted), h.startDeploy)
	huma.Register(api, agent("wait-hosting-agent-deploy", http.MethodGet, "/hosting/agent/deploys/{deployId}/wait",
		"배포 결과 기다리기 (timeout 초, 최대 40초). done 이 true 가 될 때까지 다시 부른다", 0), h.waitDeploy)
	// Huma 는 RawBody 를 늘 필수로 둔다. Kotlin 은 쿼리로 보내도 받으므로 본문을 필수에서 뺀다
	for _, p := range []string{"/hosting/agent/token", "/hosting/agent/deploys"} {
		if item := api.OpenAPI().Paths[p]; item != nil && item.Post != nil && item.Post.RequestBody != nil {
			item.Post.RequestBody.Required = false
		}
	}
}

type analysisOutput struct {
	Body *HostingFailureAnalysisResponse
}
type appDetailOutput struct{ Body *HostingAppDetailResponse }
type deployCreatedOutput struct{ Body *HostingAgentDeployResponse }
type deployStatusOutput struct {
	Body *HostingAgentDeployStatusResponse
}

type deployPath struct {
	DeployID string `path:"deployId" doc:"만들기가 준 deployId"`
}

type waitInput struct {
	DeployID string `path:"deployId"`
	Timeout  string `query:"timeout" doc:"기다릴 초 (0~40). 없으면 40"`
}

type createDeployInput struct {
	Name    string `query:"name" doc:"앱 이름. 영소문자로 시작, 영소문자·숫자·하이픈, 30자 이하 (폼 본문으로 보낸다)"`
	Bytes   string `query:"bytes" doc:"올릴 .tar.gz 의 크기(바이트). 50MB 까지"`
	RawBody []byte `contentType:"application/x-www-form-urlencoded" required:"false"`
}

func (h *Handler) app(ctx context.Context, in *appPath) (*appDetailOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	out, err := h.svc.App(ctx, userID, in.App)
	return &appDetailOutput{Body: out}, err
}

func (h *Handler) analyze(ctx context.Context, in *deploymentLogPath) (*analysisOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	out, err := h.svc.AnalyzeFailure(ctx, userID, in.App, in.DeploymentID)
	return &analysisOutput{Body: out}, err
}

// formValue 는 Spring 의 요청 파라미터다: 쿼리를 먼저, 없으면 폼 본문.
func formValue(query string, form url.Values, name string) (string, bool) {
	if query != "" {
		return query, true
	}
	if form.Has(name) {
		return form.Get(name), true
	}
	return "", false
}

// createDeploy 는 Kotlin CreateHostingAgentDeployRequest(@ModelAttribute @Valid)다: name @NotBlank, bytes @NotNull @Positive.
func (h *Handler) createDeploy(ctx context.Context, in *createDeployInput) (*deployCreatedOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	form, _ := url.ParseQuery(string(in.RawBody))
	name, _ := formValue(in.Name, form, "name")
	rawBytes, _ := formValue(in.Bytes, form, "bytes")
	if err := validate.First(validate.NotBlank(name)); err != nil {
		return nil, err
	}
	// 빈 값은 Spring 이 null 로 바꾼다
	if rawBytes == "" {
		return nil, validate.Fail("must not be null")
	}
	n, perr := strconv.ParseInt(rawBytes, 10, 64)
	if perr != nil {
		return nil, validate.Fail("Failed to convert property value of type 'java.lang.String' to required type 'java.lang.Long' for property 'bytes'; " +
			"For input string: \"" + rawBytes + "\"")
	}
	if err := validate.First(validate.Positive(n)); err != nil {
		return nil, err
	}
	out, err := h.svc.CreateDeploy(ctx, userID, name, n)
	return &deployCreatedOutput{Body: out}, err
}

func (h *Handler) startDeploy(ctx context.Context, in *deployPath) (*commandOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	out, err := h.svc.StartDeploy(ctx, userID, in.DeployID)
	return &commandOutput{Body: out}, err
}

func (h *Handler) waitDeploy(ctx context.Context, in *waitInput) (*deployStatusOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	var timeout *int64
	if in.Timeout != "" {
		n, err := strconv.ParseInt(in.Timeout, 10, 64)
		if err != nil {
			return nil, apperr.BadRequest
		}
		timeout = &n
	}
	out, err := h.svc.WaitDeploy(ctx, userID, in.DeployID, timeout)
	return &deployStatusOutput{Body: out}, err
}

func me(ctx context.Context) (uuid.UUID, error) {
	sub, ok := auth.UserFrom(ctx)
	if !ok {
		return uuid.Nil, auth.ErrUnauthorized
	}
	return sub.UserID, nil
}

func (h *Handler) apps(ctx context.Context, _ *struct{}) (*appsOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	out, err := h.svc.Apps(ctx, userID)
	return &appsOutput{Body: out}, err
}

func (h *Handler) start(ctx context.Context, in *startInput) (*commandOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	if err := validate.First(validate.NotBlank(in.Body.Repository)); err != nil {
		return nil, err
	}
	out, err := h.svc.Start(ctx, userID, in.Body.Repository)
	return &commandOutput{Body: out}, err
}

func (h *Handler) command(ctx context.Context, app, typ string) (*commandOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	out, err := h.svc.SendCommand(ctx, userID, app, typ)
	return &commandOutput{Body: out}, err
}

func (h *Handler) delete(ctx context.Context, in *appPath) (*commandOutput, error) {
	return h.command(ctx, in.App, cmdDelete)
}

func (h *Handler) redeploy(ctx context.Context, in *appPath) (*commandOutput, error) {
	return h.command(ctx, in.App, cmdRedeploy)
}

func (h *Handler) connect(ctx context.Context, in *connectInput) (*commandOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	if err := validate.First(validate.NotBlank(in.Body.Repository)); err != nil {
		return nil, err
	}
	out, err := h.svc.Connect(ctx, userID, in.App, in.Body.Repository)
	return &commandOutput{Body: out}, err
}

func (h *Handler) buildLog(ctx context.Context, in *deploymentLogPath) (*TextOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	l, err := h.svc.BuildLog(ctx, userID, in.App, in.DeploymentID)
	if err != nil {
		return nil, err
	}
	return text(l), nil
}

// instantQuery 는 Spring @DateTimeFormat(iso = DATE_TIME) Instant 다. 빈 값은 없는 것과 같고, 읽지 못하면 400.
func instantQuery(s string) (*time.Time, error) {
	if s == "" {
		return nil, nil
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return nil, apperr.BadRequest
	}
	return &t, nil
}

func (h *Handler) runtimeLog(ctx context.Context, in *runtimeLogInput) (*TextOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	from, err := instantQuery(in.From)
	if err != nil {
		return nil, err
	}
	to, err := instantQuery(in.To)
	if err != nil {
		return nil, err
	}
	l, err := h.svc.RuntimeLog(ctx, userID, in.App, from, to)
	if err != nil {
		return nil, err
	}
	return text(l), nil
}

func (h *Handler) record(ctx context.Context, in *appPath) (*recordOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	out, err := h.svc.Record(ctx, userID, in.App)
	if err != nil {
		return nil, err
	}
	// Spring ContentDisposition.attachment().filename(name) 와 같은 글자
	return &recordOutput{ContentDisposition: `attachment; filename="kukie-app-` + out.App.App + `.json"`, Body: out}, nil
}

func (h *Handler) startExport(ctx context.Context, _ *struct{}) (*commandOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	out, err := h.svc.StartDBExport(ctx, userID)
	return &commandOutput{Body: out}, err
}

func (h *Handler) exports(ctx context.Context, _ *struct{}) (*exportsOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	out, err := h.svc.DBExports(ctx, userID)
	return &exportsOutput{Body: out}, err
}

func (h *Handler) history(ctx context.Context, _ *struct{}) (*historyOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	out, err := h.svc.History(ctx, userID)
	return &historyOutput{Body: out}, err
}

func (h *Handler) pastLog(ctx context.Context, in *pastLogPath) (*TextOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	l, err := h.svc.PastBuildLog(ctx, userID, in.App, in.Generation, in.DeploymentID)
	if err != nil {
		return nil, err
	}
	return text(l), nil
}

func (h *Handler) join(ctx context.Context, in *joinInput) (*commandOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	// Kotlin 은 Boolean 칸이 빠지거나 null 이면 본문을 읽지 못한 것으로 본다
	if in.Body.Agreed == nil {
		return nil, apperr.BadRequest
	}
	out, err := h.svc.Join(ctx, userID, *in.Body.Agreed)
	return &commandOutput{Body: out}, err
}

func (h *Handler) keys(ctx context.Context, _ *struct{}) (*keysOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	out, err := h.svc.keys.List(ctx, userID)
	return &keysOutput{Body: out}, err
}

func (h *Handler) revoke(ctx context.Context, in *keyPath) (*struct{}, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	id, err := uuid.Parse(in.KeyID)
	if err != nil {
		return nil, apperr.BadRequest
	}
	return nil, h.svc.keys.Revoke(ctx, userID, id)
}

func (h *Handler) getLogin(ctx context.Context, in *codePath) (*loginReqOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	out, err := h.svc.GetLogin(ctx, userID, in.Code)
	return &loginReqOutput{Body: out}, err
}

func (h *Handler) approve(ctx context.Context, in *codePath) (*struct{}, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	return nil, h.svc.Approve(ctx, userID, in.Code)
}

func (h *Handler) deny(ctx context.Context, in *codePath) (*struct{}, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	return nil, h.svc.Deny(ctx, userID, in.Code)
}

func (h *Handler) startLogin(ctx context.Context, _ *struct{}) (*loginOutput, error) {
	out, err := h.svc.StartLogin(ctx)
	if err != nil {
		return nil, err
	}
	return &loginOutput{CacheControl: "no-store", Body: out}, nil
}

// token 은 Spring @RequestParam 처럼 쿼리를 먼저, 없으면 폼 본문을 본다. 둘 다 없으면 400.
func (h *Handler) token(ctx context.Context, in *formInput) (*TextOutput, error) {
	pollToken, found := in.PollToken, in.PollToken != ""
	if !found {
		form, err := url.ParseQuery(string(in.RawBody))
		if err == nil && form.Has("pollToken") {
			pollToken, found = form.Get("pollToken"), true
		}
	}
	if !found {
		return nil, apperr.BadRequest
	}
	key, err := h.svc.PollToken(ctx, pollToken)
	if err != nil {
		return nil, err
	}
	if key == "" {
		return &TextOutput{Status: http.StatusAccepted, ContentType: "application/json", Body: []byte(`{"status":"pending"}`)}, nil
	}
	// 에이전트가 파일로 받아 curl -H @파일 로 쓴다. 토큰이 화면과 대화 기록에 찍히지 않는다
	// Kotlin 은 MediaType.TEXT_PLAIN (charset 없음) 이다
	return &TextOutput{Status: http.StatusOK, ContentType: "text/plain", CacheControl: "no-store", Body: []byte("Authorization: Bearer " + key + "\n")}, nil
}
