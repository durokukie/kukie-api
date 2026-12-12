package cluster

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/durokukie/kukie-api/internal/apperr"
	"github.com/durokukie/kukie-api/internal/store"
)

// GPU 노드·서빙 오류 (Kotlin ClusterErrorCode)
var (
	ErrGPUNotSupported      = apperr.New(http.StatusBadRequest, "GPU_NOT_SUPPORTED", "AWS 역할로 연결한 EKS 클러스터에서만 할 수 있는 작업입니다.")
	ErrGPUNodeControlDenied = apperr.New(http.StatusForbidden, "GPU_NODE_CONTROL_DENIED",
		"GPU 노드 수를 바꿀 권한이 없습니다. CloudFormation 스택의 AccessLevel 이 full, GpuNodeControl 이 true 이고 GpuClusterPattern 이 이 클러스터에 맞는지 확인해 주세요.")
	ErrGPUNodeGroupNotFound = apperr.New(http.StatusNotFound, "GPU_NODE_GROUP_NOT_FOUND", "이 클러스터에서 그 GPU 노드 그룹을 찾을 수 없습니다.")
	ErrNodeGroupBusy        = apperr.New(http.StatusConflict, "NODE_GROUP_BUSY", "노드 그룹이 다른 변경을 처리하고 있습니다. 잠시 뒤 다시 시도해 주세요.")
	ErrInvalidNodeCount     = apperr.New(http.StatusBadRequest, "INVALID_NODE_COUNT", "노드 수는 노드 그룹의 최소값 이상, 최대값 이하여야 합니다.")
	ErrGPUServingDenied     = apperr.New(http.StatusForbidden, "GPU_SERVING_DENIED",
		"모델을 다룰 권한이 없습니다. AWS 연결이 유지되어 있고 CloudFormation 스택의 AccessLevel 이 full 인지 확인해 주세요.")
	ErrGPUClusterAPIFailed = apperr.New(http.StatusBadGateway, "GPU_CLUSTER_API_FAILED", "AWS 나 클러스터가 요청을 처리하지 못했습니다. 잠시 뒤 다시 시도해 주세요.")
)

// NodeGroupResponse 는 Kotlin GpuNodeGroupResponse 다.
type NodeGroupResponse struct {
	Name          string   `json:"name"`
	InstanceTypes []string `json:"instanceTypes"`
	Status        string   `json:"status"`
	Desired       int32    `json:"desired"`
	Min           int32    `json:"min"`
	Max           int32    `json:"max"`
}

func nodeGroupResponse(s NodegroupState) NodeGroupResponse {
	return NodeGroupResponse(s)
}

// NodeGroupsResponse 는 Kotlin GpuNodeGroupsResponse 다. EKS 가 아니면 supported 가 false 이고 목록이 비어 있다.
type NodeGroupsResponse struct {
	Supported  bool                `json:"supported"`
	Control    bool                `json:"control"`
	NodeGroups []NodeGroupResponse `json:"nodeGroups"`
}

// PrecheckStartResponse 는 Kotlin GpuPrecheckStartResponse 다.
type PrecheckStartResponse struct {
	Name string `json:"name"`
}

// PrecheckResponse 는 Kotlin GpuPrecheckResponse 다. state 는 RUNNING, DONE, FAILED, EXPIRED, IMAGE_PULL_FAILED, UNSCHEDULABLE.
type PrecheckResponse struct {
	State  string          `json:"state"`
	Checks []PrecheckCheck `json:"checks"`
}

// PrecheckCheck 는 대상 하나의 결과다. reason 은 실패 이유(DNS, CONNECT, TIMEOUT, TLS, OTHER)이고 통과면 null 이다.
type PrecheckCheck struct {
	Target string  `json:"target"`
	Status string  `json:"status"`
	Reason *string `json:"reason"`
}

func precheckState(state string) PrecheckResponse {
	return PrecheckResponse{State: state, Checks: []PrecheckCheck{}}
}

