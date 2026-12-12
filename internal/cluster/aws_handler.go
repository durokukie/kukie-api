package cluster

import (
	"context"
	"net/http"
	"regexp"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/durokukie/kukie-api/internal/apperr"
	"github.com/durokukie/kukie-api/internal/auth"
	"github.com/durokukie/kukie-api/internal/httpapi"
	"github.com/durokukie/kukie-api/internal/validate"
)

// AWSHandler 는 /clusters/aws 경로 묶음이다 (Kotlin AwsClusterController). 모두 로그인한 팀 관리자만 쓴다.
type AWSHandler struct {
	svc   *AWSService
	authn *auth.Authenticator
}

// NewAWSHandler 를 만든다.
func NewAWSHandler(svc *AWSService, authn *auth.Authenticator) *AWSHandler {
	return &AWSHandler{svc: svc, authn: authn}
}

// 요청 DTO 의 Bean Validation 규칙·문구 (Kotlin AwsStackOptions·요청 DTO)
var (
	accessLevelPattern       = regexp.MustCompile(`^(full|limited)$`)
	allowedNamespacesPattern = regexp.MustCompile(`^[a-z0-9][-a-z0-9]*\*?$`)
	gpuClusterPatternPattern = regexp.MustCompile(`^[-_*?0-9A-Za-z]{0,100}$`)
	accountIDPattern         = regexp.MustCompile(`\d{12}`)
	eksClusterNamePattern    = regexp.MustCompile(`[0-9A-Za-z][A-Za-z0-9_-]*`)
)

const (
	msgAccessLevel        = "권한 레벨은 full 또는 limited 여야 합니다."
	msgAllowedNamespaces  = "네임스페이스는 소문자·숫자·하이픈으로 된 이름이고 끝에만 * 를 붙일 수 있습니다."
	msgGPUClusterPattern  = "GPU 클러스터 패턴은 100자 이하의 영문·숫자·-·_·*·? 여야 합니다."
	msgGPUPatternRequired = "GPU 노드 조작을 켜면 GPU 클러스터 패턴을 적어야 합니다."
)

// yamlContentType 은 Spring MediaType("application", "yaml", UTF_8) 의 글자다.
const yamlContentType = "application/yaml;charset=UTF-8"

// patternPtr 는 @Pattern 이다. null 은 보지 않는다.
func patternPtr(s *string, re *regexp.Regexp, message string) validate.Check {
	if s == nil {
		return ""
	}
	return validate.Matches(*s, re, message)
}

// mustMatch 는 Hibernate 의 @Pattern 기본 문구다.
func mustMatch(re *regexp.Regexp) string { return `must match "` + re.String() + `"` }

// gpuPatternGiven 은 템플릿 Rules 와 같다 — GpuNodeControl 이 true 면 GpuClusterPattern 이 있어야 스택이 만들어진다 (@AssertTrue).
func gpuPatternGiven(gpuNodeControl *bool, pattern *string) validate.Check {
	if gpuNodeControl != nil && *gpuNodeControl && (pattern == nil || isBlank(*pattern)) {
		return msgGPUPatternRequired
	}
	return ""
}

// stackOptions 는 Kotlin toOptions·toCommand 다. 비운 namespace 는 템플릿 기본값, 비운 GPU 패턴은 없음이다.
func stackOptions(level string, allowed *string, gpu *bool, pattern *string) AWSStackOptions {
	o := AWSStackOptions{AccessLevel: level, AllowedNamespaces: DefaultAllowedNamespaces}
	if allowed != nil && !isBlank(*allowed) {
		o.AllowedNamespaces = *allowed
	}
	if gpu != nil {
		o.GPUNodeControl = *gpu
	}
	if pattern != nil && !isBlank(*pattern) {
		o.GPUClusterPattern = pattern
	}
	return o
}

// ConnectionPath 는 {connectionId} 경로다.
type ConnectionPath struct {
	ConnectionID string `path:"connectionId" format:"uuid"`
}

type startAWSInput struct {
	Body struct {
		_      struct{} `json:"-" additionalProperties:"true"`
		TeamID string   `json:"teamId" format:"uuid"`
	}
}

type listAWSInput struct {
	TeamID string `query:"teamId" required:"true" format:"uuid"`
}

