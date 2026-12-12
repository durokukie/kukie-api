package cluster

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/durokukie/kukie-api/internal/auth"
	"github.com/durokukie/kukie-api/internal/httpapi"
	"github.com/durokukie/kukie-api/internal/validate"
)

// InstallHandler 는 로그인한 팀 관리자가 클라우드 셸 한 줄 명령을 만드는 경로다 (Kotlin OkeClusterController).
type InstallHandler struct {
	install *InstallService
	authn   *auth.Authenticator
}

// NewInstallHandler 를 만든다.
func NewInstallHandler(install *InstallService, authn *auth.Authenticator) *InstallHandler {
	return &InstallHandler{install: install, authn: authn}
}

// issueOKEInput 은 Kotlin IssueOkeInstallCodeRequest 다. full 이면 namespaces 를 비우고, limited 면 edit 를 묶을 namespace 를 하나 이상 준다.
// 기본 namespace 를 비우면 full 은 default, limited 는 첫 namespace 다. 값 확인은 OKEInstallOptions.Problem 이 한다.
type issueOKEInput struct {
	Body struct {
		_                struct{} `json:"-" additionalProperties:"true"`
		TeamID           string   `json:"teamId" format:"uuid"`
		AccessLevel      string   `json:"accessLevel" enum:"full,limited" doc:"full: cluster-admin, limited: 고른 namespace 마다 edit"`
		Namespaces       []string `json:"namespaces,omitempty" nullable:"true" doc:"limited 일 때 edit 를 묶을 namespace (20개까지)"`
		DefaultNamespace *string  `json:"defaultNamespace,omitempty" doc:"63자 이하"`
		Name             *string  `json:"name,omitempty" doc:"Kukie 에 보일 이름 (100자 이하). 없으면 OKE 클러스터 이름"`
	}
}

type okeCodeOutput struct{ Body OKEInstallCodeResponse }

// Register 는 작업을 올린다.
func (h *InstallHandler) Register(api huma.API) {
	huma.Register(api, huma.Operation{OperationID: "issue-oke-install-code", Method: http.MethodPost, Path: "/clusters/oke/install-code",
		Summary: "OCI Cloud Shell 한 줄 연결 명령 만들기", Tags: []string{"cluster"}, Security: httpapi.Authenticated,
		Middlewares: huma.Middlewares{h.authn.Required(api)},
		Description: "고른 권한·기본 namespace·표시 이름(선택)을 담은 1회용 연결 코드(1시간)와 고객이 OCI Cloud Shell 에 붙여 넣을 한 줄 명령을 준다. " +
			"같은 팀에서 같은 관리자가 다시 만들면 앞 코드는 못 쓴다. 팀 관리자만."}, h.issueOKE)
}

func (h *InstallHandler) issueOKE(ctx context.Context, in *issueOKEInput) (*okeCodeOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	teamID, err := parse(in.Body.TeamID)
	if err != nil {
		return nil, err
	}
	// Kotlin: defaultNamespace @Size(max = 63), name @Size(max = 100, message)
	if err := validate.First(validate.SizePtr(in.Body.DefaultNamespace, 0, 63),
		sizeMessage(in.Body.Name, 100, "클러스터 이름은 100자 이하여야 합니다.")); err != nil {
		return nil, err
	}
	chosen := []string{}
	for _, ns := range in.Body.Namespaces {
		if t := ktTrim(ns); t != "" {
			chosen = append(chosen, t)
		}
	}
	o := OKEInstallOptions{AccessLevel: in.Body.AccessLevel, Namespaces: chosen}
	if d := trimToNil(in.Body.DefaultNamespace); d != nil {
		o.DefaultNamespace = *d
	} else if o.AccessLevel == AccessLimited {
		if len(chosen) > 0 {
			o.DefaultNamespace = chosen[0]
		}
	} else {
		o.DefaultNamespace = defaultNamespace
	}
	o.ClusterName = trimToNil(in.Body.Name)
	res, err := h.install.IssueOKECode(ctx, userID, teamID, o)
	if err != nil {
		return nil, err
	}
	return &okeCodeOutput{Body: res}, nil
}