// GPUSettings 는 Kotlin ClusterGpuProperties·WebAppProperties 중 GPU 화면이 쓰는 값이다.
type GPUSettings struct {
	PrecheckImage string
	WebAppURL     string
	// EngineImage·EngineArgs 는 서버가 만드는 ServedModel 의 엔진이다.
	EngineImage string
	EngineArgs  []string
	// ChatTimeout 은 대화 하나의 응답 전체 시간 상한, ChatHeartbeat 는 keep-alive 간격, ChatMaxStreams 는 서버 한 대의 동시 대화 수다.
	ChatTimeout    time.Duration
	ChatHeartbeat  time.Duration
	ChatMaxStreams int
}

// GPUService 는 EKS 의 GPU 노드 그룹과 사전 검사다 (Kotlin GetGpuNodeGroupsService·UpdateGpuNodeGroupService·
// StartGpuPrecheckService·GetGpuPrecheckService). AWS·쿠버네티스 API 를 부르는 동안 DB 연결을 쥐지 않는다.
type GPUService struct {
	db       *pgxpool.Pool
	cipher   *Cipher
	eks      *EKSTokens
	settings GPUSettings
	audit    GPUAuditLog
	now      func() time.Time
	// favorites 는 시작한 모델을 즐겨찾기에 남긴다 (없으면 남기지 않는다).
	favorites FavoriteRecorder
	chat      *modelChat
}

// NewGPUService 를 만든다.
func NewGPUService(db *pgxpool.Pool, cipher *Cipher, eks *EKSTokens, settings GPUSettings, logger *slog.Logger) *GPUService {
	s := &GPUService{db: db, cipher: cipher, eks: eks, settings: settings, audit: GPUAuditLog{logger: logger}, now: time.Now}
	s.chat = newModelChat(s, logger)
	return s
}

// WithFavorites 는 시작한 모델을 남길 곳을 정한다 (modelcatalog 가 cluster 를 가져다 쓰므로 거꾸로 넣는다).
func (s *GPUService) WithFavorites(f FavoriteRecorder) *GPUService {
	s.favorites = f
	return s
}

// WithLogger 는 감사 로그를 남길 로거를 바꾼다 (시험용).
func (s *GPUService) WithLogger(logger *slog.Logger) *GPUService {
	s.audit = GPUAuditLog{logger: logger}
	s.chat.logger = logger
	return s
}

// gpuAccess 는 클러스터를 등록한 연결의 GPU 값이다 (Kotlin GpuAccess).
type gpuAccess struct {
	cred eksCredential
	// control 은 노드 수를 바꿀 수 있는지다. 고객 역할의 AWS 권한이 따로 필요해 스택의 GpuNodeControl·GpuClusterPattern 까지 본다.
	control bool
	// serving 은 모델을 시작·중지할 수 있는지다. 쿠버네티스 API 만 쓰므로 AccessLevel 이 full 이면 된다.
	serving bool
}

// accessOf 는 Kotlin EksGpuAccess.of 다. 해제했거나 다른 계정으로 바뀐 연결이면 어떤 쓰기도 허용하지 않는다.
func (s *GPUService) accessOf(ctx context.Context, c store.TblCluster) (gpuAccess, error) {
	if c.Provider != "EKS" {
		return gpuAccess{}, ErrGPUNotSupported
	}
	stored, err := s.cipher.Decrypt(c.Credential)
	if err != nil {
		return gpuAccess{}, err
	}
	cred, err := eksCredentialOf(stored)
	if err != nil {
		return gpuAccess{}, err
	}
	conn, err := store.New(s.db).GetAwsConnectionByExternalID(ctx, cred.target.externalID)
	if errors.Is(err, pgx.ErrNoRows) {
		return gpuAccess{cred: cred}, nil
	}
	if err != nil {
		return gpuAccess{}, err
	}
	if conn.TeamID != c.TeamID || conn.AccountID == nil || *conn.AccountID != cred.target.accountID {
		return gpuAccess{cred: cred}, nil
	}
	full := conn.AccessLevel == AccessFull
	control := full && conn.GpuNodeControl && conn.GpuClusterPattern != nil && gpuPatternMatches(*conn.GpuClusterPattern, cred.clusterName)
	return gpuAccess{cred: cred, control: control, serving: full}, nil
}