type awsTemplateInput struct {
	ConnectionPath
	AccessLevel       string `query:"accessLevel" doc:"full·limited. 주면 화면에서 고른 값을 템플릿 기본값으로 채운다"`
	AllowedNamespaces string `query:"allowedNamespaces" doc:"limited 일 때 허용할 namespace 패턴 (기본 kukie-*)"`
	GPUNodeControl    string `query:"gpuNodeControl" doc:"true·false"`
	GPUClusterPattern string `query:"gpuClusterPattern" doc:"GPU 노드 수를 바꿀 EKS 이름 패턴"`
}

type connectRoleInput struct {
	ConnectionPath
	Body struct {
		_                 struct{} `json:"-" additionalProperties:"true"`
		RoleARN           string   `json:"roleArn" doc:"스택 출력 RoleArn (200자 이하)"`
		AccessLevel       string   `json:"accessLevel" enum:"full,limited" doc:"스택 출력 AccessLevel"`
		GPUNodeControl    *bool    `json:"gpuNodeControl,omitempty" doc:"스택 출력 GpuNodeControl (기본 false)"`
		GPUClusterPattern *string  `json:"gpuClusterPattern,omitempty" doc:"스택 출력 GpuClusterPattern (적었을 때만)"`
	}
}

type issueAWSInput struct {
	ConnectionPath
	Body struct {
		_                 struct{} `json:"-" additionalProperties:"true"`
		AccessLevel       string   `json:"accessLevel" enum:"full,limited"`
		AllowedNamespaces *string  `json:"allowedNamespaces,omitempty" doc:"비우면 템플릿 기본값 kukie-*"`
		GPUNodeControl    *bool    `json:"gpuNodeControl,omitempty"`
		GPUClusterPattern *string  `json:"gpuClusterPattern,omitempty"`
	}
}

type candidatesInput struct {
	Body struct {
		_            struct{} `json:"-" additionalProperties:"true"`
		ConnectionID string   `json:"connectionId" format:"uuid"`
		AccountID    string   `json:"accountId" doc:"12자리 AWS 계정 번호"`
	}
}

type registerEKSInput struct {
	Body struct {
		_            struct{} `json:"-" additionalProperties:"true"`
		ConnectionID string   `json:"connectionId" format:"uuid"`
		AccountID    string   `json:"accountId" doc:"12자리 AWS 계정 번호"`
		Region       string   `json:"region"`
		ClusterName  string   `json:"clusterName" doc:"EKS 클러스터 이름 (100자 이하)"`
		Namespace    string   `json:"namespace"`
		Name         string   `json:"name" doc:"Kukie 에 보일 이름 (100자 이하)"`
	}
}

type awsConnectionOutput struct{ Body AWSConnectionResponse }
type awsConnectionsOutput struct{ Body []AWSConnectionResponse }
type awsDisconnectionOutput struct{ Body AWSDisconnectionResponse }
type awsInstallCodeOutput struct{ Body AWSInstallCodeResponse }
type candidatesOutput struct{ Body []EKSCandidate }

type awsTemplateOutput struct {
	ContentType        string `header:"Content-Type"`
	ContentDisposition string `header:"Content-Disposition"`
	Body               []byte
}

