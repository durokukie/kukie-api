package cluster

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/eks"
	ekstypes "github.com/aws/aws-sdk-go-v2/service/eks/types"

	"github.com/durokukie/kukie-api/internal/apperr"
)

// 고객 EKS 의 access entry 를 다루는 값 (Kotlin AwsEksAccessGateway 의 companion)
const (
	standardEntry         = "STANDARD"
	editPolicyARN         = "arn:aws:eks::aws:cluster-access-policy/AmazonEKSEditPolicy"
	clusterAdminPolicyARN = "arn:aws:eks::aws:cluster-access-policy/AmazonEKSClusterAdminPolicy"
	// gpuReadGroup 은 템플릿 v4 에서 고객이 GPU 읽기를 켰으면 entry 에 다는 쿠버네티스 그룹이다
	gpuReadGroup = "kukie-gpu-reader"
	// 막 붙인 access policy 가 퍼지기를 잠깐만 기다린다. 더 걸리면 앱이 등록을 다시 부른다
	grantAttempts = 3
	// 퍼지는 중인 새 entry 를 옛 entry 로 오해해 지우면 전파가 처음부터 다시 시작되므로 넉넉히 둔다
	entrySettleTime   = 5 * time.Minute
	associateAttempts = 4
	// 연결마다 부르는 확인이라 응답하지 않는 API 서버가 오래 붙잡지 않게 짧게 둔다
	probeTimeout = 3 * time.Second
)

// WithDelays 는 권한이 퍼지기를 기다리는 간격을 바꾼다 (시험용). 기본은 namespace 확인 2초, 정책 바꾸기 3초다.
func (e *EKSTokens) WithDelays(grant, associate time.Duration) *EKSTokens {
	e.grantDelay, e.associateDelay = grant, associate
	return e
}

func (e *EKSTokens) eksClient(creds aws.Credentials, region string) *eks.Client {
	return eks.New(eks.Options{Region: region, Credentials: aws.NewCredentialsCache(staticCredentials(creds)), HTTPClient: e.awsHTTP}, e.eksOpts...)
}

func (e *EKSTokens) forget(t awsTarget) {
	e.mu.Lock()
	delete(e.sessions, t)
	e.mu.Unlock()
}

func roleARNOf(t awsTarget) string {
	return "arn:aws:iam::" + t.accountID + ":role/" + eksRoleNamePrefix + t.externalID
}

// Verify 는 역할을 맡을 수 있는지만 본다. 역할을 다시 만들었을 수 있어 캐시된 세션을 버리고 새로 맡은 세션으로 바꿔 둔다.
func (e *EKSTokens) Verify(ctx context.Context, t awsTarget) error {
	e.forget(t)
	_, err := e.assume(ctx, t)
	return err
}

// RoleExists 는 역할이 아직 있는지 캐시를 거치지 않고 실제로 맡아 본다. 캐시된 세션도 버리고 새로 얻은 세션은 담지 않는다.
// 맡으면 true, 거부되면 false — 우리 ExternalId 로 거부되면 역할이 지워진 것이다. 그 밖의 오류는 그대로 준다.
func (e *EKSTokens) RoleExists(ctx context.Context, t awsTarget) (bool, error) {
	e.forget(t)
	_, err := e.request(ctx, t)
	if errors.Is(err, ErrAWSRoleNotAssumable) {
		return false, nil
	}
	return err == nil, err
}

// ListClusters 는 리전마다 EKS 클러스터 이름을 받고 하나씩 상태·버전을 읽는다.
func (e *EKSTokens) ListClusters(ctx context.Context, t awsTarget, regions []string) ([]EKSCandidate, error) {
	var out []EKSCandidate
	err := e.withSession(ctx, t, func(creds aws.Credentials) error {
		out = []EKSCandidate{}
		for _, region := range regions {
			client := e.eksClient(creds, region)
			pages := eks.NewListClustersPaginator(client, &eks.ListClustersInput{})
			for pages.HasMorePages() {
				page, err := pages.NextPage(ctx)
				if err != nil {
					return translateEKS(err)
				}
				for _, name := range page.Clusters {
					res, err := client.DescribeCluster(ctx, &eks.DescribeClusterInput{Name: aws.String(name)})
					if err != nil {
						return translateEKS(err)
					}
					out = append(out, EKSCandidate{Name: name, Region: region, Status: string(res.Cluster.Status), Version: res.Cluster.Version})
				}
			}
		}
		return nil
	})
	return out, err
}

