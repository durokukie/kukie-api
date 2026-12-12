package cluster

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"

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

// ShellHandler 는 로그인 없이 연결 코드로만 여는 /oke/install/{code} 다 (Kotlin OkeInstallController).
type ShellHandler struct {
	install *InstallService
}

// NewShellHandler 를 만든다.
func NewShellHandler(install *InstallService) *ShellHandler { return &ShellHandler{install: install} }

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
