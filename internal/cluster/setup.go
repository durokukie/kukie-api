package cluster

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sort"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/aws-sdk-go-v2/service/eks"
	"github.com/aws/smithy-go"
	"github.com/google/uuid"

	"github.com/durokukie/kukie-api/internal/apperr"
	"github.com/durokukie/kukie-api/internal/store"
)

// AWS·EKS 오류 (Kotlin ClusterErrorCode)
var (
	ErrAWSRoleNotAssumable = apperr.New(http.StatusBadRequest, "AWS_ROLE_NOT_ASSUMABLE",
		"AWS 계정의 KukieAccess 역할을 맡을 수 없습니다. 계정 ID 와 CloudFormation 스택이 만들어졌는지 확인해 주세요.")
	ErrAWSOIDCUnreachable = apperr.New(http.StatusBadGateway, "AWS_OIDC_UNREACHABLE",
		"AWS 가 Kukie 의 OIDC 발급자나 토큰을 확인하지 못했습니다. 잠시 뒤 다시 시도해 주세요.")
	ErrEKSClusterNotFound = apperr.New(http.StatusNotFound, "EKS_CLUSTER_NOT_FOUND", "AWS 계정에서 그 EKS 클러스터를 찾을 수 없습니다.")
	ErrEKSAccessDenied    = apperr.New(http.StatusForbidden, "EKS_ACCESS_DENIED",
		"KukieAccess 역할에 이 작업 권한이 없습니다. Kukie 템플릿을 고치지 않고 스택을 만들었는지, 스택 업데이트가 끝났는지 확인해 주세요.")
)

// SetupResponse 는 Kotlin ClusterSetupResponse 다. EKS 가 아니면 status=unsupported 이고 나머지는 비어 있다.
type SetupResponse struct {
	Status            string           `json:"status" enum:"ok,unsupported,permission_required"`
	KubernetesVersion *string          `json:"kubernetesVersion"`
	PlatformVersion   *string          `json:"platformVersion"`
	EndpointPublic    *bool            `json:"endpointPublic"`
	EndpointPrivate   *bool            `json:"endpointPrivate"`
	ServiceCidr       *string          `json:"serviceCidr"`
	Addons            []SetupAddon     `json:"addons"`
	Nodegroups        []SetupNodegroup `json:"nodegroups"`
	Subnets           []SetupSubnet    `json:"subnets"`
}

// SetupAddon 은 EKS 애드온이다.
type SetupAddon struct {
	Name    string  `json:"name"`
	Version *string `json:"version"`
	Status  *string `json:"status"`
}

// SetupNodegroup 은 관리형 노드 그룹이다. zones 는 그 서브넷들의 가용 영역(겹치지 않게, 정렬).
type SetupNodegroup struct {
	Name          string   `json:"name"`
	InstanceTypes []string `json:"instanceTypes"`
	CapacityType  *string  `json:"capacityType"`
	Desired       *int32   `json:"desired"`
	Min           *int32   `json:"min"`
	Max           *int32   `json:"max"`
	Zones         []string `json:"zones"`
}

// SetupSubnet 은 클러스터 VPC 의 서브넷이다.
type SetupSubnet struct {
	Zone string `json:"zone"`
	Cidr string `json:"cidr"`
}

func unsupportedSetup() SetupResponse {
	return SetupResponse{Status: "unsupported", Addons: []SetupAddon{}, Nodegroups: []SetupNodegroup{}, Subnets: []SetupSubnet{}}
}

// SetupReader 는 EKS 클러스터의 구성을 읽는다 (EKSTokens 가 맡는다).
type SetupReader interface {
	DescribeSetup(ctx context.Context, stored map[string]string) (SetupResponse, error)
}

