package cluster

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/durokukie/kukie-api/internal/auth"
	"github.com/durokukie/kukie-api/internal/httpapi"
	"github.com/durokukie/kukie-api/internal/validate"
)

// InstallHandler 는 로그인한 팀 관리자가 클라우드 셸 한 줄 명령을 만들고 Oracle 계정 연결을 다루는 경로다
// (Kotlin OkeClusterController, OciClusterController).
type InstallHandler struct {
	install *InstallService
	oci     *OCIService
	authn   *auth.Authenticator
}

// NewInstallHandler 를 만든다.
func NewInstallHandler(install *InstallService, oci *OCIService, authn *auth.Authenticator) *InstallHandler {
	return &InstallHandler{install: install, oci: oci, authn: authn}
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

type issueOCIInput struct {
	Body struct {
		_      struct{} `json:"-" additionalProperties:"true"`
		TeamID string   `json:"teamId" format:"uuid"`
	}
}

type ociCodeOutput struct{ Body OCIInstallCodeResponse }

type ociConnectionsInput struct {
	TeamID string `query:"teamId" format:"uuid" required:"true"`
}

type ociConnectionsOutput struct{ Body []OCIConnectionResponse }

// OCIConnectionPath 는 {connectionId} 경로다. 다른 입력에 끼워 넣으므로 공개 타입이다.
type OCIConnectionPath struct {
	ConnectionID string `path:"connectionId" format:"uuid"`
}

type ociDisconnectOutput struct{ Body OCIDisconnectionResponse }

type okeCandidatesOutput struct{ Body []OKEClusterCandidateResponse }

// registerOKEInput 은 Kotlin RegisterOkeClusterRequest 다.
type registerOKEInput struct {
	OCIConnectionPath
	Body struct {
		_         struct{} `json:"-" additionalProperties:"true"`
		Region    string   `json:"region" doc:"연결이 구독한 리전"`
		ClusterID string   `json:"clusterId" doc:"OKE 클러스터 OCID"`
		Namespace string   `json:"namespace" doc:"기본 namespace"`
		Name      string   `json:"name" doc:"Kukie 에 보일 이름 (100자 이하)"`
	}
}

// Register 는 작업을 올린다.
func (h *InstallHandler) Register(api huma.API) {
	op := func(id, method, path, summary, description string, status int) huma.Operation {
		return huma.Operation{OperationID: id, Method: method, Path: path, Summary: summary, Description: description, Tags: []string{"cluster"},
			Security: httpapi.Authenticated, Middlewares: huma.Middlewares{h.authn.Required(api)}, DefaultStatus: status}
	}
	huma.Register(api, op("issue-oke-install-code", http.MethodPost, "/clusters/oke/install-code", "OCI Cloud Shell 한 줄 연결 명령 만들기",
		"고른 권한·기본 namespace·표시 이름(선택)을 담은 1회용 연결 코드(1시간)와 고객이 OCI Cloud Shell 에 붙여 넣을 한 줄 명령을 준다. "+
			"같은 팀에서 같은 관리자가 다시 만들면 앞 코드는 못 쓴다. 팀 관리자만.", 0), h.issueOKE)
	huma.Register(api, op("issue-oci-install-code", http.MethodPost, "/clusters/oci/install-code", "Oracle 계정 연결 명령 만들기",
		"1회용 연결 코드(1시간)와 테넌시·identity domain 관리자가 OCI Cloud Shell 에 붙여 넣을 한 줄 명령을 준다. 스크립트는 resourceName 이름으로 "+
			"서비스 사용자·그룹·IAM 정책·기밀 앱·Identity Propagation Trust 를 만든 뒤 연결을 마친다. 팀 관리자만.", 0), h.issueOCI)
	huma.Register(api, op("get-oci-connections", http.MethodGet, "/clusters/oci/connections", "팀의 Oracle 계정 연결 목록",
		"연결한 테넌시마다 홈 리전·구독 리전·범위·identity domain 주소를 준다. client secret 은 주지 않는다. 팀 관리자만.", 0), h.connections)
	huma.Register(api, op("disconnect-oci-connection", http.MethodDelete, "/clusters/oci/connections/{connectionId}", "Oracle 계정 연결 해제",
		"Kukie 쪽 연결(client secret 포함)을 지우고, 고객이 Kukie 가 만든 것을 지울 한 줄 명령(uninstallCommand)을 준다. 등록한 OKE 는 남고 "+
			"같은 테넌시를 다시 연결할 때까지 연결하면 409(OCI_CONNECTION_MISSING)다. 팀 관리자만.", 0), h.disconnect)
	huma.Register(api, op("get-oke-candidates", http.MethodGet, "/clusters/oci/connections/{connectionId}/candidates", "Oracle 계정의 OKE 후보",
		"구독한 모든 리전에서 범위 안의 ACTIVE OKE 를 찾는다. 이미 등록했으면 registeredAs 에 Kukie 이름이 있다. 팀 관리자만.", 0), h.candidates)
	huma.Register(api, op("register-oke-cluster", http.MethodPost, "/clusters/oci/connections/{connectionId}/clusters", "Oracle 계정으로 OKE 등록",
		"요청마다 OCI 세션 키로 서명한 짧은 토큰을 쓴다. 등록 전에 그 토큰으로 기본 namespace 를 읽어 본다 — 닿지 못하면 502(CLUSTER_API_UNREACHABLE), "+
			"권한이 아직 퍼지지 않았으면 409(OKE_ACCESS_PENDING). 팀 관리자만.", http.StatusCreated), h.registerOKE)
}

func (h *InstallHandler) issueOCI(ctx context.Context, in *issueOCIInput) (*ociCodeOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	teamID, err := parse(in.Body.TeamID)
	if err != nil {
		return nil, err
	}
	res, err := h.oci.IssueCode(ctx, userID, teamID)
	if err != nil {
		return nil, err
	}
	return &ociCodeOutput{Body: res}, nil
}

func (h *InstallHandler) connections(ctx context.Context, in *ociConnectionsInput) (*ociConnectionsOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	teamID, err := parse(in.TeamID)
	if err != nil {
		return nil, err
	}
	res, err := h.oci.Connections(ctx, teamID, userID)
	if err != nil {
		return nil, err
	}
	return &ociConnectionsOutput{Body: res}, nil
}

func (h *InstallHandler) disconnect(ctx context.Context, in *OCIConnectionPath) (*ociDisconnectOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	id, err := parse(in.ConnectionID)
	if err != nil {
		return nil, err
	}
	res, err := h.oci.Disconnect(ctx, id, userID)
	if err != nil {
		return nil, err
	}
	return &ociDisconnectOutput{Body: res}, nil
}

func (h *InstallHandler) candidates(ctx context.Context, in *OCIConnectionPath) (*okeCandidatesOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	id, err := parse(in.ConnectionID)
	if err != nil {
		return nil, err
	}
	res, err := h.oci.Candidates(ctx, id, userID)
	if err != nil {
		return nil, err
	}
	return &okeCandidatesOutput{Body: res}, nil
}

func (h *InstallHandler) registerOKE(ctx context.Context, in *registerOKEInput) (*clusterCreatedOutput, error) {
	userID, err := me(ctx)
	if err != nil {
		return nil, err
	}
	id, err := parse(in.ConnectionID)
	if err != nil {
		return nil, err
	}
	b := in.Body
	// Kotlin: region @NotBlank, clusterId @Size(max = 255) @Pattern, namespace @NotBlank, name @NotBlank @Size(max = 100)
	if err := validate.First(validate.NotBlank(b.Region), validate.Size(b.ClusterID, 0, 255),
		validate.Matches(b.ClusterID, okeClusterIDPattern, "OKE 클러스터 OCID 가 아닙니다."), validate.NotBlank(b.Namespace),
		validate.NotBlank(b.Name), validate.Size(b.Name, 0, 100)); err != nil {
		return nil, err
	}
	c, err := h.oci.RegisterOKE(ctx, RegisterOKEInput{UserID: userID, ConnectionID: id, Region: trim(b.Region), ClusterID: b.ClusterID,
		Namespace: trim(b.Namespace), Name: trim(b.Name)})
	if err != nil {
		return nil, err
	}
	return &clusterCreatedOutput{Status: http.StatusCreated, Body: c}, nil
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