// DescribeEndpoint 는 Kotlin describeCluster 다. 인증 모드가 CONFIG_MAP 이면 access entry 를 쓸 수 없고, 주소·CA 가 없으면 아직 준비 중이다.
func (e *EKSTokens) DescribeEndpoint(ctx context.Context, t awsTarget, region, clusterName string) (EKSEndpoint, error) {
	var cluster *ekstypes.Cluster
	err := e.withSession(ctx, t, func(creds aws.Credentials) error {
		res, err := e.eksClient(creds, region).DescribeCluster(ctx, &eks.DescribeClusterInput{Name: aws.String(clusterName)})
		if err != nil {
			return translateEKS(err)
		}
		cluster = res.Cluster
		return nil
	})
	if err != nil {
		return EKSEndpoint{}, err
	}
	if cluster.AccessConfig != nil && cluster.AccessConfig.AuthenticationMode == ekstypes.AuthenticationModeConfigMap {
		return EKSEndpoint{}, ErrEKSAccessEntryDisabled
	}
	endpoint, ca := aws.ToString(cluster.Endpoint), ""
	if cluster.CertificateAuthority != nil {
		ca = aws.ToString(cluster.CertificateAuthority.Data)
	}
	if isBlank(endpoint) || isBlank(ca) {
		return EKSEndpoint{}, ErrEKSClusterNotReady
	}
	return EKSEndpoint{Endpoint: strings.TrimRight(endpoint, "/"), CAData: ca}, nil
}

// RegisterSelf 는 역할 자신을 access entry 로 넣고 레벨의 정책을 붙인다 — full 이면 클러스터 관리자(클러스터 전체),
// limited 면 그 namespace 에 Edit. 이미 있으면 그대로 둔다. 정책이 거부되면 이번 호출이 만든 entry 는 지우고 거부를 준다.
func (e *EKSTokens) RegisterSelf(ctx context.Context, t awsTarget, region, clusterName, namespace, level string) error {
	principal := roleARNOf(t)
	return e.withSession(ctx, t, func(creds aws.Credentials) error {
		return translateEKS(e.registerSelfOn(ctx, e.eksClient(creds, region), clusterName, principal, namespace, level))
	})
}

func (e *EKSTokens) registerSelfOn(ctx context.Context, client *eks.Client, clusterName, principal, namespace, level string) error {
	created, err := createSelfEntry(ctx, client, clusterName, principal)
	if err != nil {
		return err
	}
	err = func() error {
		current, err := associatedPolicies(ctx, client, clusterName, principal)
		if err != nil {
			return err
		}
		if level == AccessFull {
			if !slices.ContainsFunc(current, func(p ekstypes.AssociatedAccessPolicy) bool {
				return aws.ToString(p.PolicyArn) == clusterAdminPolicyARN && p.AccessScope != nil && p.AccessScope.Type == ekstypes.AccessScopeTypeCluster
			}) {
				return associate(ctx, client, clusterName, principal, AccessFull, nil)
			}
			return nil
		}
		var scope *ekstypes.AccessScope
		if i := slices.IndexFunc(current, func(p ekstypes.AssociatedAccessPolicy) bool { return aws.ToString(p.PolicyArn) == editPolicyARN }); i >= 0 {
			scope = current[i].AccessScope
		}
		var namespaces []string
		if scope != nil {
			if scope.Type == ekstypes.AccessScopeTypeCluster || slices.Contains(scope.Namespaces, namespace) {
				return nil
			}
			namespaces = scope.Namespaces
		}
		// 정책을 다시 붙이면 범위가 바뀌므로 같은 EKS 에 먼저 등록한 namespace 를 함께 넣는다
		return associate(ctx, client, clusterName, principal, AccessLimited, append(slices.Clone(namespaces), namespace))
	}()
	if isAPIError(err, "AccessDeniedException") && created {
		e.discardUnusedEntry(ctx, client, clusterName, principal)
	}
	return err
}

