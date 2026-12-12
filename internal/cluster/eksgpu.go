package cluster

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/eks"
	ekstypes "github.com/aws/aws-sdk-go-v2/service/eks/types"

	"github.com/durokukie/kukie-api/internal/apperr"
)

// NodegroupState 는 관리형 노드 그룹 하나의 상태다 (Kotlin EksNodegroupState).
type NodegroupState struct {
	Name          string
	InstanceTypes []string
	Status        string
	Desired       int32
	Min           int32
	Max           int32
}

// nodegroupUpdating 은 desired 를 바꾼 직후의 상태다.
const nodegroupUpdating = "UPDATING"

var gpuInstanceType = regexp.MustCompile(`^(g|p)\d`)

// GPU 는 g·p 뒤에 숫자가 오는 인스턴스가 하나라도 있는지다.
func (n NodegroupState) GPU() bool {
	return slices.ContainsFunc(n.InstanceTypes, gpuInstanceType.MatchString)
}

// 쿠버네티스 API 를 부르는 시간 (Kotlin PROBE_TIMEOUT·KUBERNETES_WRITE_TIMEOUT)
const (
	kubeConnectTimeout = 3 * time.Second
	kubeRequestTimeout = 10 * time.Second
)

// gpuCall 은 GPU API 에서 따로 처리하지 않은 AWS·네트워크 오류를 500 대신 GPU_CLUSTER_API_FAILED 로 알린다 (Kotlin gpuCall).
// 메시지는 남기지 않는다.
func (e *EKSTokens) gpuCall(ctx context.Context, err error) error {
	var appErr *apperr.Error
	if err == nil || errors.As(err, &appErr) || errors.Is(err, context.Canceled) {
		return err
	}
	e.logWarn(ctx, "GPU 요청에서 AWS 를 부르지 못했습니다", "reason", reasonOf(err))
	return ErrGPUClusterAPIFailed
}

func (e *EKSTokens) nodegroupClient(creds aws.Credentials, region string) *eks.Client {
	return eks.New(eks.Options{Region: region, Credentials: aws.NewCredentialsCache(staticCredentials(creds)), HTTPClient: e.awsHTTP}, e.eksOpts...)
}

func stateOf(name string, ng *ekstypes.Nodegroup) NodegroupState {
	s := NodegroupState{Name: name, InstanceTypes: append([]string{}, ng.InstanceTypes...), Status: string(ng.Status)}
	if sc := ng.ScalingConfig; sc != nil {
		s.Desired, s.Min, s.Max = aws.ToInt32(sc.DesiredSize), aws.ToInt32(sc.MinSize), aws.ToInt32(sc.MaxSize)
	}
	return s
}