// Setup 은 Kotlin GetClusterSetupService 다. 읽을 수 있는 사람만. EKS 가 아니면 unsupported.
// AWS 를 부르는 동안 DB 연결을 쥐지 않게 트랜잭션을 걸지 않는다.
func (s *Service) Setup(ctx context.Context, clusterID, userID uuid.UUID, reader SetupReader) (SetupResponse, error) {
	c, err := Readable(ctx, store.New(s.db), clusterID, userID)
	if err != nil {
		return SetupResponse{}, err
	}
	if c.Provider != "EKS" {
		return unsupportedSetup(), nil
	}
	if s.cipher == nil || reader == nil {
		return SetupResponse{}, errors.New("EKS 구성을 읽을 준비가 되지 않았습니다")
	}
	stored, err := s.cipher.Decrypt(c.Credential)
	if err != nil {
		return SetupResponse{}, err
	}
	return reader.DescribeSetup(ctx, stored)
}

// DescribeSetup 은 Kotlin AwsEksAccessGateway.describeSetup 이다. 클러스터 버전·엔드포인트와 애드온·노드 그룹·서브넷을 읽는다.
// 고객 역할이 템플릿 v3 이전이라 애드온·노드 그룹·서브넷을 읽지 못하면 permission_required 로 그 셋만 비운다.
func (e *EKSTokens) DescribeSetup(ctx context.Context, stored map[string]string) (SetupResponse, error) {
	cred, err := eksCredentialOf(stored)
	if err != nil {
		return SetupResponse{}, err
	}
	var out SetupResponse
	err = e.withSession(ctx, cred.target, func(creds aws.Credentials) error {
		client := eks.New(eks.Options{Region: cred.region, Credentials: aws.NewCredentialsCache(staticCredentials(creds)), HTTPClient: e.awsHTTP}, e.eksOpts...)
		cluster, err := client.DescribeCluster(ctx, &eks.DescribeClusterInput{Name: aws.String(cred.clusterName)})
		if err != nil {
			return translateEKS(err)
		}
		c := cluster.Cluster
		out = SetupResponse{Status: "ok", KubernetesVersion: c.Version, PlatformVersion: c.PlatformVersion,
			Addons: []SetupAddon{}, Nodegroups: []SetupNodegroup{}, Subnets: []SetupSubnet{}}
		var vpcID *string
		if v := c.ResourcesVpcConfig; v != nil {
			out.EndpointPublic, out.EndpointPrivate, vpcID = aws.Bool(v.EndpointPublicAccess), aws.Bool(v.EndpointPrivateAccess), v.VpcId
		}
		if n := c.KubernetesNetworkConfig; n != nil {
			out.ServiceCidr = n.ServiceIpv4Cidr
		}
		err = e.inventory(ctx, client, creds, cred, vpcID, &out)
		if deniedBeforeV3(err) {
			out.Status, out.Addons, out.Nodegroups, out.Subnets = "permission_required", []SetupAddon{}, []SetupNodegroup{}, []SetupSubnet{}
			return nil
		}
		return translateEKS(err)
	})
	return out, err
}

