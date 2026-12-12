package cluster

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/eks"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/smithy-go"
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
	// EKS·EC2 를 부를 때 (시험에서 가짜 주소를 넣는다)
	awsHTTP *http.Client
	eksOpts []func(*eks.Options)
	ec2Opts []func(*ec2.Options)

	// 권한이 퍼지기를 기다리는 간격 (Kotlin GRANT_DELAY·ASSOCIATE_DELAY). 시험에서 줄인다
	grantDelay, associateDelay time.Duration
	logger                     *slog.Logger

	mu       sync.Mutex
	sessions map[awsTarget]aws.Credentials
}

// WithLogger 는 고객 계정 정리 실패 등을 남길 로거를 정한다.
func (e *EKSTokens) WithLogger(logger *slog.Logger) *EKSTokens {
	e.logger = logger
	return e
}

func (e *EKSTokens) logWarn(ctx context.Context, msg string, args ...any) {
	e.logger.WarnContext(ctx, msg, args...)
}

func (e *EKSTokens) logDebug(ctx context.Context, msg string, args ...any) {
	e.logger.DebugContext(ctx, msg, args...)
}

// NewEKSTokens 를 만든다. region 은 STS 를 부를 지역이다 (AWS_REGION). opts 는 시험에서 가짜 STS 주소를 넣을 때 쓴다.
func NewEKSTokens(queries *store.Queries, identity WebIdentity, region string, opts ...func(*sts.Options)) *EKSTokens {
	client := sts.New(sts.Options{
		Region:      region,
		Credentials: aws.AnonymousCredentials{},
		HTTPClient:  &http.Client{Timeout: 10 * time.Second},
	}, opts...)
	return &EKSTokens{queries: queries, identity: identity, sts: client, now: time.Now, sessions: map[awsTarget]aws.Credentials{},
		awsHTTP: &http.Client{Timeout: 10 * time.Second}, grantDelay: 2 * time.Second, associateDelay: 3 * time.Second, logger: slog.Default()}
}

// WithAWSEndpoints 는 EKS·EC2 를 부를 주소를 바꾼다 (시험용).
func (e *EKSTokens) WithAWSEndpoints(eksOpts []func(*eks.Options), ec2Opts []func(*ec2.Options)) *EKSTokens {
	e.eksOpts, e.ec2Opts = eksOpts, ec2Opts
	return e
}

// eksCredential 은 EKS 클러스터가 credential 칸에 두는 값이다 (Kotlin EksCredential). 토큰은 저장하지 않는다.
type eksCredential struct {
	target              awsTarget
	region, clusterName string
}

func eksCredentialOf(stored map[string]string) (eksCredential, error) {
	if stored["type"] != "eks" {
		return eksCredential{}, errors.New("저장된 자격 정보가 EKS 것이 아닙니다")
	}
	var missing []string
	for _, k := range []string{"accountId", "externalId", "region", "clusterName"} {
		if stored[k] == "" {
			missing = append(missing, k)
		}
	}
	if len(missing) > 0 {
		return eksCredential{}, fmt.Errorf("EKS 자격 정보에 %v 가 없습니다", missing)
	}
	return eksCredential{target: awsTarget{stored["accountId"], stored["externalId"]}, region: stored["region"], clusterName: stored["clusterName"]}, nil
}

// withSession 은 맡은 세션으로 fn 을 부른다. 세션이 AWS 쪽에서 먼저 거부되면(만료 등) 캐시를 버리고 한 번만 다시 맡는다 (Kotlin withSession).
func (e *EKSTokens) withSession(ctx context.Context, t awsTarget, fn func(aws.Credentials) error) error {
	creds, err := e.assume(ctx, t)
	if err != nil {
		return err
	}
	if err = fn(creds); err == nil || !invalidSession(err) {
		return err
	}
	e.mu.Lock()
	delete(e.sessions, t)
	e.mu.Unlock()
	if creds, err = e.assume(ctx, t); err != nil {
		return err
	}
	if err = fn(creds); err != nil && invalidSession(err) {
		return ErrAWSRoleNotAssumable
	}
	return err
}