// discardUnusedEntry 는 등록에 실패한 entry 를 지운다. 그사이 같은 EKS 의 다른 등록이 정책을 붙였으면 그 등록의 entry 이므로 두고 간다.
func (e *EKSTokens) discardUnusedEntry(ctx context.Context, client *eks.Client, clusterName, principal string) {
	policies, err := associatedPolicies(ctx, client, clusterName, principal)
	if err == nil && len(policies) == 0 {
		err = deleteEntry(ctx, client, clusterName, principal)
	}
	if err != nil {
		e.logWarn(ctx, "등록에 실패한 access entry 를 지우지 못했습니다", "cluster", clusterName, "reason", reasonOf(err))
	}
}

func associatedPolicies(ctx context.Context, client *eks.Client, clusterName, principal string) ([]ekstypes.AssociatedAccessPolicy, error) {
	res, err := client.ListAssociatedAccessPolicies(ctx, &eks.ListAssociatedAccessPoliciesInput{ClusterName: aws.String(clusterName), PrincipalArn: aws.String(principal)})
	if err != nil {
		return nil, err
	}
	return res.AssociatedAccessPolicies, nil
}

// createSelfEntry 는 자기 access entry 를 만든다. 템플릿 v4 에서 고객이 GPU 읽기를 켰으면 그룹 kukie-gpu-reader 를 달고,
// 켜지 않았거나 v1~v3 역할이면 IAM 이 거부하므로 그룹 없이 다시 만든다. 이미 있는 entry 는 그대로 둔다. 이번 호출이 만들었으면 true.
func createSelfEntry(ctx context.Context, client *eks.Client, clusterName, principal string) (bool, error) {
	_, err := client.CreateAccessEntry(ctx, &eks.CreateAccessEntryInput{ClusterName: aws.String(clusterName), PrincipalArn: aws.String(principal),
		Type: aws.String(standardEntry), KubernetesGroups: []string{gpuReadGroup}})
	if isAPIError(err, "AccessDeniedException") {
		_, err = client.CreateAccessEntry(ctx, &eks.CreateAccessEntryInput{ClusterName: aws.String(clusterName), PrincipalArn: aws.String(principal),
			Type: aws.String(standardEntry)})
	}
	if isAPIError(err, "ResourceInUseException") {
		// 이미 만든 access entry 다
		return false, nil
	}
	return err == nil, err
}

func policyARNOf(level string) string {
	if level == AccessFull {
		return clusterAdminPolicyARN
	}
	return editPolicyARN
}

func associate(ctx context.Context, client *eks.Client, clusterName, principal, level string, namespaces []string) error {
	scope := &ekstypes.AccessScope{Type: ekstypes.AccessScopeTypeCluster}
	if level != AccessFull {
		ns := slices.Clone(namespaces)
		sort.Strings(ns)
		scope = &ekstypes.AccessScope{Type: ekstypes.AccessScopeTypeNamespace, Namespaces: slices.Compact(ns)}
	}
	_, err := client.AssociateAccessPolicy(ctx, &eks.AssociateAccessPolicyInput{ClusterName: aws.String(clusterName), PrincipalArn: aws.String(principal),
		PolicyArn: aws.String(policyARNOf(level)), AccessScope: scope})
	return err
}

func detach(ctx context.Context, client *eks.Client, clusterName, principal, level string) error {
	_, err := client.DisassociateAccessPolicy(ctx, &eks.DisassociateAccessPolicyInput{ClusterName: aws.String(clusterName),
		PrincipalArn: aws.String(principal), PolicyArn: aws.String(policyARNOf(level))})
	if isAPIError(err, "ResourceNotFoundException") {
		// 붙어 있지 않던 정책이다
		return nil
	}
	return err
}

