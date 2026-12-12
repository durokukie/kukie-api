package cluster

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"regexp"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/durokukie/kukie-api/internal/apperr"
	"github.com/durokukie/kukie-api/internal/validate"
)

// 고객의 클라우드 셸(OCI Cloud Shell)이 부르는 공개 API 의 공통 부분 (Kotlin ShellTextController).
// 셸이 읽도록 답과 오류를 JSON 이 아닌 `Kukie: <문구> (<코드>)` 한 줄 글(text/plain)로 준다.

// textPlain 은 Spring MediaType("text", "plain", UTF_8) 의 글자다.
const textPlain = "text/plain;charset=UTF-8"

// ShellOutput 은 셸이 읽는 글 응답이다. 스크립트는 Cache-Control: no-store 를 붙인다.
type ShellOutput struct {
	Status       int
	ContentType  string `header:"Content-Type"`
	CacheControl string `header:"Cache-Control"`
	Body         []byte
}

func shellText(status int, text string) *ShellOutput {
	return &ShellOutput{Status: status, ContentType: textPlain, Body: []byte(text)}
}

// shellLine 은 한 줄 글이다.
func shellLine(status int, message string) *ShellOutput { return shellText(status, message+"\n") }

// shellError 는 Kotlin handleBusinessException 이다. 도메인 오류가 아니면 그대로 돌려 Huma 가 JSON 500 으로 쓰게 한다 (Kotlin 도 전역 처리기가 JSON 으로 쓴다).
// remap 은 이 경로에서 상태나 문구를 바꿀 오류를 고른다 (Kotlin shellError).
func shellError(err error, remap func(*apperr.Error) (int, string, bool)) (*ShellOutput, error) {
	var appErr *apperr.Error
	if !errors.As(err, &appErr) {
		return nil, err
	}
	status, message := appErr.Status, appErr.Message
	if remap != nil {
		if s, m, ok := remap(appErr); ok {
			status, message = s, m
		}
	}
	return shellLine(status, "Kukie: "+message+" ("+appErr.Code+")"), nil
}

// shellBadRequest 는 검증·본문 읽기 실패다 (Kotlin handleValidationException·handleNotReadableException).
func shellBadRequest(message string) *ShellOutput {
	return shellLine(http.StatusBadRequest, "Kukie: "+message+" ("+apperr.BadRequest.Code+")")
}

// scriptOutput 은 스크립트를 준다. 줄 수 없으면(코드가 없거나 만료) 셸이 그대로 돌려 까닭을 찍고 실패하는 스크립트를 그 상태 코드로 준다.
func scriptOutput(script string, err error) (*ShellOutput, error) {
	out := &ShellOutput{Status: http.StatusOK, ContentType: textPlain, CacheControl: "no-store", Body: []byte(script)}
	if err != nil {
		var appErr *apperr.Error
		if !errors.As(err, &appErr) {
			return nil, err
		}
		out.Status, out.Body = appErr.Status, []byte(FailureScript("Kukie: "+appErr.Message+" ("+appErr.Code+")"))
	}
	return out, nil
}

// readShellJSON 은 본문을 v 로 읽는다. 읽지 못하면 Kotlin HttpMessageNotReadableException 처럼 "잘못된 요청입니다." 다.
// JSON 객체가 아니거나(null 포함) 칸의 모양이 틀리면 읽지 못한 것이다.
func readShellJSON(raw []byte, v any) *ShellOutput {
	var probe map[string]json.RawMessage
	if json.Unmarshal(raw, &probe) != nil || probe == nil || json.Unmarshal(raw, v) != nil {
		return shellBadRequest(apperr.BadRequest.Message)
	}
	return nil
}

// firstViolation 은 처음 걸린 검사 문구다 (validate.First 와 같지만 셸 글로 준다).
func firstViolation(checks ...validate.Check) *ShellOutput {
	for _, c := range checks {
		if c != "" {
			return shellBadRequest(string(c))
		}
	}
	return nil
}

// ShellHandler 는 로그인 없이 연결 코드로만 여는 /oke/install/{code}, /oci/install/{code} 와 지우기 스크립트 /oci/uninstall/{name} 이다
// (Kotlin OkeInstallController, OciInstallController, OciUninstallController).
type ShellHandler struct {
	install *InstallService
	oci     *OCIService
}

// NewShellHandler 를 만든다.
func NewShellHandler(install *InstallService, oci *OCIService) *ShellHandler {
	return &ShellHandler{install: install, oci: oci}
}