// Token 은 TokenSource 다. stored 는 EKS 클러스터가 credential 칸에 둔 값이다 (type=eks, accountId, externalId, region, clusterName).
func (e *EKSTokens) Token(ctx context.Context, _ store.TblCluster, stored map[string]string) (string, error) {
	cred, err := eksCredentialOf(stored)
	if err != nil {
		return "", err
	}
	creds, err := e.assume(ctx, cred.target)
	if err != nil {
		return "", err
	}
	return signEKSToken(ctx, creds, cred.region, cred.clusterName, e.now())
}

// assume 은 캐시된 세션을 쓰거나 STS 에서 새로 받는다.
func (e *EKSTokens) assume(ctx context.Context, t awsTarget) (aws.Credentials, error) {
	e.mu.Lock()
	cached, ok := e.sessions[t]
	e.mu.Unlock()
	if ok && cached.Expires.After(e.now().Add(eksReuseMargin)) {
		return cached, nil
	}
	creds, err := e.request(ctx, t)
	if err != nil {
		return aws.Credentials{}, err
	}
	e.mu.Lock()
	e.sessions[t] = creds
	e.mu.Unlock()
	return creds, nil
}

// request 는 STS 에서 새 세션을 받는다. 캐시는 건드리지 않는다 (Kotlin requestSession).
func (e *EKSTokens) request(ctx context.Context, t awsTarget) (aws.Credentials, error) {
	// 고객 역할의 신뢰 조건(sub = kukie:team:<팀 ID>)이 팀에 묶여 있으므로, ExternalId 를 발급한 팀의 토큰만 만든다
	connection, err := e.queries.GetAwsConnectionByExternalID(ctx, t.externalID)
	if errors.Is(err, pgx.ErrNoRows) {
		// 그 ExternalId 의 연결이 없으면(팀을 지웠다) 역할을 맡을 수 없다 (Kotlin ConnectionWebIdentityTokenSource)
		return aws.Credentials{}, ErrAWSRoleNotAssumable
	}
	if err != nil {
		return aws.Credentials{}, err
	}
	token, err := e.identity.Issue(connection.TeamID)
	if err != nil {
		return aws.Credentials{}, err
	}
	out, err := e.sts.AssumeRoleWithWebIdentity(ctx, &sts.AssumeRoleWithWebIdentityInput{
		RoleArn:          aws.String(roleARNOf(t)),
		RoleSessionName:  aws.String(t.externalID),
		WebIdentityToken: aws.String(token),
		DurationSeconds:  aws.Int32(eksSessionSeconds),
	})
	if err != nil {
		return aws.Credentials{}, assumeFailure(err)
	}
	c := out.Credentials
	return aws.Credentials{AccessKeyID: aws.ToString(c.AccessKeyId), SecretAccessKey: aws.ToString(c.SecretAccessKey),
		SessionToken: aws.ToString(c.SessionToken), CanExpire: true, Expires: aws.ToTime(c.Expiration)}, nil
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

// assumeFailure 는 Kotlin assumeFailure 다. 403(AccessDenied, IDPRejectedClaim)이거나 고객 계정에 우리 공급자가 없으면
// (InvalidIdentityToken "No OpenIDConnect provider found" — 스택을 지웠다) 역할을 맡을 수 없는 것이고, 우리 쪽 문제일 수 있는
// 나머지 토큰 오류와 AWS 가 discovery·JWKS 를 읽지 못한 경우는 AWS_OIDC_UNREACHABLE 이다. 스로틀링 같은 나머지는 그대로 준다.
func assumeFailure(err error) error {
	var apiErr smithy.APIError
	if !errors.As(err, &apiErr) {
		return err
	}
	code := apiErr.ErrorCode()
	var httpErr *awshttp.ResponseError
	forbidden := errors.As(err, &httpErr) && httpErr.HTTPStatusCode() == http.StatusForbidden
	switch {
	case forbidden || code == "AccessDenied" || code == "IDPRejectedClaim":
		return ErrAWSRoleNotAssumable
	case code == "InvalidIdentityToken" && strings.Contains(strings.ToLower(apiErr.ErrorMessage()), "no openidconnect provider found"):
		return ErrAWSRoleNotAssumable
	case code == "InvalidIdentityToken" || code == "ExpiredTokenException" || code == "IDPCommunicationError":
		return ErrAWSOIDCUnreachable
	}
	return err
}