// endpointOf 는 Kotlin EksGpuAccess.endpointOf 다. CA 가 아직 없으면 EKS_CLUSTER_NOT_READY.
func endpointOf(c store.TblCluster) (EKSEndpoint, error) {
	if c.CaData == nil {
		return EKSEndpoint{}, ErrEKSClusterNotReady
	}
	return EKSEndpoint{Endpoint: c.ApiServer, CAData: *c.CaData}, nil
}

// NodeGroups 는 GPU 노드 그룹만 준다. EKS 가 아니면 supported 가 false 다.
func (s *GPUService) NodeGroups(ctx context.Context, clusterID, userID uuid.UUID) (NodeGroupsResponse, error) {
	c, err := Readable(ctx, store.New(s.db), clusterID, userID)
	if err != nil {
		return NodeGroupsResponse{}, err
	}
	if c.Provider != "EKS" {
		return NodeGroupsResponse{NodeGroups: []NodeGroupResponse{}}, nil
	}
	access, err := s.accessOf(ctx, c)
	if err != nil {
		return NodeGroupsResponse{}, err
	}
	states, err := s.eks.ListNodegroupStates(ctx, access.cred)
	if err != nil {
		return NodeGroupsResponse{}, err
	}
	out := NodeGroupsResponse{Supported: true, Control: access.control, NodeGroups: []NodeGroupResponse{}}
	for _, st := range states {
		if st.GPU() {
			out.NodeGroups = append(out.NodeGroups, nodeGroupResponse(st))
		}
	}
	return out, nil
}