func (e *EKSTokens) inventory(ctx context.Context, client *eks.Client, creds aws.Credentials, cred eksCredential, vpcID *string, out *SetupResponse) error {
	zoneBySubnet := map[string]string{}
	if vpcID != nil {
		ec2Client := ec2.New(ec2.Options{Region: cred.region, Credentials: aws.NewCredentialsCache(staticCredentials(creds)), HTTPClient: e.awsHTTP}, e.ec2Opts...)
		pages := ec2.NewDescribeSubnetsPaginator(ec2Client, &ec2.DescribeSubnetsInput{Filters: []ec2types.Filter{{Name: aws.String("vpc-id"), Values: []string{*vpcID}}}})
		for pages.HasMorePages() {
			page, err := pages.NextPage(ctx)
			if err != nil {
				return err
			}
			for _, s := range page.Subnets {
				if s.SubnetId != nil && s.AvailabilityZone != nil {
					zoneBySubnet[*s.SubnetId] = *s.AvailabilityZone
				}
				if s.AvailabilityZone != nil && s.CidrBlock != nil {
					out.Subnets = append(out.Subnets, SetupSubnet{Zone: *s.AvailabilityZone, Cidr: *s.CidrBlock})
				}
			}
		}
	}
	addonPages := eks.NewListAddonsPaginator(client, &eks.ListAddonsInput{ClusterName: aws.String(cred.clusterName)})
	for addonPages.HasMorePages() {
		page, err := addonPages.NextPage(ctx)
		if err != nil {
			return err
		}
		for _, name := range page.Addons {
			// 목록과 상세 조회 사이에 지워진 애드온은 건너뛴다
			res, err := client.DescribeAddon(ctx, &eks.DescribeAddonInput{ClusterName: aws.String(cred.clusterName), AddonName: aws.String(name)})
			if isAPIError(err, "ResourceNotFoundException") {
				continue
			}
			if err != nil {
				return err
			}
			out.Addons = append(out.Addons, SetupAddon{Name: name, Version: res.Addon.AddonVersion, Status: enumPtr(string(res.Addon.Status))})
		}
	}
	nodegroupPages := eks.NewListNodegroupsPaginator(client, &eks.ListNodegroupsInput{ClusterName: aws.String(cred.clusterName)})
	for nodegroupPages.HasMorePages() {
		page, err := nodegroupPages.NextPage(ctx)
		if err != nil {
			return err
		}
		for _, name := range page.Nodegroups {
			res, err := client.DescribeNodegroup(ctx, &eks.DescribeNodegroupInput{ClusterName: aws.String(cred.clusterName), NodegroupName: aws.String(name)})
			if isAPIError(err, "ResourceNotFoundException") {
				continue
			}
			if err != nil {
				return err
			}
			ng := res.Nodegroup
			group := SetupNodegroup{Name: name, InstanceTypes: append([]string{}, ng.InstanceTypes...), CapacityType: enumPtr(string(ng.CapacityType)), Zones: []string{}}
			if sc := ng.ScalingConfig; sc != nil {
				group.Desired, group.Min, group.Max = sc.DesiredSize, sc.MinSize, sc.MaxSize
			}
			for _, subnet := range ng.Subnets {
				if zone, ok := zoneBySubnet[subnet]; ok && !slices.Contains(group.Zones, zone) {
					group.Zones = append(group.Zones, zone)
				}
			}
			sort.Strings(group.Zones)
			out.Nodegroups = append(out.Nodegroups, group)
		}
	}
	sort.SliceStable(out.Addons, func(i, j int) bool { return out.Addons[i].Name < out.Addons[j].Name })
	sort.SliceStable(out.Nodegroups, func(i, j int) bool { return out.Nodegroups[i].Name < out.Nodegroups[j].Name })
	sort.SliceStable(out.Subnets, func(i, j int) bool {
		if out.Subnets[i].Zone != out.Subnets[j].Zone {
			return out.Subnets[i].Zone < out.Subnets[j].Zone
		}
		return out.Subnets[i].Cidr < out.Subnets[j].Cidr
	})
	return nil
}

// deniedBeforeV3 는 템플릿 v3 이전 역할이라 애드온·노드 그룹·서브넷 읽기가 거절된 것이다 (Kotlin unlessV3Denied).
func deniedBeforeV3(err error) bool {
	return isAPIError(err, "AccessDeniedException") || isAPIError(err, "UnauthorizedOperation")
}

// translateEKS 는 Kotlin translate 다: 없는 클러스터는 404, 권한 없음은 403.
func translateEKS(err error) error {
	switch {
	case err == nil:
		return nil
	case isAPIError(err, "ResourceNotFoundException"):
		return ErrEKSClusterNotFound
	case isAPIError(err, "AccessDeniedException"):
		return ErrEKSAccessDenied
	}
	return err
}

func isAPIError(err error, code string) bool {
	var apiErr smithy.APIError
	return errors.As(err, &apiErr) && apiErr.ErrorCode() == code
}

func enumPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func staticCredentials(c aws.Credentials) aws.CredentialsProviderFunc {
	return func(context.Context) (aws.Credentials, error) { return c, nil }
}

// invalidSession 은 맡은 세션 자체가 거부된 것이다 (Kotlin invalidSession). STS 오류는 다시 맡아도 같으므로 넣지 않는다.
func invalidSession(err error) bool {
	var apiErr smithy.APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	switch apiErr.ErrorCode() {
	case "UnrecognizedClientException", "InvalidClientTokenId", "ExpiredToken", "ExpiredTokenException", "AuthFailure":
		return true
	}
	return strings.Contains(strings.ToLower(apiErr.ErrorMessage()), "security token included in the request is invalid")
}