type uninstallPath struct {
	Name string `path:"name" doc:"연결 해제가 준 이름 (kukie-<12자리 hex>)"`
}

// completeOCIBody 는 Kotlin CompleteOciInstallRequest 다. clientSecret 은 응답·로그에 내지 않는다.
type completeOCIBody struct {
	TenancyID     *string   `json:"tenancyId" doc:"테넌시 OCID"`
	HomeRegion    *string   `json:"homeRegion"`
	Regions       *[]string `json:"regions" doc:"구독한 리전 (60개까지)"`
	DomainURL     *string   `json:"domainUrl" doc:"Default identity domain 주소 (https://idcs-….identity.oraclecloud.com)"`
	CompartmentID *string   `json:"compartmentId" doc:"범위. 테넌시 전체면 테넌시 OCID"`
	ServiceUserID *string   `json:"serviceUserId"`
	ClientID      *string   `json:"clientId"`
	ClientSecret  *string   `json:"clientSecret"`
	TrustID       *string   `json:"trustId"`
}

// ociNotReady 는 방금 만든 신뢰 설정·정책이 아직 퍼지지 않았을 때 503 과 함께 앞에 붙이는 문구다. 503 이면 스크립트의 curl 이 다시 부른다.
const ociNotReady = "방금 만든 설정이 아직 OCI 에 퍼지지 않았을 수 있습니다(몇십 초 걸립니다)."

// InstallCodePath 는 {code} 경로다. 다른 입력에 끼워 넣으므로 공개 타입이다 (Huma 는 끼워 넣은 비공개 타입의 칸을 읽지 않는다).
type InstallCodePath struct {
	Code string `path:"code" doc:"연결 코드"`
}

type shellCompleteInput struct {
	InstallCodePath
	RawBody []byte `contentType:"application/octet-stream" required:"false"`
}

// completeOKEBody 는 Kotlin CompleteOkeInstallRequest 다.
type completeOKEBody struct {
	Kubeconfig  *string `json:"kubeconfig" doc:"스크립트가 만든 ServiceAccount 토큰 kubeconfig (65536자 이하)"`
	ClusterName *string `json:"clusterName,omitempty" doc:"OKE 클러스터 이름 (255자 이하). 화면에서 이름을 정하지 않았으면 이 이름으로 등록한다"`
}

// Register 는 공개 경로 두 개를 올린다.
func (h *ShellHandler) Register(api huma.API) {
	huma.Register(api, huma.Operation{OperationID: "get-oke-install-script", Method: http.MethodGet, Path: "/oke/install/{code}/script",
		Summary: "OCI Cloud Shell 한 줄: 스크립트 받기 (공개)", Tags: []string{"cluster"},
		Description: "코드를 만들 때 고른 권한·namespace 와 이 코드의 공개 API 주소를 채운 bash 스크립트(text/plain). " +
			"코드가 없거나 만료됐으면 그 상태 코드와 함께 까닭을 찍고 실패하는 짧은 스크립트를 준다."}, h.okeScript)
	huma.Register(api, huma.Operation{OperationID: "complete-oke-install", Method: http.MethodPost, Path: "/oke/install/{code}/complete",
		Summary: "OCI Cloud Shell 한 줄: 등록 마치기 (공개)", Tags: []string{"cluster"},
		Description: "스크립트가 만든 ServiceAccount 토큰 kubeconfig({kubeconfig, clusterName})로 코드를 만든 팀 관리자의 이름으로 등록한다. " +
			"답과 오류는 셸이 읽을 한 줄 글(text/plain)이다."}, h.completeOKE)
	jsonRawBody(api, "/oke/install/{code}/complete", completeOKEBody{}, "CompleteOKEBody")

	huma.Register(api, huma.Operation{OperationID: "get-oci-install-script", Method: http.MethodGet, Path: "/oci/install/{code}/script",
		Summary: "OCI Cloud Shell 한 줄: Oracle 계정 연결 스크립트 받기 (공개)", Tags: []string{"cluster"},
		Description: "이 코드의 공개 API 주소, 고객 테넌시에 만들 이름, 팀 OIDC 발급자·sub, 공개 키를 얻을 곳을 채운 bash 스크립트(text/plain). " +
			"코드가 없거나 만료됐으면 그 상태 코드와 함께 까닭을 찍고 실패하는 짧은 스크립트를 준다."}, h.ociScript)
	huma.Register(api, huma.Operation{OperationID: "complete-oci-install", Method: http.MethodPost, Path: "/oci/install/{code}/complete",
		Summary: "OCI Cloud Shell 한 줄: Oracle 계정 연결 마치기 (공개)", Tags: []string{"cluster"},
		Description: "스크립트가 만든 테넌시 설정을 받아 Kukie 가 실제로 토큰을 맞바꾸고 OKE 목록을 읽어 본 뒤 저장한다. 아직 퍼지지 않아 거절되면 503 이라 " +
			"스크립트의 curl 이 다시 부른다. 한 코드로 60번까지. 답과 오류는 셸이 읽을 한 줄 글(text/plain)이다."}, h.completeOCI)
	jsonRawBody(api, "/oci/install/{code}/complete", completeOCIBody{}, "CompleteOCIBody")
	huma.Register(api, huma.Operation{OperationID: "get-oci-uninstall-script", Method: http.MethodGet, Path: "/oci/uninstall/{name}/script",
		Summary: "OCI Cloud Shell 한 줄: Oracle 계정 연결 지우기 스크립트 (공개)", Tags: []string{"cluster"},
		Description: "연결 해제가 준 이름의 신뢰 설정·기밀 앱·IAM 정책·그룹·서비스 사용자를 지우는 bash 스크립트(text/plain). 이름 꼴이 틀리면 404 와 " +
			"함께 까닭을 찍고 실패하는 짧은 스크립트를 준다."}, h.ociUninstall)
}