func deleteEntry(ctx context.Context, client *eks.Client, clusterName, principal string) error {
	_, err := client.DeleteAccessEntry(ctx, &eks.DeleteAccessEntryInput{ClusterName: aws.String(clusterName), PrincipalArn: aws.String(principal)})
	if isAPIError(err, "ResourceNotFoundException") {
		// 이미 지운 entry 다
		return nil
	}
	return err
}

// SelfEntrySettled 는 역할 자신의 access entry 가 만든 지 권한이 퍼지기를 기다릴 만큼 지났는지 본다.
func (e *EKSTokens) SelfEntrySettled(ctx context.Context, t awsTarget, region, clusterName string) (bool, error) {
	principal := roleARNOf(t)
	settled := false
	err := e.withSession(ctx, t, func(creds aws.Credentials) error {
		res, err := e.eksClient(creds, region).DescribeAccessEntry(ctx, &eks.DescribeAccessEntryInput{ClusterName: aws.String(clusterName), PrincipalArn: aws.String(principal)})
		if err != nil {
			return translateEKS(err)
		}
		settled = res.AccessEntry != nil && res.AccessEntry.CreatedAt != nil && e.now().Sub(*res.AccessEntry.CreatedAt) >= entrySettleTime
		return nil
	})
	return settled, err
}

// UnregisterSelf 는 역할 자신의 access entry 를 정리한다. keepNamespaces 가 비면 entry 를 지우고, 남은 namespace 가 있으면
// limited 는 Edit 정책 범위를 그 namespace 들로 좁히고 남아 있을 수 있는 관리자 정책을 뗀다. full 은 클러스터 전체 범위라 그대로 둔다.
func (e *EKSTokens) UnregisterSelf(ctx context.Context, t awsTarget, region, clusterName string, keepNamespaces []string, level string) error {
	if len(keepNamespaces) > 0 && level == AccessFull {
		return nil
	}
	principal := roleARNOf(t)
	return e.withSession(ctx, t, func(creds aws.Credentials) error {
		client := e.eksClient(creds, region)
		if len(keepNamespaces) == 0 {
			return translateEKS(deleteEntry(ctx, client, clusterName, principal))
		}
		if err := associate(ctx, client, clusterName, principal, AccessLimited, keepNamespaces); err != nil {
			return translateEKS(err)
		}
		// limited 로 바꾸다 떼지 못한 관리자 정책이 남아 있을 수 있다
		return translateEKS(detach(ctx, client, clusterName, principal, AccessFull))
	})
}

// ChangeAccessLevel 은 스택의 레벨이 바뀌었을 때 이미 등록한 EKS 의 정책을 바꾼다. 새 정책을 먼저 붙이고 옛 정책을 뗀다 —
// 중간에 실패해도 정책이 하나도 없는 entry 가 되지 않는다. 바뀐 정책이 IAM 에 퍼지기 전에는 거부되므로 몇 번 다시 한다.
// limited 로 내리다 끝내 거부되면 정책 없는 entry 가 되더라도 관리자 정책을 떼고 거부를 준다.
func (e *EKSTokens) ChangeAccessLevel(ctx context.Context, t awsTarget, region, clusterName string, namespaces []string, level string) error {
	if level != AccessFull && len(namespaces) == 0 {
		return errors.New("limited 는 namespace 가 있어야 합니다")
	}
	principal := roleARNOf(t)
	other := AccessFull
	if level == AccessFull {
		other = AccessLimited
	}
	return e.withSession(ctx, t, func(creds aws.Credentials) error {
		client := e.eksClient(creds, region)
		for attempt := 1; ; attempt++ {
			err := func() error {
				if _, err := createSelfEntry(ctx, client, clusterName, principal); err != nil {
					return err
				}
				if err := associate(ctx, client, clusterName, principal, level, namespaces); err != nil {
					return err
				}
				return detach(ctx, client, clusterName, principal, other)
			}()
			if err == nil || !isAPIError(err, "AccessDeniedException") {
				return translateEKS(err)
			}
			if attempt >= associateAttempts {
				if level == AccessLimited {
					if derr := detach(ctx, client, clusterName, principal, other); derr != nil {
						e.logWarn(ctx, "관리자 정책을 떼지 못했습니다", "cluster", clusterName, "reason", reasonOf(derr))
					}
				}
				return translateEKS(err)
			}
			select {
			case <-ctx.Done():
				return translateEKS(err)
			case <-time.After(e.associateDelay):
			}
		}
	})
}