var nodeGroupName = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z_-]{0,62}$`)

// UpdateNodeGroup 은 GPU 노드 그룹의 desired 만 바꾼다. 이미 그 값이면 AWS 에 바꾸라고 하지 않는다.
func (s *GPUService) UpdateNodeGroup(ctx context.Context, clusterID, userID uuid.UUID, name string, desired int32) (NodeGroupResponse, error) {
	c, err := Writable(ctx, store.New(s.db), clusterID, userID)
	if err != nil {
		return NodeGroupResponse{}, err
	}
	access, err := s.accessOf(ctx, c)
	if err != nil {
		return NodeGroupResponse{}, err
	}
	if !nodeGroupName.MatchString(name) {
		return NodeGroupResponse{}, ErrGPUNodeGroupNotFound
	}
	var out NodeGroupResponse
	action := "scale-node-group name=" + name + " desired=" + strconv.Itoa(int(desired))
	err = s.audit.Record(ctx, userID, clusterID, action, func() error {
		if !access.control {
			return ErrGPUNodeControlDenied
		}
		current, err := s.eks.DescribeNodegroupState(ctx, access.cred, name)
		if errors.Is(err, ErrEKSAccessDenied) {
			return ErrGPUNodeControlDenied
		}
		if err != nil {
			return err
		}
		if current == nil || !current.GPU() {
			return ErrGPUNodeGroupNotFound
		}
		if desired < current.Min || desired > current.Max {
			return ErrInvalidNodeCount
		}
		if desired == current.Desired {
			out = nodeGroupResponse(*current)
			return nil
		}
		if err := s.eks.UpdateNodegroupDesired(ctx, access.cred, *current, desired); err != nil {
			return err
		}
		next := *current
		next.Desired, next.Status = desired, nodegroupUpdating
		out = nodeGroupResponse(next)
		return nil
	})
	return out, err
}

// 사전 검사 Job (Kotlin GpuPrecheckServices·AwsEksAccessGateway)
const (
	precheckJobPrefix      = "kukie-gpu-precheck-"
	precheckDeadlineSecond = 120
	precheckTTLSeconds     = 600
	precheckRunAsUser      = 100
)

var (
	precheckJobName    = regexp.MustCompile(`^` + precheckJobPrefix + `[0-9]{1,12}$`)
	precheckTargets    = []string{"gateway", "huggingface", "registry"}
	imagePullReasons   = map[string]bool{"ErrImagePull": true, "ImagePullBackOff": true, "InvalidImageName": true}
	errPrecheckExpired = errors.New("사전 검사 Job 이 없습니다")
)

// StartPrecheck 는 애드온을 깔기 전에 고객 클러스터 안에서 바깥으로 나갈 수 있는지 보는 임시 Job 을 띄운다. 사용자가 눌렀을 때만 부른다.
func (s *GPUService) StartPrecheck(ctx context.Context, clusterID, userID uuid.UUID) (PrecheckStartResponse, error) {
	c, err := Writable(ctx, store.New(s.db), clusterID, userID)
	if err != nil {
		return PrecheckStartResponse{}, err
	}
	access, err := s.accessOf(ctx, c)
	if err != nil {
		return PrecheckStartResponse{}, err
	}
	namespace := c.DefaultNamespace
	name := precheckJobPrefix + strconv.FormatInt(s.now().Unix(), 10)
	err = s.audit.Record(ctx, userID, clusterID, "precheck-start namespace="+namespace+" name="+name, func() error {
		if !access.serving {
			return ErrGPUServingDenied
		}
		endpoint, err := endpointOf(c)
		if err != nil {
			return err
		}
		body, err := json.Marshal(precheckJobBody(namespace, name, s.settings.PrecheckImage, s.precheckScript()))
		if err != nil {
			return err
		}
		res, err := s.eks.Kube(ctx, access.cred, endpoint, http.MethodPost, "/apis/batch/v1/namespaces/"+namespace+"/jobs", body)
		if err != nil {
			return err
		}
		// 같은 이름이 이미 있으면(같은 초에 두 번 눌렀다) 그대로 둔다
		if res.Status == http.StatusConflict {
			return nil
		}
		return s.eks.requireServingSuccess(ctx, res.Status, ErrGPUClusterAPIFailed)
	})
	if err != nil {
		return PrecheckStartResponse{}, err
	}
	return PrecheckStartResponse{Name: name}, nil
}

// precheckScript 는 대상마다 curl 종료 코드만 남긴다. HTTP 응답이 오면 401·404 여도 그 경로가 열린 것이라 0 이다.
func (s *GPUService) precheckScript() string {
	gateway := strings.TrimRight(s.settings.WebAppURL, "/") + "/connector/v1/connect"
	return strings.Join([]string{
		`check() { curl -sS -o /dev/null --connect-timeout 5 --max-time 15 "$1" 2>/dev/null; echo $?; }`,
		`g=$(check '` + gateway + `')`,
		`h=$(check 'https://huggingface.co/api/models?limit=1')`,
		`r=$(check 'https://ghcr.io/v2/')`,
		`printf '{"gateway":%s,"huggingface":%s,"registry":%s}' "$g" "$h" "$r" > /dev/termination-log`,
	}, "\n")
}

// precheckJobBody 는 고객 클러스터에 잠깐 띄우는 네트워크 검사 Job 이다. script 는 서버가 정한 값만 담는다.
func precheckJobBody(namespace, name, image, script string) map[string]any {
	return map[string]any{
		"apiVersion": "batch/v1",
		"kind":       "Job",
		"metadata": map[string]any{
			"name": name, "namespace": namespace,
			"labels": map[string]any{"app.kubernetes.io/name": "kukie-gpu-precheck", "app.kubernetes.io/managed-by": "kukie"},
		},
		"spec": map[string]any{
			"backoffLimit":            0,
			"activeDeadlineSeconds":   precheckDeadlineSecond,
			"ttlSecondsAfterFinished": precheckTTLSeconds,
			"template": map[string]any{
				"metadata": map[string]any{"labels": map[string]any{"app.kubernetes.io/name": "kukie-gpu-precheck"}},
				"spec": map[string]any{
					"restartPolicy":                "Never",
					"automountServiceAccountToken": false,
					"securityContext": map[string]any{
						"runAsNonRoot": true, "runAsUser": precheckRunAsUser, "seccompProfile": map[string]any{"type": "RuntimeDefault"},
					},
					"containers": []any{map[string]any{
						"name":    "precheck",
						"image":   image,
						"command": []any{"/bin/sh", "-c", script},
						"securityContext": map[string]any{
							"allowPrivilegeEscalation": false, "readOnlyRootFilesystem": true,
							"capabilities": map[string]any{"drop": []any{"ALL"}},
						},
						"resources": map[string]any{
							"requests": map[string]any{"cpu": "10m", "memory": "16Mi"},
							"limits":   map[string]any{"memory": "64Mi"},
						},
					}},
				},
			},
		},
	}
}

// Precheck 는 사전 검사 Pod 의 상태를 화면이 쓸 상태로 바꾼다. 이름이 형식에 안 맞으면 쿠버네티스를 부르지 않고 EXPIRED 다.
func (s *GPUService) Precheck(ctx context.Context, clusterID, userID uuid.UUID, name string) (PrecheckResponse, error) {
	c, err := Writable(ctx, store.New(s.db), clusterID, userID)
	if err != nil {
		return PrecheckResponse{}, err
	}
	access, err := s.accessOf(ctx, c)
	if err != nil {
		return PrecheckResponse{}, err
	}
	if !access.serving {
		return PrecheckResponse{}, ErrGPUServingDenied
	}
	// 이름이 쿠버네티스 API 주소에 그대로 들어간다
	if !precheckJobName.MatchString(name) {
		return precheckState("EXPIRED"), nil
	}
	endpoint, err := endpointOf(c)
	if err != nil {
		return PrecheckResponse{}, err
	}
	pod, err := s.precheckPod(ctx, access.cred, endpoint, c.DefaultNamespace, name)
	if errors.Is(err, errPrecheckExpired) {
		return precheckState("EXPIRED"), nil
	}
	if err != nil {
		return PrecheckResponse{}, err
	}
	switch {
	case pod.phase == "Succeeded":
		return parsePrecheck(pod.terminationMessage), nil
	case pod.phase == "Failed":
		return precheckState("FAILED"), nil
	case imagePullReasons[pod.waitingReason]:
		return precheckState("IMAGE_PULL_FAILED"), nil
	case pod.unschedulable:
		return precheckState("UNSCHEDULABLE"), nil
	}
	return precheckState("RUNNING"), nil
}

// precheckPodState 는 Kotlin PrecheckPodState 다. terminationMessage 는 고객 클러스터에서 온 값이라 그대로 믿지 않는다.
type precheckPodState struct {
	phase, waitingReason string
	unschedulable        bool
	terminationMessage   *string
}

type kubeCondition struct {
	Type   *string `json:"type"`
	Status *string `json:"status"`
	Reason *string `json:"reason"`
}

// precheckPod 는 사전 검사 Job 의 Pod 상태를 읽는다. Job 까지 없으면(시간이 지나 지워졌다) errPrecheckExpired (Kotlin getPrecheckPod).
func (s *GPUService) precheckPod(ctx context.Context, cred eksCredential, endpoint EKSEndpoint, namespace, job string) (precheckPodState, error) {
	res, err := s.eks.Kube(ctx, cred, endpoint, http.MethodGet,
		"/api/v1/namespaces/"+namespace+"/pods?labelSelector=batch.kubernetes.io%2Fjob-name%3D"+job, nil)
	if err != nil {
		return precheckPodState{}, err
	}
	if err := s.eks.requireServingSuccess(ctx, res.Status, ErrGPUClusterAPIFailed); err != nil {
		return precheckPodState{}, err
	}
	var pods struct {
		Items []json.RawMessage `json:"items"`
	}
	if json.Unmarshal(res.Body, &pods) != nil {
		return precheckPodState{}, ErrGPUClusterAPIFailed
	}
	var pod struct {
		Status *struct {
			Phase             *string         `json:"phase"`
			Conditions        []kubeCondition `json:"conditions"`
			ContainerStatuses []struct {
				State struct {
					Waiting struct {
						Reason *string `json:"reason"`
					} `json:"waiting"`
					Terminated struct {
						Message *string `json:"message"`
					} `json:"terminated"`
				} `json:"state"`
			} `json:"containerStatuses"`
		} `json:"status"`
	}
	if len(pods.Items) == 0 || !isObject(pods.Items[0]) {
		return s.precheckJobWithoutPod(ctx, cred, endpoint, namespace, job)
	}
	// 칸의 모양이 다르면 Kotlin textOrNull 처럼 없는 값으로 본다
	_ = json.Unmarshal(pods.Items[0], &pod)
	out := precheckPodState{}
	st := pod.Status
	if st == nil {
		return out, nil
	}
	out.phase = deref(st.Phase)
	if len(st.ContainerStatuses) > 0 {
		out.waitingReason = deref(st.ContainerStatuses[0].State.Waiting.Reason)
		out.terminationMessage = st.ContainerStatuses[0].State.Terminated.Message
	}
	for _, c := range st.Conditions {
		if deref(c.Reason) == "Unschedulable" {
			out.unschedulable = true
		}
	}
	return out, nil
}

// precheckJobWithoutPod 는 Pod 가 없을 때 Job 으로 구분한다. 막 만들어 Pod 가 아직 없으면 도는 중, 시간 상한에 걸렸으면 실패,
// Job 도 없으면 지워진 것이다.
func (s *GPUService) precheckJobWithoutPod(ctx context.Context, cred eksCredential, endpoint EKSEndpoint, namespace, job string) (precheckPodState, error) {
	res, err := s.eks.Kube(ctx, cred, endpoint, http.MethodGet, "/apis/batch/v1/namespaces/"+namespace+"/jobs/"+job, nil)
	if err != nil {
		return precheckPodState{}, err
	}
	if res.Status == http.StatusNotFound {
		return precheckPodState{}, errPrecheckExpired
	}
	if err := s.eks.requireServingSuccess(ctx, res.Status, ErrGPUClusterAPIFailed); err != nil {
		return precheckPodState{}, err
	}
	var j struct {
		Status struct {
			Conditions []kubeCondition `json:"conditions"`
		} `json:"status"`
	}
	if json.Unmarshal(res.Body, &j) != nil {
		return precheckPodState{}, ErrGPUClusterAPIFailed
	}
	finished := func(kind string) bool {
		for _, c := range j.Status.Conditions {
			if deref(c.Type) == kind && deref(c.Status) == "True" {
				return true
			}
		}
		return false
	}
	// 끝났는데 Pod 만 먼저 지워졌으면 결과를 읽을 곳이 없다. 지워진 것과 같다
	if finished("Complete") {
		return precheckPodState{}, errPrecheckExpired
	}
	if finished("Failed") {
		return precheckPodState{phase: "Failed"}, nil
	}
	return precheckPodState{phase: "Pending"}, nil
}

// parsePrecheck 는 고객 클러스터의 Pod 가 쓴 값을 읽는다. 정해진 대상의 정수만 읽고 글자는 화면으로 넘기지 않는다.
func parsePrecheck(message *string) PrecheckResponse {
	if message == nil {
		return precheckState("FAILED")
	}
	var root map[string]json.RawMessage
	if json.Unmarshal([]byte(*message), &root) != nil {
		return precheckState("FAILED")
	}
	out := PrecheckResponse{State: "DONE", Checks: []PrecheckCheck{}}
	for _, target := range precheckTargets {
		code, ok := jsonInt(root[target])
		if !ok {
			return precheckState("FAILED")
		}
		check := PrecheckCheck{Target: target, Status: "PASS", Reason: curlReason(code)}
		if code != 0 {
			check.Status = "FAIL"
		}
		out.Checks = append(out.Checks, check)
	}
	return out
}

// jsonInt 는 Jackson isInt 다: 소수점·지수 없는 정수이고 32비트에 들어가야 한다.
func jsonInt(raw json.RawMessage) (int, bool) {
	s := strings.TrimSpace(string(raw))
	if s == "" || strings.ContainsAny(s, ".eE") {
		return 0, false
	}
	n, err := strconv.ParseInt(s, 10, 32)
	return int(n), err == nil
}

// curlReason 은 curl 종료 코드의 실패 이유다. https://curl.se/libcurl/c/libcurl-errors.html
func curlReason(code int) *string {
	reason := "OTHER"
	switch code {
	case 0:
		return nil
	case 5, 6:
		reason = "DNS"
	case 7:
		reason = "CONNECT"
	case 28:
		reason = "TIMEOUT"
	case 35, 51, 58, 60, 77:
		reason = "TLS"
	}
	return &reason
}

func isObject(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	return strings.HasPrefix(s, "{")
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