func (h *ShellHandler) ociScript(ctx context.Context, in *InstallCodePath) (*ShellOutput, error) {
	return scriptOutput(h.oci.Script(ctx, in.Code))
}

func (h *ShellHandler) ociUninstall(_ context.Context, in *uninstallPath) (*ShellOutput, error) {
	if !ociResourceName.MatchString(in.Name) {
		return &ShellOutput{Status: http.StatusNotFound, ContentType: textPlain, CacheControl: "no-store",
			Body: []byte(FailureScript("Kukie: Kukie 가 만든 이름이 아닙니다. Kukie 화면이 준 명령을 그대로 붙여 넣어 주세요."))}, nil
	}
	script, err := RenderOCIUninstallScript(in.Name)
	if err != nil {
		return nil, err
	}
	return &ShellOutput{Status: http.StatusOK, ContentType: textPlain, CacheControl: "no-store", Body: []byte(script)}, nil
}

func (h *ShellHandler) completeOCI(ctx context.Context, in *shellCompleteInput) (*ShellOutput, error) {
	var b completeOCIBody
	if out := readShellJSON(in.RawBody, &b); out != nil {
		return out, nil
	}
	var regions []string
	if b.Regions != nil {
		regions = *b.Regions
	}
	// Kotlin CompleteOciInstallRequest 의 칸 순서: @NotNull(message) 다음 @Pattern(message). regions 는 @NotEmpty·@Size(max = 60)
	if out := firstViolation(
		notNull(b.TenancyID, "tenancyId 가 필요합니다."), patternPtr(b.TenancyID, ociTenancyPattern, "tenancyId 가 테넌시 OCID 가 아닙니다."),
		notNull(b.HomeRegion, "homeRegion 이 필요합니다."), patternPtr(b.HomeRegion, ociRegionPattern, "homeRegion 이 OCI 리전이 아닙니다."),
		check(len(regions) == 0, "regions 가 필요합니다."), check(len(regions) > 60, "regions 가 너무 많습니다."),
		notNull(b.DomainURL, "domainUrl 이 필요합니다."), patternPtr(b.DomainURL, ociDomainPattern, "domainUrl 이 OCI identity domain 주소가 아닙니다."),
		notNull(b.CompartmentID, "compartmentId 가 필요합니다."),
		patternPtr(b.CompartmentID, ociCompartmentPattern, "compartmentId 가 테넌시나 컴파트먼트 OCID 가 아닙니다."),
		notNull(b.ServiceUserID, "serviceUserId 가 필요합니다."), patternPtr(b.ServiceUserID, ociUserPattern, "serviceUserId 가 사용자 OCID 가 아닙니다."),
		notNull(b.ClientID, "clientId 가 필요합니다."), patternPtr(b.ClientID, ociSCIMPattern, "clientId 형식이 올바르지 않습니다."),
		notNull(b.ClientSecret, "clientSecret 이 필요합니다."), patternPtr(b.ClientSecret, ociSecretPattern, "clientSecret 형식이 올바르지 않습니다."),
		notNull(b.TrustID, "trustId 가 필요합니다."), patternPtr(b.TrustID, ociSCIMPattern, "trustId 형식이 올바르지 않습니다."),
	); out != nil {
		return out, nil
	}
	settings := OCISettings{TenancyID: *b.TenancyID, HomeRegion: *b.HomeRegion, Regions: distinct(regions),
		DomainURL:     strings.TrimSuffix(strings.TrimSuffix(*b.DomainURL, "/"), ":443"),
		CompartmentID: *b.CompartmentID, ServiceUserID: *b.ServiceUserID, ClientID: *b.ClientID, TrustID: *b.TrustID, clientSecret: *b.ClientSecret}
	text, err := h.oci.Complete(ctx, in.Code, settings)
	if err != nil {
		return shellError(err, func(e *apperr.Error) (int, string, bool) {
			if e.Code == "OCI_TOKEN_EXCHANGE_FAILED" || e.Code == "OCI_ACCESS_DENIED" {
				return http.StatusServiceUnavailable, ociNotReady + " " + e.Message, true
			}
			return 0, "", false
		})
	}
	return shellLine(http.StatusOK, text), nil
}