// ListNodegroupStates 는 관리형 노드 그룹 전부다. 읽기 권한(템플릿 v3)이 없으면 EKS_ACCESS_DENIED (Kotlin listNodegroupStates).
func (e *EKSTokens) ListNodegroupStates(ctx context.Context, cred eksCredential) ([]NodegroupState, error) {
	var out []NodegroupState
	err := e.withSession(ctx, cred.target, func(creds aws.Credentials) error {
		out = nil
		client := e.nodegroupClient(creds, cred.region)
		pages := eks.NewListNodegroupsPaginator(client, &eks.ListNodegroupsInput{ClusterName: aws.String(cred.clusterName)})
		for pages.HasMorePages() {
			page, err := pages.NextPage(ctx)
			if err != nil {
				return translateEKS(err)
			}
			for _, name := range page.Nodegroups {
				res, err := client.DescribeNodegroup(ctx, &eks.DescribeNodegroupInput{ClusterName: aws.String(cred.clusterName), NodegroupName: aws.String(name)})
				// 목록과 상세 조회 사이에 지워진 노드 그룹은 건너뛴다
				if isAPIError(err, "ResourceNotFoundException") {
					continue
				}
				if err != nil {
					return translateEKS(err)
				}
				out = append(out, stateOf(name, res.Nodegroup))
			}
		}
		return nil
	})
	sort.SliceStable(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, e.gpuCall(ctx, err)
}

// DescribeNodegroupState 는 노드 그룹 하나다. 없으면 nil (Kotlin describeNodegroupState).
func (e *EKSTokens) DescribeNodegroupState(ctx context.Context, cred eksCredential, name string) (*NodegroupState, error) {
	var out *NodegroupState
	err := e.withSession(ctx, cred.target, func(creds aws.Credentials) error {
		res, err := e.nodegroupClient(creds, cred.region).DescribeNodegroup(ctx,
			&eks.DescribeNodegroupInput{ClusterName: aws.String(cred.clusterName), NodegroupName: aws.String(name)})
		if isAPIError(err, "ResourceNotFoundException") {
			out = nil
			return nil
		}
		if err != nil {
			return translateEKS(err)
		}
		s := stateOf(name, res.Nodegroup)
		out = &s
		return nil
	})
	return out, e.gpuCall(ctx, err)
}

// UpdateNodegroupDesired 는 desired 를 바꾼다. min·max 는 current 의 값을 그대로 함께 보내 바꾸지 않는다 (Kotlin updateNodegroupDesired).
func (e *EKSTokens) UpdateNodegroupDesired(ctx context.Context, cred eksCredential, current NodegroupState, desired int32) error {
	err := e.withSession(ctx, cred.target, func(creds aws.Credentials) error {
		_, err := e.nodegroupClient(creds, cred.region).UpdateNodegroupConfig(ctx, &eks.UpdateNodegroupConfigInput{
			ClusterName: aws.String(cred.clusterName), NodegroupName: aws.String(current.Name),
			ScalingConfig: &ekstypes.NodegroupScalingConfig{MinSize: aws.Int32(current.Min), MaxSize: aws.Int32(current.Max), DesiredSize: aws.Int32(desired)},
		})
		switch {
		case isAPIError(err, "AccessDeniedException"):
			return ErrGPUNodeControlDenied
		// 다른 변경이 진행 중이거나, 노드 그룹이 지금 상태에서 받을 수 없는 요청이다(만드는 중·지우는 중 등)
		case isAPIError(err, "ResourceInUseException"), isAPIError(err, "InvalidRequestException"):
			return ErrNodeGroupBusy
		// 읽은 뒤 min·max 가 바뀌었다
		case isAPIError(err, "InvalidParameterException"):
			return ErrInvalidNodeCount
		case isAPIError(err, "ResourceNotFoundException"):
			return ErrGPUNodeGroupNotFound
		}
		return err
	})
	return e.gpuCall(ctx, err)
}

// KubeResponse 는 고객 쿠버네티스 API 의 답이다. 본문은 로그에 넣지 않는다.
type KubeResponse struct {
	Status int
	Body   []byte
}

// Kube 는 EKS 토큰을 담아 고객 쿠버네티스 API 를 부른다 (Kotlin sendToKubernetes). CA 를 읽지 못했거나 닿지 못하면
// GPU_CLUSTER_API_FAILED, 역할을 맡지 못하면 그 오류다. 리다이렉트는 따라가지 않는다.
func (e *EKSTokens) Kube(ctx context.Context, cred eksCredential, endpoint EKSEndpoint, method, path string, body []byte) (KubeResponse, error) {
	return e.kube(ctx, cred, endpoint, method, path, body, "application/json")
}

func (e *EKSTokens) kube(ctx context.Context, cred eksCredential, endpoint EKSEndpoint, method, path string, body []byte, contentType string) (KubeResponse, error) {
	pool, ok := trusting(endpoint.CAData)
	if !ok {
		return KubeResponse{}, ErrGPUClusterAPIFailed
	}
	creds, err := e.assume(ctx, cred.target)
	if err != nil {
		return KubeResponse{}, e.gpuCall(ctx, err)
	}
	token, err := signEKSToken(ctx, creds, cred.region, cred.clusterName, e.now())
	if err != nil {
		return KubeResponse{}, e.gpuCall(ctx, err)
	}
	client := &http.Client{Timeout: kubeRequestTimeout,
		Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
			DialContext: (&net.Dialer{Timeout: kubeConnectTimeout}).DialContext},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint.Endpoint+path, reader)
	if err != nil {
		return KubeResponse{}, e.kubeFailed(ctx, cred, err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", contentType)
	}
	res, err := client.Do(req)
	if err != nil {
		return KubeResponse{}, e.kubeFailed(ctx, cred, err)
	}
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(res.Body, kubeMaxBody))
	if err != nil {
		return KubeResponse{}, e.kubeFailed(ctx, cred, err)
	}
	return KubeResponse{Status: res.StatusCode, Body: raw}, nil
}

// kubeMaxBody 는 읽을 답의 상한이다 (Job·Pod 목록 한 건이면 충분하다).
const kubeMaxBody = 4 << 20

func (e *EKSTokens) kubeFailed(ctx context.Context, cred eksCredential, err error) error {
	e.logWarn(ctx, "쿠버네티스 API 를 부르지 못했습니다", "cluster", cred.clusterName, "reason", reasonOf(err))
	return ErrGPUClusterAPIFailed
}

// requireServingSuccess 는 Kotlin requireServingSuccess 다: 2xx 는 통과, 401·403 은 GPU_SERVING_DENIED, 404 는 onNotFound.
func (e *EKSTokens) requireServingSuccess(ctx context.Context, status int, onNotFound error) error {
	switch {
	case status >= 200 && status <= 299:
		return nil
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return ErrGPUServingDenied
	case status == http.StatusNotFound:
		return onNotFound
	}
	e.logWarn(ctx, "쿠버네티스 API 가 요청을 처리하지 못했습니다", "status", status)
	return ErrGPUClusterAPIFailed
}
