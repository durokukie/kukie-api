package cluster

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/durokukie/kukie-api/internal/store"
)

// TokenSource 는 EKS·OKE 처럼 저장하지 않고 연결할 때마다 새로 만드는 쿠버네티스 토큰을 준다.
type TokenSource interface {
	Token(ctx context.Context, c store.TblCluster, stored map[string]string) (string, error)
}

// EKS 역할을 맡는 값 (Kotlin application.yaml 의 cluster.aws.*)
const (
	eksRoleNamePrefix = "KukieAccess-"
	eksSessionSeconds = 900
	// 캐시된 세션은 만료까지 이만큼 넘게 남아 있어야 다시 쓴다
	eksReuseMargin     = 5 * time.Minute
	eksTokenPrefix     = "k8s-aws-v1."
	eksClusterIDHeader = "x-k8s-aws-id"
	eksPresignSeconds  = "60"
	// 빈 본문의 SHA-256 (Kotlin 서명기의 PAYLOAD_SIGNING_ENABLED 와 같다)
	emptyPayloadHash = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
)

// WebIdentity 는 고객 역할을 맡을 때 STS 에 낼 Kukie OIDC 토큰을 만든다 (oidc.Issuer).
type WebIdentity interface {
	Issue(teamID uuid.UUID) (string, error)
}

type awsTarget struct{ accountID, externalID string }

// EKSTokens 는 `aws eks get-token` 과 같은 토큰을 만든다 (Kotlin AwsEksAccessGateway.issueToken + EksTokenSigner).
// 우리 AWS 자격 증명 없이, 그 팀의 Kukie OIDC 토큰으로 고객 역할을 맡는다(AssumeRoleWithWebIdentity).
type EKSTokens struct {
	queries  *store.Queries
	identity WebIdentity
	sts      *sts.Client
	now      func() time.Time

	mu       sync.Mutex
	sessions map[awsTarget]aws.Credentials
}

// NewEKSTokens 를 만든다. region 은 STS 를 부를 지역이다 (AWS_REGION). opts 는 시험에서 가짜 STS 주소를 넣을 때 쓴다.
func NewEKSTokens(queries *store.Queries, identity WebIdentity, region string, opts ...func(*sts.Options)) *EKSTokens {
	client := sts.New(sts.Options{
		Region:      region,
		Credentials: aws.AnonymousCredentials{},
		HTTPClient:  &http.Client{Timeout: 10 * time.Second},
	}, opts...)
	return &EKSTokens{queries: queries, identity: identity, sts: client, now: time.Now, sessions: map[awsTarget]aws.Credentials{}}
}

// Token 은 TokenSource 다. stored 는 EKS 클러스터가 credential 칸에 둔 값이다 (type=eks, accountId, externalId, region, clusterName).
func (e *EKSTokens) Token(ctx context.Context, _ store.TblCluster, stored map[string]string) (string, error) {
	if stored["type"] != "eks" {
		return "", errors.New("저장된 자격 정보가 EKS 것이 아닙니다")
	}
	var missing []string
	for _, k := range []string{"accountId", "externalId", "region", "clusterName"} {
		if stored[k] == "" {
			missing = append(missing, k)
		}
	}
	if len(missing) > 0 {
		return "", fmt.Errorf("EKS 자격 정보에 %v 가 없습니다", missing)
	}
	creds, err := e.assume(ctx, awsTarget{stored["accountId"], stored["externalId"]})
	if err != nil {
		return "", err
	}
	return signEKSToken(ctx, creds, stored["region"], stored["clusterName"], e.now())
}

// assume 은 캐시된 세션을 쓰거나 STS 에서 새로 받는다.
func (e *EKSTokens) assume(ctx context.Context, t awsTarget) (aws.Credentials, error) {
	e.mu.Lock()
	cached, ok := e.sessions[t]
	e.mu.Unlock()
	if ok && cached.Expires.After(e.now().Add(eksReuseMargin)) {
		return cached, nil
	}
	// 고객 역할의 신뢰 조건(sub = kukie:team:<팀 ID>)이 팀에 묶여 있으므로, ExternalId 를 발급한 팀의 토큰만 만든다
	connection, err := e.queries.GetAwsConnectionByExternalID(ctx, t.externalID)
	if errors.Is(err, pgx.ErrNoRows) {
		return aws.Credentials{}, errors.New("AWS 연결이 없어 역할을 맡을 수 없습니다")
	}
	if err != nil {
		return aws.Credentials{}, err
	}
	token, err := e.identity.Issue(connection.TeamID)
	if err != nil {
		return aws.Credentials{}, err
	}
	out, err := e.sts.AssumeRoleWithWebIdentity(ctx, &sts.AssumeRoleWithWebIdentityInput{
		RoleArn:          aws.String("arn:aws:iam::" + t.accountID + ":role/" + eksRoleNamePrefix + t.externalID),
		RoleSessionName:  aws.String(t.externalID),
		WebIdentityToken: aws.String(token),
		DurationSeconds:  aws.Int32(eksSessionSeconds),
	})
	if err != nil {
		return aws.Credentials{}, fmt.Errorf("고객 역할을 맡지 못했습니다: %w", err)
	}
	c := out.Credentials
	creds := aws.Credentials{AccessKeyID: aws.ToString(c.AccessKeyId), SecretAccessKey: aws.ToString(c.SecretAccessKey),
		SessionToken: aws.ToString(c.SessionToken), CanExpire: true, Expires: aws.ToTime(c.Expiration)}
	e.mu.Lock()
	e.sessions[t] = creds
	e.mu.Unlock()
	return creds, nil
}

// signEKSToken 은 x-k8s-aws-id 를 서명에 넣은 STS GetCallerIdentity presigned URL 을 base64url(패딩 없음)로 적은 토큰이다.
func signEKSToken(ctx context.Context, creds aws.Credentials, region, clusterName string, now time.Time) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		"https://sts."+region+".amazonaws.com/?Action=GetCallerIdentity&Version=2011-06-15&X-Amz-Expires="+eksPresignSeconds, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set(eksClusterIDHeader, clusterName)
	url, _, err := v4.NewSigner().PresignHTTP(ctx, creds, req, emptyPayloadHash, "sts", region, now.UTC())
	if err != nil {
		return "", err
	}
	return eksTokenPrefix + base64.RawURLEncoding.EncodeToString([]byte(url)), nil
}