// NamespaceStatus 는 namespace 의 default ServiceAccount 를 쿠버네티스 API 로 읽어 namespace 가 있는지 본다.
// waitForGrant 면 막 붙인 권한이 퍼질 때까지 401·403 을 몇 번 다시 묻는다. 역할을 맡지 못한 것 말고는 오류 대신 UNKNOWN 이다.
func (e *EKSTokens) NamespaceStatus(ctx context.Context, t awsTarget, region, clusterName string, endpoint EKSEndpoint, namespace string, waitForGrant bool) (NamespaceStatus, error) {
	pool, ok := trusting(endpoint.CAData)
	if !ok {
		return e.unknown(ctx, "ca", false), nil
	}
	client := &http.Client{Timeout: probeTimeout, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	attempts := 1
	if waitForGrant {
		attempts = grantAttempts
	}
	return e.probeNamespace(ctx, attempts, func() (int, error) {
		creds, err := e.assume(ctx, t)
		if err != nil {
			return 0, err
		}
		token, err := signEKSToken(ctx, creds, region, clusterName, e.now())
		if err != nil {
			return 0, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.Endpoint+"/api/v1/namespaces/"+namespace+"/serviceaccounts/default", nil)
		if err != nil {
			return 0, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		res, err := client.Do(req)
		if err != nil {
			return 0, err
		}
		_ = res.Body.Close()
		return res.StatusCode, nil
	})
}

// probeNamespace 는 401·403 을 attempts 까지 다시 묻는다. 한 번이라도 401·403 을 받았으면 뒤의 오류도 반영 중으로 본다.
// 끝까지 401 뿐이면 인증이 안 된 것이다.
func (e *EKSTokens) probeNamespace(ctx context.Context, attempts int, status func() (int, error)) (NamespaceStatus, error) {
	pending, authenticated := false, false
	for attempt := 0; attempt < attempts; attempt++ {
		code, err := status()
		if err != nil {
			var appErr *apperr.Error
			if errors.As(err, &appErr) {
				return "", err
			}
			return e.unknown(ctx, reasonOf(err), pending), nil
		}
		switch code {
		case http.StatusOK:
			return NamespaceExists, nil
		case http.StatusNotFound:
			return NamespaceMissing, nil
		case http.StatusUnauthorized, http.StatusForbidden:
			pending = true
			if code == http.StatusForbidden {
				authenticated = true
			}
			if attempt < attempts-1 {
				select {
				case <-ctx.Done():
					return e.unknown(ctx, "interrupted", pending), nil
				case <-time.After(e.grantDelay):
				}
			}
		default:
			return e.unknown(ctx, "status "+strconv.Itoa(code), pending), nil
		}
	}
	if authenticated {
		return NamespaceGrantPending, nil
	}
	return NamespaceUnauthenticated, nil
}

// unknown 은 확인이 조용히 꺼질 때(UNKNOWN 은 등록을 막지 않는다) 왜인지 남긴다.
func (e *EKSTokens) unknown(ctx context.Context, reason string, pending bool) NamespaceStatus {
	e.logDebug(ctx, "namespace 를 확인하지 못했습니다", "reason", reason, "pending", pending)
	if pending {
		return NamespaceGrantPending
	}
	return NamespaceUnknown
}

// trusting 은 certificate-authority-data(base64 PEM 또는 DER)를 믿는 인증서 묶음이다.
func trusting(caData string) (*x509.CertPool, bool) {
	raw, err := base64.StdEncoding.DecodeString(caData)
	if err != nil {
		return nil, false
	}
	pool := x509.NewCertPool()
	if pool.AppendCertsFromPEM(raw) {
		return pool, true
	}
	certs, err := x509.ParseCertificates(raw)
	if err != nil || len(certs) == 0 {
		return nil, false
	}
	for _, c := range certs {
		pool.AddCert(c)
	}
	return pool, true
}