// notNull 은 @NotNull(message) 다.
func notNull[T any](v *T, message string) validate.Check {
	if v == nil {
		return validate.Check(message)
	}
	return ""
}

// patternPtr 는 @Pattern(regexp, message) 다. null 은 보지 않는다.
func patternPtr(s *string, re *regexp.Regexp, message string) validate.Check {
	if s == nil {
		return ""
	}
	return validate.Matches(*s, re, message)
}

func check(failed bool, message string) validate.Check {
	if failed {
		return validate.Check(message)
	}
	return ""
}

// jsonRawBody 는 RawBody 로 받는 POST 의 본문을 필수에서 빼고, 설명서에는 JSON 본문 모양(body)을 적는다.
// 본문을 Huma 가 읽으면 깨진 JSON·빈 본문이 JSON 오류가 되는데 Kotlin 은 그것도 셸 글("잘못된 요청입니다.")로 답한다. 그래서 직접 읽는다.
// Huma 는 RawBody 를 늘 필수로 둔다. 작업과 처리기가 같은 RequestBody 를 가리키므로 여기서 바꾸면 둘 다 바뀐다.
func jsonRawBody(api huma.API, path string, body any, name string) {
	item := api.OpenAPI().Paths[path]
	if item == nil || item.Post == nil || item.Post.RequestBody == nil {
		return
	}
	schema := api.OpenAPI().Components.Schemas.Schema(reflect.TypeOf(body), true, name)
	item.Post.RequestBody.Required = false
	item.Post.RequestBody.Content = map[string]*huma.MediaType{"application/json": {Schema: schema}}
}

func (h *ShellHandler) okeScript(ctx context.Context, in *InstallCodePath) (*ShellOutput, error) {
	return scriptOutput(h.install.OKEScript(ctx, in.Code))
}

func (h *ShellHandler) completeOKE(ctx context.Context, in *shellCompleteInput) (*ShellOutput, error) {
	var body completeOKEBody
	if out := readShellJSON(in.RawBody, &body); out != nil {
		return out, nil
	}
	// @NotBlank @Size(max = 65536), @Size(max = 255)
	kubeconfig := ""
	if body.Kubeconfig != nil {
		kubeconfig = *body.Kubeconfig
	}
	if out := firstViolation(
		notBlankMessage(body.Kubeconfig, "kubeconfig 가 필요합니다."),
		sizeMessage(body.Kubeconfig, 65536, "kubeconfig 가 너무 큽니다."),
		sizeMessage(body.ClusterName, 255, "클러스터 이름이 너무 깁니다."),
	); out != nil {
		return out, nil
	}
	text, err := h.install.CompleteOKE(ctx, in.Code, kubeconfig, body.ClusterName)
	if err != nil {
		return shellError(err, nil)
	}
	return shellLine(http.StatusOK, text), nil
}

// notBlankMessage 는 @NotBlank(message) 다. null 도 걸린다.
func notBlankMessage(s *string, message string) validate.Check {
	if s == nil || validate.NotBlank(*s) != "" {
		return validate.Check(message)
	}
	return ""
}

// sizeMessage 는 @Size(max, message) 다. null 은 보지 않는다.
func sizeMessage(s *string, max int, message string) validate.Check {
	if validate.SizePtr(s, 0, max) != "" {
		return validate.Check(message)
	}
	return ""
}