// Register 는 작업 여덟 개를 올린다.
func (h *AWSHandler) Register(api huma.API) {
	mw := huma.Middlewares{h.authn.Required(api)}
	op := func(id, method, path, summary string, status int) huma.Operation {
		return huma.Operation{OperationID: id, Method: method, Path: path, Summary: summary, Tags: []string{"cluster"},
			Security: httpapi.Authenticated, Middlewares: mw, DefaultStatus: status}
	}
	huma.Register(api, op("start-aws-connection", http.MethodPost, "/clusters/aws/connections",
		"AWS 계정 연결 시작 (팀 관리자). 역할 ARN 을 아직 받지 못한 연결이 있으면 그 연결을 준다", 0), h.start)
	huma.Register(api, op("get-aws-connections", http.MethodGet, "/clusters/aws/connections",
		"팀의 AWS 연결 목록 (팀 관리자). 해제한 연결은 고객이 스택을 지웠는지 함께 준다", 0), h.list)
	tmpl := op("get-aws-access-template", http.MethodGet, "/clusters/aws/connections/{connectionId}/template",
		"팀 값을 기본값으로 채운 CloudFormation 템플릿 v7 내려받기 (application/yaml)", 0)
	tmpl.Responses = map[string]*huma.Response{"200": {Description: "CloudFormation 템플릿", Content: map[string]*huma.MediaType{
		"application/yaml": {Schema: &huma.Schema{Type: huma.TypeString}}}}}
	huma.Register(api, tmpl, h.template)
	huma.Register(api, op("connect-aws-role", http.MethodPost, "/clusters/aws/connections/{connectionId}/role",
		"스택 출력 RoleArn 을 붙여 넣어 연결 (역할을 맡아 본 뒤 저장)", 0), h.connectRole)
	huma.Register(api, op("issue-aws-install-code", http.MethodPost, "/clusters/aws/connections/{connectionId}/install-code",
		"AWS CloudShell 한 줄 연결 명령 만들기 (1시간, 다시 만들면 앞 코드는 못 씀)", 0), h.issueCode)
	huma.Register(api, op("disconnect-aws-connection", http.MethodDelete, "/clusters/aws/connections/{connectionId}",
		"AWS 연결 해제. EKS access entry 를 정리하고 고객이 스택을 지울 콘솔 주소를 준다", 0), h.disconnect)
	huma.Register(api, op("get-eks-candidates", http.MethodPost, "/clusters/aws/candidates",
		"설정한 리전들의 EKS 클러스터 (팀 관리자)", 0), h.candidates)
	huma.Register(api, op("register-eks-cluster", http.MethodPost, "/clusters/aws",
		"EKS 클러스터 등록 (팀 관리자). KukieAccess 역할을 access entry 로 붙이고 namespace 를 확인한다", http.StatusCreated), h.registerEKS)
}

func (h *AWSHandler) start(ctx context.Context, in *startAWSInput) (*awsConnectionOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	teamID, err := parse(in.Body.TeamID)
	if err != nil {
		return nil, err
	}
	res, err := h.svc.Start(ctx, userID, teamID)
	return &awsConnectionOutput{Body: res}, err
}

func (h *AWSHandler) list(ctx context.Context, in *listAWSInput) (*awsConnectionsOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	teamID, err := parse(in.TeamID)
	if err != nil {
		return nil, err
	}
	res, err := h.svc.List(ctx, userID, teamID)
	return &awsConnectionsOutput{Body: res}, err
}

// springBool 은 Spring 이 쿼리 파라미터를 Boolean 으로 읽는 규칙이다 (CustomBooleanEditor).
func springBool(s string) (*bool, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "":
		return nil, true
	case "true", "on", "yes", "1":
		v := true
		return &v, true
	case "false", "off", "no", "0":
		v := false
		return &v, true
	}
	return nil, false
}

func queryValue(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func (h *AWSHandler) template(ctx context.Context, in *awsTemplateInput) (*awsTemplateOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	id, err := parse(in.ConnectionID)
	if err != nil {
		return nil, err
	}
	// Kotlin AwsTemplateOptionsRequest (@ModelAttribute). 빈 값은 주지 않은 것으로 본다
	level, allowed, pattern := queryValue(in.AccessLevel), queryValue(in.AllowedNamespaces), queryValue(in.GPUClusterPattern)
	gpu, ok := springBool(in.GPUNodeControl)
	if !ok {
		return nil, apperr.BadRequest
	}
	if err := validate.First(patternPtr(level, accessLevelPattern, msgAccessLevel), patternPtr(allowed, allowedNamespacesPattern, msgAllowedNamespaces),
		patternPtr(pattern, gpuClusterPatternPattern, msgGPUClusterPattern), gpuPatternGiven(gpu, pattern)); err != nil {
		return nil, err
	}
	var options *AWSStackOptions
	if level != nil {
		o := stackOptions(*level, allowed, gpu, pattern)
		options = &o
	}
	name, body, err := h.svc.Template(ctx, userID, id, options)
	if err != nil {
		return nil, err
	}
	return &awsTemplateOutput{ContentType: yamlContentType, ContentDisposition: `attachment; filename="` + name + `"`, Body: []byte(body)}, nil
}

func (h *AWSHandler) connectRole(ctx context.Context, in *connectRoleInput) (*awsConnectionOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	id, err := parse(in.ConnectionID)
	if err != nil {
		return nil, err
	}
	// Kotlin ConnectAwsRoleRequest: roleArn @NotBlank @Size(max = 200), gpuClusterPattern @Pattern
	b := in.Body
	if err := validate.First(validate.NotBlank(b.RoleARN), validate.Size(b.RoleARN, 0, 200),
		patternPtr(b.GPUClusterPattern, gpuClusterPatternPattern, mustMatch(gpuClusterPatternPattern))); err != nil {
		return nil, err
	}
	res, err := h.svc.ConnectRole(ctx, ConnectRoleInput{UserID: userID, ConnectionID: id, RoleARN: b.RoleARN, AccessLevel: b.AccessLevel,
		GPUNodeControl: b.GPUNodeControl != nil && *b.GPUNodeControl, GPUClusterPattern: b.GPUClusterPattern})
	return &awsConnectionOutput{Body: res}, err
}

func (h *AWSHandler) issueCode(ctx context.Context, in *issueAWSInput) (*awsInstallCodeOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	id, err := parse(in.ConnectionID)
	if err != nil {
		return nil, err
	}
	b := in.Body
	if err := validate.First(patternPtr(b.AllowedNamespaces, allowedNamespacesPattern, msgAllowedNamespaces),
		patternPtr(b.GPUClusterPattern, gpuClusterPatternPattern, msgGPUClusterPattern), gpuPatternGiven(b.GPUNodeControl, b.GPUClusterPattern)); err != nil {
		return nil, err
	}
	res, err := h.svc.IssueInstallCode(ctx, userID, id, stackOptions(b.AccessLevel, b.AllowedNamespaces, b.GPUNodeControl, b.GPUClusterPattern))
	return &awsInstallCodeOutput{Body: res}, err
}

func (h *AWSHandler) disconnect(ctx context.Context, in *ConnectionPath) (*awsDisconnectionOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	id, err := parse(in.ConnectionID)
	if err != nil {
		return nil, err
	}
	res, err := h.svc.Disconnect(ctx, userID, id)
	return &awsDisconnectionOutput{Body: res}, err
}

func (h *AWSHandler) candidates(ctx context.Context, in *candidatesInput) (*candidatesOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	id, err := parse(in.Body.ConnectionID)
	if err != nil {
		return nil, err
	}
	if err := validate.First(validate.Matches(in.Body.AccountID, accountIDPattern, mustMatch(accountIDPattern))); err != nil {
		return nil, err
	}
	res, err := h.svc.Candidates(ctx, userID, id, in.Body.AccountID)
	return &candidatesOutput{Body: res}, err
}

func (h *AWSHandler) registerEKS(ctx context.Context, in *registerEKSInput) (*clusterCreatedOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	b := in.Body
	id, err := parse(b.ConnectionID)
	if err != nil {
		return nil, err
	}
	// Kotlin RegisterEksClusterRequest 의 칸 순서
	if err := validate.First(validate.Matches(b.AccountID, accountIDPattern, mustMatch(accountIDPattern)), validate.NotBlank(b.Region),
		validate.Size(b.ClusterName, 0, 100), validate.Matches(b.ClusterName, eksClusterNamePattern, mustMatch(eksClusterNamePattern)),
		validate.NotBlank(b.Namespace), validate.NotBlank(b.Name), validate.Size(b.Name, 0, 100)); err != nil {
		return nil, err
	}
	c, err := h.svc.RegisterEKS(ctx, RegisterEKSInput{UserID: userID, ConnectionID: id, AccountID: b.AccountID, Region: trim(b.Region),
		ClusterName: b.ClusterName, Namespace: trim(b.Namespace), Name: trim(b.Name)})
	if err != nil {
		return nil, err
	}
	return &clusterCreatedOutput{Status: http.StatusCreated, Body: c}, nil
}

// AWSShellHandler 는 고객의 AWS CloudShell 이 로그인 없이 연결 코드로만 부르는 /aws/install/{code} 다 (Kotlin AwsInstallController).
// 셸이 읽도록 오류도 JSON 이 아닌 한 줄 글로 준다. 방금 만든 역할을 아직 맡을 수 없으면 503 을 주어 `curl --retry` 가 다시 부르게 한다.
type AWSShellHandler struct{ svc *AWSService }

// NewAWSShellHandler 를 만든다.
func NewAWSShellHandler(svc *AWSService) *AWSShellHandler { return &AWSShellHandler{svc: svc} }

// completeAWSBody 는 Kotlin CompleteAwsInstallRequest 다. CloudShell 이 get-caller-identity 로 읽은 자기 계정 번호.
type completeAWSBody struct {
	AccountID *string `json:"accountId" doc:"12자리 AWS 계정 번호"`
}

const roleNotReady = "방금 만든 역할을 아직 맡을 수 없습니다. 역할이 AWS 에 퍼지는 데 몇 초 걸립니다. 계속 실패하면 스택이 만들어졌는지 확인해 주세요."

// awsShellRemap 은 Kotlin AwsInstallController.shellError 다.
func awsShellRemap(e *apperr.Error) (int, string, bool) {
	if e.Code == ErrAWSRoleNotAssumable.Code {
		return http.StatusServiceUnavailable, roleNotReady, true
	}
	return 0, "", false
}

var completeAccountPattern = regexp.MustCompile(`^\d{12}$`)

// Register 는 공개 경로 두 개를 올린다.
func (h *AWSShellHandler) Register(api huma.API) {
	huma.Register(api, huma.Operation{OperationID: "get-aws-install-template", Method: http.MethodGet, Path: "/aws/install/{code}/template",
		Summary: "AWS CloudShell 한 줄: 템플릿 받기 (공개)", Tags: []string{"cluster"},
		Description: "코드를 만들 때 고른 값까지 모두 기본값으로 채운 CloudFormation 템플릿 v7 (application/yaml). " +
			"코드가 없거나 만료됐으면 한 줄 글(text/plain)로 알린다.",
		Responses: map[string]*huma.Response{"200": {Description: "CloudFormation 템플릿", Content: map[string]*huma.MediaType{
			"application/yaml": {Schema: &huma.Schema{Type: huma.TypeString}}}}}}, h.template)
	huma.Register(api, huma.Operation{OperationID: "complete-aws-install", Method: http.MethodPost, Path: "/aws/install/{code}/complete",
		Summary: "AWS CloudShell 한 줄: 연결 마치기 (공개)", Tags: []string{"cluster"},
		Description: "스택을 만든 계정 번호({accountId})로 코드를 만든 팀 관리자의 이름으로 역할 붙여 넣기와 같은 연결을 한다. " +
			"답과 오류는 셸이 읽을 한 줄 글(text/plain)이고, 방금 만든 역할을 아직 맡을 수 없으면 503 이다."}, h.complete)
	jsonRawBody(api, "/aws/install/{code}/complete", completeAWSBody{}, "CompleteAWSBody")
}

func (h *AWSShellHandler) template(ctx context.Context, in *InstallCodePath) (*ShellOutput, error) {
	body, err := h.svc.InstallTemplate(ctx, in.Code)
	if err != nil {
		return shellError(err, awsShellRemap)
	}
	return &ShellOutput{Status: http.StatusOK, ContentType: yamlContentType, CacheControl: "no-store", Body: []byte(body)}, nil
}

func (h *AWSShellHandler) complete(ctx context.Context, in *shellCompleteInput) (*ShellOutput, error) {
	var body completeAWSBody
	if out := readShellJSON(in.RawBody, &body); out != nil {
		return out, nil
	}
	accountID := ""
	if body.AccountID != nil {
		accountID = *body.AccountID
	}
	if out := firstViolation(notNullMessage(body.AccountID, "accountId 가 필요합니다."),
		patternPtr(body.AccountID, completeAccountPattern, "accountId 는 12자리 숫자여야 합니다.")); out != nil {
		return out, nil
	}
	text, err := h.svc.CompleteInstall(ctx, in.Code, accountID)
	if err != nil {
		return shellError(err, awsShellRemap)
	}
	return shellLine(http.StatusOK, text), nil
}

// notNullMessage 는 @NotNull(message) 다.
func notNullMessage[T any](v *T, message string) validate.Check {
	if v == nil {
		return validate.Check(message)
	}
	return ""
}
