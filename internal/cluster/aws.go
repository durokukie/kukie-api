package cluster

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	goredis "github.com/redis/go-redis/v9"

	"github.com/durokukie/kukie-api/internal/apperr"
	"github.com/durokukie/kukie-api/internal/jsontime"
	"github.com/durokukie/kukie-api/internal/oidc"
	"github.com/durokukie/kukie-api/internal/store"
	"github.com/durokukie/kukie-api/internal/team"
)

// AWS 계정 연결·EKS 등록 오류 (Kotlin ClusterErrorCode)
var (
	ErrAWSConnectionNotStarted = apperr.New(http.StatusNotFound, "AWS_CONNECTION_NOT_STARTED", "AWS 연결을 먼저 시작해 주세요.")
	ErrAWSAccountMismatch      = apperr.New(http.StatusConflict, "AWS_ACCOUNT_MISMATCH", "이 AWS 연결은 다른 계정에 연결되어 있습니다.")
	ErrAWSRegionNotSupported   = apperr.New(http.StatusBadRequest, "AWS_REGION_NOT_SUPPORTED", "지원하지 않는 AWS 리전입니다.")
	ErrAWSRoleARNMismatch      = apperr.New(http.StatusBadRequest, "AWS_ROLE_ARN_MISMATCH",
		"이 연결의 역할 ARN 이 아닙니다. Kukie 가 내려준 템플릿으로 만든 스택의 출력 RoleArn 을 그대로 붙여 넣어 주세요.")
	ErrAWSAccountAlreadyConnected = apperr.New(http.StatusConflict, "AWS_ACCOUNT_ALREADY_CONNECTED",
		"이 AWS 계정은 팀의 다른 연결로 이미 연결되어 있습니다. 새로 만든 스택을 지우고 기존 연결을 써 주세요.")
	ErrAWSTemplateNotReady    = apperr.New(http.StatusServiceUnavailable, "AWS_TEMPLATE_NOT_READY", "AWS 연결 템플릿을 아직 준비하지 못했습니다.")
	ErrAWSInstallCodeNotFound = apperr.New(http.StatusNotFound, "AWS_INSTALL_CODE_NOT_FOUND", "연결 코드가 없거나 만료되었습니다. Kukie 화면에서 명령을 다시 만들어 주세요.")
	ErrAWSInstallTooManyTries = apperr.New(http.StatusTooManyRequests, "AWS_INSTALL_TOO_MANY_ATTEMPTS", "이 연결 코드로 너무 많이 시도했습니다. Kukie 화면에서 명령을 다시 만들어 주세요.")
	ErrEKSClusterNotReady     = apperr.New(http.StatusConflict, "EKS_CLUSTER_NOT_READY", "EKS 클러스터가 아직 준비되지 않았습니다. 잠시 뒤 다시 시도해 주세요.")
	ErrEKSAccessEntryDisabled = apperr.New(http.StatusBadRequest, "EKS_ACCESS_ENTRY_DISABLED", "EKS 클러스터의 인증 모드가 API 또는 API_AND_CONFIG_MAP 이어야 합니다.")
	ErrEKSNamespaceNotAllowed = apperr.New(http.StatusForbidden, "EKS_NAMESPACE_NOT_ALLOWED",
		"제한된 권한(limited)으로 연결한 AWS 계정입니다. 스택에서 허용한 namespace(AllowedNamespaces)인지 확인해 주세요.")
	ErrNamespaceGrantPending = apperr.New(http.StatusConflict, "NAMESPACE_GRANT_PENDING",
		"Kukie 권한이 아직 클러스터에 반영되지 않아 네임스페이스를 확인하지 못했습니다. 잠시 뒤 다시 시도해 주세요. "+
			"몇 분이 지나도 같으면 EKS 콘솔의 접근 항목에서 KukieAccess 항목을 지운 뒤 다시 시도해 주세요.")
)

func errEKSEndpointRejected(reason string) *apperr.Error {
	return apperr.New(http.StatusBadRequest, "EKS_ENDPOINT_REJECTED", reason)
}

func errNamespaceNotFound(namespace string) *apperr.Error {
	return apperr.New(http.StatusBadRequest, "NAMESPACE_NOT_FOUND",
		"클러스터에서 "+namespace+" 네임스페이스를 찾지 못했습니다(없거나 아직 준비 중입니다). 없다면 kubectl create namespace "+namespace+" 로 만들어 주세요.")
}

// AWS 연결의 권한 레벨 (Kotlin AccessLevel 의 값). AccessFull·AccessLimited 와 같은 글자다.
const (
	awsAccountUnique = "uk_aws_connection_team_account"
	// externalIDPrefix 는 템플릿의 ExternalId 패턴(^kukie-[a-z0-9]{8,40}$)에 맞춘다
	externalIDPrefix = "kukie-"
	// 웹 앱 주소의 /api 아래를 접두사를 떼고 이 서버로 넘긴다(Caddy)
	publicAPIPrefix   = "/api"
	installRetries    = 12
	installRetryDelay = 5
)

// AWSSettings 는 Kotlin ClusterAwsProperties 중 연결 화면이 쓰는 값이다.
type AWSSettings struct {
	// StackName 은 스택 이름 앞부분이다 (cluster.aws.stack-name, 기본 kukie-access). 연결마다 -<ExternalId> 를 붙인다.
	StackName string
	// ConsoleRegion 은 CloudFormation·CloudShell 콘솔을 여는 리전이다 (cluster.aws.console-region).
	ConsoleRegion string
	// Regions 는 EKS 를 찾고 등록할 리전들이다 (cluster.aws.regions).
	Regions []string
	// WebAppURL 은 CloudShell 한 줄이 부를 공개 주소의 앞부분이다 (web-app.url).
	WebAppURL string
}

// stackNameFor 는 한 AWS 계정에 여러 팀이 연결해도 스택 이름이 겹치지 않게 ExternalId 를 붙인다.
func (s AWSSettings) stackNameFor(externalID string) string { return s.StackName + "-" + externalID }

// createStackURL 은 템플릿 파일을 올려 스택을 만드는 CloudFormation 콘솔 화면('새 리소스 사용(표준)')이다.
func (s AWSSettings) createStackURL() string {
	return "https://" + s.ConsoleRegion + ".console.aws.amazon.com/cloudformation/home?region=" + s.ConsoleRegion + "#/stacks/create/template"
}

var stackARN = regexp.MustCompile(`^arn:aws:cloudformation:([a-z0-9-]+):(\d{12}):stack/([\w-]+)/[\w-]+$`)

// stackConsoleURL 은 Kotlin StackConsoleUrl.of 다. 스택 ARN 이 있으면 그 스택의 정보 화면, 없으면(v7 은 스택 ARN 을 모른다)
// 콘솔 리전의 스택 목록을 이름으로 거른 화면이다.
func stackConsoleURL(stackID *string, stackName, fallbackRegion string) string {
	home := func(region string) string {
		return "https://" + region + ".console.aws.amazon.com/cloudformation/home?region=" + region
	}
	if stackID != nil {
		if m := stackARN.FindStringSubmatch(*stackID); m != nil {
			return home(m[1]) + "#/stacks/stackinfo?stackId=" + javaURLEncode(*stackID)
		}
	}
	return home(fallbackRegion) + "#/stacks?filteringText=" + javaURLEncode(stackName) + "&filteringStatus=active&viewNested=true"
}

// javaURLEncode 는 Java URLEncoder.encode(UTF-8) 다. 글자·숫자와 . - * _ 는 그대로, 공백은 +, 나머지는 %XX(대문자).
func javaURLEncode(s string) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '.', c == '-', c == '*', c == '_':
			b.WriteByte(c)
		case c == ' ':
			b.WriteByte('+')
		default:
			b.WriteString("%" + strings.ToUpper(hex.EncodeToString([]byte{c})))
		}
	}
	return b.String()
}

// AWSConnectionResponse 는 Kotlin AwsConnectionResponse 다. accountId 가 있으면 연결됨, lastAccountId 만 있으면 해제됨,
// 둘 다 없으면 역할 ARN 을 기다리는 중이다.
type AWSConnectionResponse struct {
	ID              uuid.UUID `json:"id"`
	ExternalID      string    `json:"externalId"`
	AccountID       *string   `json:"accountId" doc:"역할을 맡아 확인한 계정. 아직이면(또는 연결을 해제했으면) null"`
	LastAccountID   *string   `json:"lastAccountId" doc:"연결을 해제하기 전 계정. 해제한 적이 없거나 다시 연결했으면 null"`
	AccessLevel     *string   `json:"accessLevel" enum:"full,limited" doc:"역할 ARN 과 함께 받은 권한 레벨. 연결되어 있지 않으면 null"`
	TemplatePath    string    `json:"templatePath" doc:"팀 값을 채운 CloudFormation 템플릿을 받는 API 경로"`
	CreateStackURL  string    `json:"createStackUrl" doc:"템플릿 파일을 올려 스택을 만드는 CloudFormation 콘솔 화면"`
	StackName       string    `json:"stackName"`
	StackConsoleURL *string   `json:"stackConsoleUrl" doc:"연결한(또는 해제한 뒤 지울) 스택을 이름으로 거른 콘솔 주소. 연결한 적이 없으면 null"`
	StackDeleted    *bool     `json:"stackDeleted" doc:"연결을 해제한 뒤 고객이 스택을 지웠는지. 연결되어 있거나, 해제한 적이 없거나, 확인하지 못했으면 null"`
}

func (s AWSSettings) connectionResponse(c store.TblAwsConnection, stackDeleted *bool) AWSConnectionResponse {
	stackName := s.stackNameFor(c.ExternalID)
	var console *string
	switch {
	case c.AccountID != nil:
		u := stackConsoleURL(c.StackID, stackName, s.ConsoleRegion)
		console = &u
	case c.LastAccountID != nil:
		u := stackConsoleURL(c.LastStackID, stackName, s.ConsoleRegion)
		console = &u
	}
	var level *string
	if c.AccountID != nil {
		level = &c.AccessLevel
	}
	return AWSConnectionResponse{ID: c.ID, ExternalID: c.ExternalID, AccountID: c.AccountID, LastAccountID: c.LastAccountID,
		AccessLevel: level, TemplatePath: "/clusters/aws/connections/" + c.ID.String() + "/template", CreateStackURL: s.createStackURL(),
		StackName: stackName, StackConsoleURL: console, StackDeleted: stackDeleted}
}

// AWSDisconnectionResponse 는 Kotlin AwsDisconnectionResponse 다.
type AWSDisconnectionResponse struct {
	StackConsoleURL string `json:"stackConsoleUrl" doc:"고객이 KukieAccess 스택을 지울 CloudFormation 콘솔 주소"`
	StackName       string `json:"stackName"`
}

// AWSInstallCodeResponse 는 Kotlin AwsInstallCodeResponse 다. 코드는 expiresAt 까지, 연결을 마칠 때까지 한 번만 쓴다.
type AWSInstallCodeResponse struct {
	Code          string           `json:"code" doc:"연결 코드. 명령에 이미 들어 있다"`
	Command       string           `json:"command" doc:"고객이 AWS CloudShell 에 붙여 넣을 한 줄 명령(bash)"`
	ExpiresAt     jsontime.Instant `json:"expiresAt" doc:"코드가 만료되는 때(UTC)"`
	CloudShellURL string           `json:"cloudShellUrl" doc:"명령을 붙여 넣을 AWS CloudShell 콘솔 주소(콘솔 리전)"`
	StackName     string           `json:"stackName" doc:"명령이 만들거나 고치는 스택 이름"`
}

// EKSCandidate 는 Kotlin EksClusterCandidateResponse 다.
type EKSCandidate struct {
	Name    string  `json:"name"`
	Region  string  `json:"region"`
	Status  string  `json:"status"`
	Version *string `json:"version"`
}

// AWSStackOptions 는 고객이 Kukie 화면에서 고른 템플릿 v7 파라미터다 (Kotlin AwsStackOptions). 값의 모양은 handler 가 확인했다.
type AWSStackOptions struct {
	AccessLevel       string
	AllowedNamespaces string
	GPUNodeControl    bool
	// GPUClusterPattern 은 적지 않았으면 nil 이다.
	GPUClusterPattern *string
}

// DefaultAllowedNamespaces 는 템플릿 v7 의 AllowedNamespaces 기본값이다.
const DefaultAllowedNamespaces = "kukie-*"

// AWSAccess 는 고객 AWS 계정의 KukieAccess 역할로 하는 일이다 (Kotlin EksAccessGateway 중 연결·등록이 쓰는 것). EKSTokens 가 맡는다.
type AWSAccess interface {
	// Verify 는 역할을 맡을 수 있는지만 본다. 역할을 다시 만들었을 수 있어 캐시된 세션을 버리고 새로 맡는다.
	Verify(ctx context.Context, t awsTarget) error
	// RoleExists 는 역할이 아직 있는지 캐시를 거치지 않고 맡아 본다. 거부되면 false, 그 밖의 오류는 그대로 준다.
	RoleExists(ctx context.Context, t awsTarget) (bool, error)
	ListClusters(ctx context.Context, t awsTarget, regions []string) ([]EKSCandidate, error)
	DescribeEndpoint(ctx context.Context, t awsTarget, region, clusterName string) (EKSEndpoint, error)
	RegisterSelf(ctx context.Context, t awsTarget, region, clusterName, namespace, accessLevel string) error
	SelfEntrySettled(ctx context.Context, t awsTarget, region, clusterName string) (bool, error)
	UnregisterSelf(ctx context.Context, t awsTarget, region, clusterName string, keepNamespaces []string, accessLevel string) error
	ChangeAccessLevel(ctx context.Context, t awsTarget, region, clusterName string, namespaces []string, accessLevel string) error
	NamespaceStatus(ctx context.Context, t awsTarget, region, clusterName string, endpoint EKSEndpoint, namespace string, waitForGrant bool) (NamespaceStatus, error)
}

// EKSEndpoint 는 EKS API 서버 주소와 CA 다 (Kotlin EksClusterEndpoint).
type EKSEndpoint struct{ Endpoint, CAData string }

// NamespaceStatus 는 Kotlin NamespaceStatus 다.
type NamespaceStatus string

// namespace 확인 결과
const (
	NamespaceExists  NamespaceStatus = "EXISTS"
	NamespaceMissing NamespaceStatus = "MISSING"
	// NamespaceGrantPending 은 401·403 만 받았고 403 이 섞였다. 인증은 됐고 막 붙인 정책이 아직 퍼지지 않았다.
	NamespaceGrantPending NamespaceStatus = "GRANT_PENDING"
	// NamespaceUnauthenticated 는 401 만 받았다. 막 만든 entry 가 퍼지지 않았거나, 스택을 다시 만들기 전의 옛 entry 다.
	NamespaceUnauthenticated NamespaceStatus = "UNAUTHENTICATED"
	NamespaceUnknown         NamespaceStatus = "UNKNOWN"
)

// AWSIssuer 는 템플릿에 채울 팀 발급자 주소를 준다 (oidc.Issuer).
type AWSIssuer interface {
	URL(teamID uuid.UUID) string
}

// AWSService 는 Kotlin 의 AWS 연결 서비스들(Start·Get·Disconnect·ConnectRole·템플릿·CloudShell 한 줄·EKS 후보·등록)이다.
// AWS 를 부르는 동안 DB 연결을 쥐지 않게 트랜잭션을 걸지 않는다 (Kotlin 과 같다).
type AWSService struct {
	db       *pgxpool.Pool
	logger   *slog.Logger
	cipher   *Cipher
	addrs    *AddressChecker
	access   AWSAccess
	issuer   AWSIssuer
	codes    installCodeStore
	settings AWSSettings
	now      func() time.Time
}

// NewAWSService 를 만든다.
func NewAWSService(db *pgxpool.Pool, logger *slog.Logger, cipher *Cipher, addrs *AddressChecker, access AWSAccess, issuer AWSIssuer,
	rdb *goredis.Client, settings AWSSettings) *AWSService {
	return &AWSService{db: db, logger: logger, cipher: cipher, addrs: addrs, access: access, issuer: issuer,
		codes: installCodeStore{rdb: rdb, prefix: "aws-install-code:"}, settings: settings, now: func() time.Time { return time.Now().UTC() }}
}

// writableConnection 은 Kotlin ClusterPermission.requireWritableAwsConnection 이다. 없으면 404, 팀 관리자가 아니면 403.
func writableConnection(ctx context.Context, q *store.Queries, connectionID, userID uuid.UUID) (store.TblAwsConnection, error) {
	c, err := q.GetAwsConnection(ctx, connectionID)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrAWSConnectionNotStarted
	}
	if err != nil {
		return c, err
	}
	return c, team.RequireAdmin(ctx, q, c.TeamID, userID)
}

// requireAccount 는 연결된 계정과 다른 계정으로 EKS 를 찾거나 등록하지 못하게 한다. 아직 모르는 계정(v1 직접 입력)은 받는다.
func requireAccount(c store.TblAwsConnection, accountID string) error {
	if c.AccountID != nil && *c.AccountID != accountID {
		return ErrAWSAccountMismatch
	}
	return nil
}

func newExternalID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return externalIDPrefix + hex.EncodeToString(b)
}

// Start 는 Kotlin StartAwsConnectionService 다. 아직 역할 ARN 을 받지 못한 연결이 있으면 그 연결을 다시 준다.
func (s *AWSService) Start(ctx context.Context, userID, teamID uuid.UUID) (AWSConnectionResponse, error) {
	q := store.New(s.db)
	if err := team.RequireAdmin(ctx, q, teamID, userID); err != nil {
		return AWSConnectionResponse{}, err
	}
	// 동시에 누르면 기다리는 연결이 둘 생길 수 있다. 둘 다 다음 [계정 추가] 에서 다시 쓰여 막지 않는다 (Kotlin 과 같다)
	c, err := q.FirstPendingAwsConnection(ctx, teamID)
	if errors.Is(err, pgx.ErrNoRows) {
		c, err = q.CreateAwsConnection(ctx, store.CreateAwsConnectionParams{ID: uuid.Must(uuid.NewV7()), TeamID: teamID,
			ExternalID: newExternalID(), CreatedBy: userID, CreatedAt: s.now()})
	}
	if err != nil {
		return AWSConnectionResponse{}, err
	}
	return s.settings.connectionResponse(c, nil), nil
}

// List 는 Kotlin GetAwsConnectionsService 다. 해제한 연결은 고객이 스택을 지웠는지 역할을 맡아 보고 알려 준다.
func (s *AWSService) List(ctx context.Context, userID, teamID uuid.UUID) ([]AWSConnectionResponse, error) {
	q := store.New(s.db)
	if err := team.RequireAdmin(ctx, q, teamID, userID); err != nil {
		return nil, err
	}
	cs, err := q.ListAwsConnectionsByTeam(ctx, teamID)
	if err != nil {
		return nil, err
	}
	out := make([]AWSConnectionResponse, 0, len(cs))
	for _, c := range cs {
		var deleted *bool
		if c.AccountID == nil {
			if deleted, err = s.stackDeleted(ctx, q, c); err != nil {
				return nil, err
			}
		}
		out = append(out, s.settings.connectionResponse(c, deleted))
	}
	return out, nil
}

// stackDeleted 는 해제한 스택이 지워졌는지다. 확인한 적이 있으면 AWS 에 다시 묻지 않고, 모르면(스로틀링·네트워크 오류) nil.
func (s *AWSService) stackDeleted(ctx context.Context, q *store.Queries, c store.TblAwsConnection) (*bool, error) {
	yes, no := true, false
	if c.LastStackDeletedAt != nil {
		return &yes, nil
	}
	if c.LastAccountID == nil {
		return nil, nil
	}
	exists, err := s.access.RoleExists(ctx, awsTarget{accountID: *c.LastAccountID, externalID: c.ExternalID})
	if err != nil {
		s.logger.WarnContext(ctx, "해제한 스택의 역할을 확인하지 못했습니다", "team", c.TeamID, "reason", reasonOf(err))
		return nil, nil
	}
	if exists {
		return &no, nil
	}
	// 그 사이 다시 연결됐으면 적지 않는다. 이번 응답은 확인한 그대로 준다
	at := s.now()
	if err := q.MarkAwsLastStackDeleted(ctx, store.MarkAwsLastStackDeletedParams{ID: c.ID, LastAccountID: c.LastAccountID, LastStackDeletedAt: &at}); err != nil {
		return nil, err
	}
	return &yes, nil
}

// Disconnect 는 Kotlin DisconnectAwsConnectionService 다. Kukie 는 고객 스택을 지울 권한이 없어 우리 쪽만 정리하고,
// 고객이 스택을 지울 콘솔 주소를 돌려준다. 등록한 클러스터와 ExternalId 는 남긴다.
func (s *AWSService) Disconnect(ctx context.Context, userID, connectionID uuid.UUID) (AWSDisconnectionResponse, error) {
	q := store.New(s.db)
	c, err := writableConnection(ctx, q, connectionID, userID)
	if err != nil {
		return AWSDisconnectionResponse{}, err
	}
	stackName := s.settings.stackNameFor(c.ExternalID)
	console := stackConsoleURL(c.StackID, stackName, s.settings.ConsoleRegion)

	if err := s.releaseEKSAccess(ctx, q, c); err != nil {
		return AWSDisconnectionResponse{}, err
	}
	// 정리와 저장 사이에 역할 ARN 붙여 넣기가 끼어들면 붙인 entry 와 달리 연결이 비워진다. 창이 짧아 받아들인다 (Kotlin 과 같다)
	if c.AccountID != nil {
		c.LastAccountID, c.LastStackID, c.LastStackDeletedAt = c.AccountID, c.StackID, nil
	}
	c.AccountID, c.ConnectedAt, c.StackID = nil, nil, nil
	if _, err := s.save(ctx, q, c); err != nil {
		return AWSDisconnectionResponse{}, err
	}
	return AWSDisconnectionResponse{StackConsoleURL: console, StackName: stackName}, nil
}

// releaseEKSAccess 는 이 연결(ExternalId)로 등록한 팀의 EKS 마다 access entry 를 한 번씩 지운다. 정리하지 못해도 해제는 막지 않는다.
func (s *AWSService) releaseEKSAccess(ctx context.Context, q *store.Queries, c store.TblAwsConnection) error {
	clusters, err := q.ListClustersByTeamAndProvider(ctx, store.ListClustersByTeamAndProviderParams{TeamID: c.TeamID, Provider: "EKS"})
	if err != nil {
		return err
	}
	var done []eksCredential
	for _, cl := range clusters {
		cred, ok := s.credentialOf(ctx, cl)
		if !ok || cred.target.externalID != c.ExternalID || slices.Contains(done, cred) {
			continue
		}
		done = append(done, cred)
		if err := s.access.UnregisterSelf(ctx, cred.target, cred.region, cred.clusterName, nil, c.AccessLevel); err != nil {
			// 역할 없음·권한 없음, AWS SDK 오류 — 어느 쪽이든 해제는 계속한다
			s.logger.WarnContext(ctx, "EKS access entry 를 정리하지 못했습니다", "region", cred.region, "cluster", cred.clusterName, "reason", reasonOf(err))
		}
	}
	return nil
}

func (s *AWSService) credentialOf(ctx context.Context, cl store.TblCluster) (eksCredential, bool) {
	stored, err := s.cipher.Decrypt(cl.Credential)
	if err == nil {
		var cred eksCredential
		if cred, err = eksCredentialOf(stored); err == nil {
			return cred, true
		}
	}
	s.logger.WarnContext(ctx, "EKS 클러스터 연결 정보를 읽지 못했습니다", "cluster", cl.ID, "reason", reasonOf(err))
	return eksCredential{}, false
}

// save 는 Kotlin awsConnectionRepository.save 다. 읽어 둔 값을 통째로 쓴다.
func (s *AWSService) save(ctx context.Context, q *store.Queries, c store.TblAwsConnection) (store.TblAwsConnection, error) {
	return q.SaveAwsConnection(ctx, store.SaveAwsConnectionParams{ID: c.ID, AccountID: c.AccountID, ConnectedAt: c.ConnectedAt,
		StackID: c.StackID, LastAccountID: c.LastAccountID, LastStackID: c.LastStackID, LastStackDeletedAt: c.LastStackDeletedAt,
		AccessLevel: c.AccessLevel, GpuNodeControl: c.GpuNodeControl, GpuClusterPattern: c.GpuClusterPattern, UpdatedAt: s.now()})
}

// templateDefaults 는 Kotlin AwsAccessTemplateRenderer.render 의 값이다. options 가 없으면 발급자 주소·sub·ExternalId 만 채운다.
func (s *AWSService) render(ctx context.Context, c store.TblAwsConnection, options *AWSStackOptions) (string, error) {
	defaults := map[string]string{
		awsParamIssuerURL:  s.issuer.URL(c.TeamID),
		awsParamSubject:    oidc.Subject(c.TeamID),
		awsParamExternalID: c.ExternalID,
	}
	if options != nil {
		defaults[awsParamAccessLevel] = options.AccessLevel
		defaults[awsParamAllowedNamespaces] = options.AllowedNamespaces
		defaults[awsParamGPUNodeControl] = strconv.FormatBool(options.GPUNodeControl)
		defaults[awsParamGPUClusterPattern] = ""
		if options.GPUClusterPattern != nil {
			defaults[awsParamGPUClusterPattern] = *options.GPUClusterPattern
		}
	}
	body, err := fillAWSTemplate(awsAccessTemplateV7, defaults)
	if err != nil {
		s.logger.WarnContext(ctx, "AWS 연결 템플릿에 팀 값을 채우지 못했습니다", "reason", err.Error())
		return "", ErrAWSTemplateNotReady
	}
	return body, nil
}

// Template 은 Kotlin GetAwsAccessTemplateService 다. 파일 이름과 본문을 준다.
func (s *AWSService) Template(ctx context.Context, userID, connectionID uuid.UUID, options *AWSStackOptions) (string, string, error) {
	c, err := writableConnection(ctx, store.New(s.db), connectionID, userID)
	if err != nil {
		return "", "", err
	}
	body, err := s.render(ctx, c, options)
	return s.settings.stackNameFor(c.ExternalID) + ".yaml", body, err
}

// awsTicket 은 CloudShell 한 줄 연결 코드 한 장이다 (Kotlin AwsInstallTicket).
type awsTicket struct {
	ConnectionID, IssuedBy uuid.UUID
	Options                AWSStackOptions
}

func (t awsTicket) owner() string { return "connection:" + t.ConnectionID.String() }

// fields 는 Kotlin RedisAwsInstallCodeRepository 와 같은 칸 이름이다.
func (t awsTicket) fields() map[string]string {
	f := map[string]string{"connectionId": t.ConnectionID.String(), "issuedBy": t.IssuedBy.String(), "accessLevel": t.Options.AccessLevel,
		"allowedNamespaces": t.Options.AllowedNamespaces, "gpuNodeControl": strconv.FormatBool(t.Options.GPUNodeControl)}
	if t.Options.GPUClusterPattern != nil {
		f["gpuClusterPattern"] = *t.Options.GPUClusterPattern
	}
	return f
}

// awsTicketOf 는 칸을 읽는다. 만료되며 일부 칸만 남았거나 형식이 바뀐 옛 값이면 false.
func awsTicketOf(f map[string]string) (awsTicket, bool) {
	connectionID, err1 := uuid.Parse(f["connectionId"])
	issuedBy, err2 := uuid.Parse(f["issuedBy"])
	level, ok := f["accessLevel"]
	allowed, hasAllowed := f["allowedNamespaces"]
	gpu := f["gpuNodeControl"]
	if err1 != nil || err2 != nil || !ok || (level != AccessFull && level != AccessLimited) || !hasAllowed || (gpu != "true" && gpu != "false") {
		return awsTicket{}, false
	}
	t := awsTicket{ConnectionID: connectionID, IssuedBy: issuedBy, Options: AWSStackOptions{AccessLevel: level, AllowedNamespaces: allowed, GPUNodeControl: gpu == "true"}}
	if p, ok := f["gpuClusterPattern"]; ok {
		t.Options.GPUClusterPattern = &p
	}
	return t, true
}

// IssueInstallCode 는 Kotlin IssueAwsInstallCodeService 다. 같은 연결에 다시 만들면 앞 코드는 못 쓴다.
func (s *AWSService) IssueInstallCode(ctx context.Context, userID, connectionID uuid.UUID, options AWSStackOptions) (AWSInstallCodeResponse, error) {
	c, err := writableConnection(ctx, store.New(s.db), connectionID, userID)
	if err != nil {
		return AWSInstallCodeResponse{}, err
	}
	code := NewInstallCode()
	t := awsTicket{ConnectionID: c.ID, IssuedBy: userID, Options: options}
	if err := s.codes.replace(ctx, HashInstallCode(code), t.owner(), t.fields(), InstallCodeTTL); err != nil {
		return AWSInstallCodeResponse{}, err
	}
	stackName := s.settings.stackNameFor(c.ExternalID)
	region := s.settings.ConsoleRegion
	return AWSInstallCodeResponse{Code: code, Command: s.shellCommand(code, stackName, region), ExpiresAt: jsontime.InstantAt(s.now().Add(InstallCodeTTL)),
		CloudShellURL: "https://" + region + ".console.aws.amazon.com/cloudshell/home?region=" + region, StackName: stackName}, nil
}

// shellCommand 는 CloudShell(bash, AWS CLI v2, curl) 한 줄이다 (Kotlin shellCommand 와 글자까지 같다).
// 스택이 이미 있으면 deploy 가 고치고, 방금 만든 역할을 아직 맡을 수 없으면 서버가 503 을 주어 curl 이 5초마다 다시 부른다.
func (s *AWSService) shellCommand(code, stackName, region string) string {
	base := strings.TrimRight(s.settings.WebAppURL, "/") + publicAPIPrefix + "/aws/install/" + code
	file := stackName + ".yaml"
	accountJSON := `"{\"accountId\":\"$(aws sts get-caller-identity --query Account --output text)\"}"`
	return strings.Join([]string{
		"curl -fsS -o " + file + " '" + base + "/template'",
		"aws cloudformation deploy --region " + region + " --stack-name " + stackName + " --template-file " + file +
			" --capabilities CAPABILITY_NAMED_IAM --no-fail-on-empty-changeset",
		"curl -sS --fail-with-body --retry " + strconv.Itoa(installRetries) + " --retry-delay " + strconv.Itoa(installRetryDelay) +
			" -H 'Content-Type: application/json' -d " + accountJSON + " '" + base + "/complete'",
	}, " && ")
}

func (s *AWSService) ticket(ctx context.Context, code string) (awsTicket, error) {
	fields, err := findInstallCode(ctx, s.codes, code)
	if err != nil {
		return awsTicket{}, err
	}
	t, ok := awsTicketOf(fields)
	if !ok {
		return awsTicket{}, ErrAWSInstallCodeNotFound
	}
	return t, nil
}

func (s *AWSService) ticketConnection(ctx context.Context, t awsTicket) (store.TblAwsConnection, error) {
	c, err := store.New(s.db).GetAwsConnection(ctx, t.ConnectionID)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrAWSInstallCodeNotFound
	}
	return c, err
}

// InstallTemplate 은 Kotlin GetAwsInstallTemplateService 다. 코드는 쓰지 않는다(연결을 마칠 때 쓴다).
func (s *AWSService) InstallTemplate(ctx context.Context, code string) (string, error) {
	t, err := s.ticket(ctx, code)
	if err != nil {
		return "", err
	}
	c, err := s.ticketConnection(ctx, t)
	if err != nil {
		return "", err
	}
	return s.render(ctx, c, &t.Options)
}

// CompleteInstall 은 Kotlin CompleteAwsInstallService 다. 코드를 만든 팀 관리자의 이름으로 역할 붙여 넣기와 똑같이 연결한다.
// 성공하면 코드를 지운다. 실패하면 코드는 남아 같은 명령을 다시 돌릴 수 있다.
func (s *AWSService) CompleteInstall(ctx context.Context, code, accountID string) (string, error) {
	t, err := s.ticket(ctx, code)
	if err != nil {
		return "", err
	}
	hash := HashInstallCode(code)
	// 시도마다 고객 계정의 STS 를 부르므로 한 코드로 끝없이 부르지 못하게 한다
	n, err := s.codes.countAttempt(ctx, hash, InstallCodeTTL)
	if err != nil {
		return "", err
	}
	if n > InstallCodeMaxAttempts {
		return "", ErrAWSInstallTooManyTries
	}
	c, err := s.ticketConnection(ctx, t)
	if err != nil {
		return "", err
	}
	if _, err := s.ConnectRole(ctx, ConnectRoleInput{UserID: t.IssuedBy, ConnectionID: c.ID,
		RoleARN: "arn:aws:iam::" + accountID + ":role/" + eksRoleNamePrefix + c.ExternalID, AccessLevel: t.Options.AccessLevel,
		GPUNodeControl: t.Options.GPUNodeControl, GPUClusterPattern: t.Options.GPUClusterPattern}); err != nil {
		return "", err
	}
	if err := s.codes.delete(ctx, hash, t.owner()); err != nil {
		return "", err
	}
	return "Kukie: AWS 계정 " + accountID + " 을(를) 연결했습니다. Kukie 화면으로 돌아가 EKS 클러스터를 고르세요.", nil
}

// ConnectRoleInput 은 Kotlin ConnectAwsRoleCommand 다.
type ConnectRoleInput struct {
	UserID, ConnectionID uuid.UUID
	RoleARN, AccessLevel string
	GPUNodeControl       bool
	GPUClusterPattern    *string
}

// 경로가 붙은 역할(role/path/name)은 템플릿이 만들지 않으므로 받지 않는다
var roleARN = regexp.MustCompile(`^arn:aws:iam::(\d{12}):role/([\w+=,.@-]+)$`)

// gpuClusterPatternAllowed 는 템플릿의 GpuClusterPattern AllowedPattern·MaxLength 와 같다 (Kotlin GpuClusterPattern.parse).
var gpuClusterPatternAllowed = regexp.MustCompile(`^[-_*?0-9A-Za-z]{1,100}$`)

// ConnectRole 은 Kotlin ConnectAwsRoleService 다. 역할 ARN 의 역할을 Kukie OIDC 토큰으로 실제로 맡아 본 뒤에만 계정을 저장한다.
// 이미 연결된 연결이면 스택 업데이트(레벨 변경)로 보고 등록한 EKS 의 정책을 바꾸고, 아니면 access entry 를 다시 붙인다.
func (s *AWSService) ConnectRole(ctx context.Context, in ConnectRoleInput) (AWSConnectionResponse, error) {
	q := store.New(s.db)
	c, err := writableConnection(ctx, q, in.ConnectionID, in.UserID)
	if err != nil {
		return AWSConnectionResponse{}, err
	}
	m := roleARN.FindStringSubmatch(strings.TrimSpace(in.RoleARN))
	if m == nil || m[2] != eksRoleNamePrefix+c.ExternalID {
		return AWSConnectionResponse{}, ErrAWSRoleARNMismatch
	}
	accountID := m[1]
	// 해제한 연결은 같은 계정으로만 다시 연결한다(다른 계정은 [계정 추가] 로 새 ExternalId 를 받는다)
	linked := c.AccountID
	if linked == nil {
		linked = c.LastAccountID
	}
	if linked != nil && *linked != accountID {
		return AWSConnectionResponse{}, ErrAWSAccountMismatch
	}
	taken, err := q.ExistsAwsAccountInOtherConnection(ctx, store.ExistsAwsAccountInOtherConnectionParams{TeamID: c.TeamID, AccountID: &accountID, ID: c.ID})
	if err != nil {
		return AWSConnectionResponse{}, err
	}
	if taken {
		return AWSConnectionResponse{}, ErrAWSAccountAlreadyConnected
	}
	if err := s.access.Verify(ctx, awsTarget{accountID: accountID, externalID: c.ExternalID}); err != nil {
		return AWSConnectionResponse{}, err
	}

	wasConnected := c.AccountID != nil
	now := s.now()
	var pattern *string
	if p := in.GPUClusterPattern; p != nil && !isBlank(*p) && gpuClusterPatternAllowed.MatchString(*p) {
		pattern = p
	}
	c.AccountID, c.AccessLevel, c.GpuNodeControl, c.GpuClusterPattern = &accountID, in.AccessLevel, in.GPUNodeControl, pattern
	c.ConnectedAt, c.StackID, c.LastAccountID, c.LastStackID, c.LastStackDeletedAt = &now, nil, nil, nil, nil
	saved, err := s.save(ctx, q, c)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == awsAccountUnique {
			// 같은 계정의 다른 연결과 동시에 들어와 (team_id, account_id) unique 에 걸렸다
			return AWSConnectionResponse{}, ErrAWSAccountAlreadyConnected
		}
		return AWSConnectionResponse{}, err
	}
	if wasConnected {
		err = s.changeAccessLevel(ctx, q, saved, accountID)
	} else {
		err = s.reattachEKSAccess(ctx, q, saved, accountID)
	}
	if err != nil {
		return AWSConnectionResponse{}, err
	}
	return s.settings.connectionResponse(saved, nil), nil
}

// eksGroup 은 같은 EKS(계정·ExternalId·리전·이름이 같다)로 등록한 팀의 클러스터들이다.
type eksGroup struct {
	cred     eksCredential
	clusters []store.TblCluster
}

// eksClustersOf 는 이 연결(계정·ExternalId)로 등록한 팀의 EKS 클러스터를 EKS 하나씩, 처음 나온 순서로 묶는다.
func (s *AWSService) eksClustersOf(ctx context.Context, q *store.Queries, c store.TblAwsConnection, accountID string) ([]eksGroup, error) {
	clusters, err := q.ListClustersByTeamAndProvider(ctx, store.ListClustersByTeamAndProviderParams{TeamID: c.TeamID, Provider: "EKS"})
	if err != nil {
		return nil, err
	}
	var groups []eksGroup
	for _, cl := range clusters {
		cred, ok := s.credentialOf(ctx, cl)
		if !ok || cred.target.accountID != accountID || cred.target.externalID != c.ExternalID {
			continue
		}
		i := slices.IndexFunc(groups, func(g eksGroup) bool { return g.cred == cred })
		if i < 0 {
			groups = append(groups, eksGroup{cred: cred})
			i = len(groups) - 1
		}
		groups[i].clusters = append(groups[i].clusters, cl)
	}
	return groups, nil
}

// reattachEKSAccess 는 스택을 다시 만든 경우다. 등록해 둔 EKS 마다 옛 access entry 를 지웠다가 연결의 레벨로 다시 붙인다.
// 못 붙여도 연결은 성공으로 둔다 — 그 클러스터는 연결할 때 오류가 나고, 지우고 다시 등록하면 된다.
func (s *AWSService) reattachEKSAccess(ctx context.Context, q *store.Queries, c store.TblAwsConnection, accountID string) error {
	groups, err := s.eksClustersOf(ctx, q, c, accountID)
	if err != nil {
		return err
	}
	level := c.AccessLevel
	for _, g := range groups {
		err := s.applyAccessLevel(ctx, q, g, level, func() error {
			// 연결 해제가 이미 지웠으면 템플릿 조건 때문에 거부된다. 그래도 다시 붙여야 하므로 넘어간다
			if err := s.access.UnregisterSelf(ctx, g.cred.target, g.cred.region, g.cred.clusterName, nil, level); err != nil {
				s.logger.WarnContext(ctx, "옛 access entry 를 지우지 못했지만 다시 붙입니다", "region", g.cred.region, "cluster", g.cred.clusterName, "reason", reasonOf(err))
			}
			var seen []string
			for _, cl := range g.clusters {
				if slices.Contains(seen, cl.DefaultNamespace) {
					continue
				}
				seen = append(seen, cl.DefaultNamespace)
				if err := s.access.RegisterSelf(ctx, g.cred.target, g.cred.region, g.cred.clusterName, cl.DefaultNamespace, level); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// changeAccessLevel 은 스택 업데이트로 AccessLevel 이 바뀌었으면 그 계정에 등록된 EKS 마다 정책을 바꿔 붙인다.
// 레벨이 그대로여도 지난번에 못 바꾼 EKS 는 다시 해 본다. 한 EKS 가 실패해도 나머지는 계속한다.
func (s *AWSService) changeAccessLevel(ctx context.Context, q *store.Queries, c store.TblAwsConnection, accountID string) error {
	groups, err := s.eksClustersOf(ctx, q, c, accountID)
	if err != nil {
		return err
	}
	level := c.AccessLevel
	for _, g := range groups {
		if !slices.ContainsFunc(g.clusters, func(cl store.TblCluster) bool {
			return cl.AccessLevel == nil || *cl.AccessLevel != level || cl.AccessLevelFailedAt != nil
		}) {
			continue
		}
		err := s.applyAccessLevel(ctx, q, g, level, func() error {
			return s.access.ChangeAccessLevel(ctx, g.cred.target, g.cred.region, g.cred.clusterName, namespacesOf(g.clusters), level)
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func namespacesOf(clusters []store.TblCluster) []string {
	var out []string
	for _, cl := range clusters {
		if !slices.Contains(out, cl.DefaultNamespace) {
			out = append(out, cl.DefaultNamespace)
		}
	}
	return out
}

// applyAccessLevel 은 붙이기에 성공하면 그 EKS 의 클러스터들에 레벨을 적고, 실패하면 실패한 때를 남긴다(레벨은 그대로).
// 돌려주는 오류는 DB 오류뿐이다.
func (s *AWSService) applyAccessLevel(ctx context.Context, q *store.Queries, g eksGroup, level string, attach func() error) error {
	ids := make([]uuid.UUID, 0, len(g.clusters))
	for _, cl := range g.clusters {
		ids = append(ids, cl.ID)
	}
	if err := attach(); err != nil {
		s.logger.WarnContext(ctx, "EKS 에 권한 레벨을 붙이지 못했습니다", "region", g.cred.region, "cluster", g.cred.clusterName, "level", level, "reason", reasonOf(err))
		at := s.now()
		return q.MarkClusterAccessLevelFailed(ctx, store.MarkClusterAccessLevelFailedParams{At: &at, Ids: ids})
	}
	return q.RecordClusterAccessLevel(ctx, store.RecordClusterAccessLevelParams{AccessLevel: &level, Ids: ids})
}

// Candidates 는 Kotlin GetEksCandidatesService 다. 설정한 리전들의 EKS 클러스터를 준다.
func (s *AWSService) Candidates(ctx context.Context, userID, connectionID uuid.UUID, accountID string) ([]EKSCandidate, error) {
	c, err := writableConnection(ctx, store.New(s.db), connectionID, userID)
	if err != nil {
		return nil, err
	}
	if err := requireAccount(c, accountID); err != nil {
		return nil, err
	}
	return s.access.ListClusters(ctx, awsTarget{accountID: accountID, externalID: c.ExternalID}, s.settings.Regions)
}

// RegisterEKSInput 은 Kotlin RegisterEksClusterCommand 다. 문자열은 handler 가 이미 다듬었다.
type RegisterEKSInput struct {
	UserID, ConnectionID                            uuid.UUID
	AccountID, Region, ClusterName, Namespace, Name string
}

// RegisterEKS 는 Kotlin RegisterEksClusterService 다. 역할 자신을 access entry 로 붙이고 namespace 가 있는지 본 뒤 등록한다.
func (s *AWSService) RegisterEKS(ctx context.Context, in RegisterEKSInput) (ClusterResponse, error) {
	q := store.New(s.db)
	c, err := writableConnection(ctx, q, in.ConnectionID, in.UserID)
	if err != nil {
		return ClusterResponse{}, err
	}
	if err := requireAccount(c, in.AccountID); err != nil {
		return ClusterResponse{}, err
	}
	if !slices.Contains(s.settings.Regions, in.Region) {
		return ClusterResponse{}, ErrAWSRegionNotSupported
	}
	if !NamespaceAllowed(in.Namespace) {
		return ClusterResponse{}, ErrInvalidNamespace
	}
	// 고객 계정에 권한을 붙인 뒤 이름 중복으로 저장이 실패하면 권한만 남으므로 먼저 확인한다.
	// 동시 등록이 이 검사를 함께 통과하는 경우는 아래 저장의 unique 제약이 막는다.
	taken, err := q.ExistsClusterName(ctx, store.ExistsClusterNameParams{TeamID: c.TeamID, Name: in.Name})
	if err != nil {
		return ClusterResponse{}, err
	}
	if taken {
		return ClusterResponse{}, ErrNameTaken
	}
	cred := eksCredential{target: awsTarget{accountID: in.AccountID, externalID: c.ExternalID}, region: in.Region, clusterName: in.ClusterName}

	endpoint, err := s.access.DescribeEndpoint(ctx, cred.target, in.Region, in.ClusterName)
	if err != nil {
		return ClusterResponse{}, err
	}
	if reason := s.addrs.Rejection(ctx, endpoint.Endpoint); reason != "" {
		return ClusterResponse{}, errEKSEndpointRejected(reason)
	}
	registered, err := q.ExistsOtherClusterTarget(ctx, store.ExistsOtherClusterTargetParams{TeamID: c.TeamID, ApiServer: endpoint.Endpoint,
		DefaultNamespace: in.Namespace, ID: uuid.Nil})
	if err != nil {
		return ClusterResponse{}, err
	}
	if registered {
		return ClusterResponse{}, ErrAlreadyRegistered
	}
	level := c.AccessLevel
	if err := s.attach(ctx, cred, in.Namespace, level); err != nil {
		return ClusterResponse{}, err
	}
	status, err := s.access.NamespaceStatus(ctx, cred.target, cred.region, cred.clusterName, endpoint, in.Namespace, true)
	if err != nil {
		return ClusterResponse{}, err
	}
	s.logger.InfoContext(ctx, "EKS namespace 확인", "status", status)
	if status == NamespaceUnauthenticated {
		renewed, err := s.renewStaleEntry(ctx, q, c.TeamID, cred, in.Namespace, level)
		if err != nil {
			return ClusterResponse{}, err
		}
		if renewed {
			if status, err = s.access.NamespaceStatus(ctx, cred.target, cred.region, cred.clusterName, endpoint, in.Namespace, true); err != nil {
				return ClusterResponse{}, err
			}
			s.logger.InfoContext(ctx, "EKS access entry 를 다시 만든 뒤 namespace 확인", "status", status)
		}
	}
	switch status {
	case NamespaceMissing:
		s.releaseNamespace(ctx, q, c.TeamID, cred, level)
		return ClusterResponse{}, errNamespaceNotFound(in.Namespace)
	case NamespaceGrantPending, NamespaceUnauthenticated:
		// 권한을 거두면 다시 부를 때 또 처음부터 퍼지기를 기다려야 하므로 남겨 둔다
		return ClusterResponse{}, ErrNamespaceGrantPending
	}

	sealed, err := s.cipher.Encrypt(cred.toMap())
	if err != nil {
		return ClusterResponse{}, err
	}
	ca := endpoint.CAData
	cl, err := q.CreateEksCluster(ctx, store.CreateEksClusterParams{ID: uuid.Must(uuid.NewV7()), TeamID: c.TeamID, RegisteredBy: in.UserID,
		Name: in.Name, ApiServer: endpoint.Endpoint, CaData: &ca, Credential: sealed, ContextName: in.ClusterName,
		DefaultNamespace: in.Namespace, Fingerprint: Fingerprint(endpoint.Endpoint, &ca), AccessLevel: &level, CreatedAt: s.now()})
	if err != nil {
		return ClusterResponse{}, uniqueToDomain(err)
	}
	return response(cl), nil
}

func (s *AWSService) attach(ctx context.Context, cred eksCredential, namespace, level string) error {
	err := s.access.RegisterSelf(ctx, cred.target, cred.region, cred.clusterName, namespace, level)
	if errors.Is(err, ErrEKSAccessDenied) && level == AccessLimited {
		return ErrEKSNamespaceNotAllowed
	}
	return err
}

// registeredOn 은 같은 팀이 같은 EKS 로 등록해 둔 namespace 들이다 (Kotlin EksNamespaces.registeredOn).
func (s *AWSService) registeredOn(ctx context.Context, q *store.Queries, teamID uuid.UUID, cred eksCredential) ([]string, error) {
	clusters, err := q.ListClustersByTeamAndProvider(ctx, store.ListClustersByTeamAndProviderParams{TeamID: teamID, Provider: "EKS"})
	if err != nil {
		return nil, err
	}
	var out []string
	for _, cl := range clusters {
		stored, err := s.cipher.Decrypt(cl.Credential)
		if err != nil {
			return nil, err
		}
		other, err := eksCredentialOf(stored)
		if err != nil {
			return nil, err
		}
		if other == cred && !slices.Contains(out, cl.DefaultNamespace) {
			out = append(out, cl.DefaultNamespace)
		}
	}
	return out, nil
}

// renewStaleEntry 는 스택을 다시 만들어 새 역할이 인증되지 않는 옛 entry 를 지우고 다시 만든다. 다시 만들었으면 true.
// 같은 entry 를 쓰는 EKS 의 다른 namespace 도 다시 붙인다. 퍼지는 동안 다시 불러도 selfEntrySettled 가 막아 또 지우지 않는다.
// 지우기까지의 실패는 남기고 false, 다시 붙이기의 실패는 그대로 준다 (Kotlin 과 같다).
func (s *AWSService) renewStaleEntry(ctx context.Context, q *store.Queries, teamID uuid.UUID, cred eksCredential, namespace, level string) (bool, error) {
	settled, err := s.access.SelfEntrySettled(ctx, cred.target, cred.region, cred.clusterName)
	var others []string
	if err == nil && settled {
		if others, err = s.registeredOn(ctx, q, teamID, cred); err == nil {
			others = slices.DeleteFunc(others, func(ns string) bool { return ns == namespace })
			err = s.access.UnregisterSelf(ctx, cred.target, cred.region, cred.clusterName, nil, level)
		}
	}
	if err != nil {
		s.logger.WarnContext(ctx, "옛 access entry 를 지우지 못했습니다", "team", teamID, "reason", reasonOf(err))
		return false, nil
	}
	if !settled {
		return false, nil
	}
	if err := s.attach(ctx, cred, namespace, level); err != nil {
		return false, err
	}
	for _, other := range others {
		if err := s.access.RegisterSelf(ctx, cred.target, cred.region, cred.clusterName, other, level); err != nil {
			s.logger.WarnContext(ctx, "같은 EKS 의 다른 namespace 를 다시 붙이지 못했습니다", "team", teamID, "reason", reasonOf(err))
		}
	}
	return true, nil
}

// releaseNamespace 는 없는 namespace 에 붙인 권한을 거둔다. 실패해도 등록 거부는 그대로 알린다.
func (s *AWSService) releaseNamespace(ctx context.Context, q *store.Queries, teamID uuid.UUID, cred eksCredential, level string) {
	keep, err := s.registeredOn(ctx, q, teamID, cred)
	if err == nil {
		err = s.access.UnregisterSelf(ctx, cred.target, cred.region, cred.clusterName, keep, level)
	}
	if err != nil {
		s.logger.WarnContext(ctx, "없는 namespace 의 권한을 거두지 못했습니다", "team", teamID, "reason", reasonOf(err))
	}
}

// toMap 은 EKS 클러스터가 credential 칸에 암호화해 두는 값이다 (Kotlin EksCredential.toMap).
func (c eksCredential) toMap() map[string]string {
	return map[string]string{"type": "eks", "accountId": c.target.accountID, "externalId": c.target.externalID, "region": c.region, "clusterName": c.clusterName}
}

// reasonOf 는 로그에 남길 오류 종류다 (Kotlin exception.javaClass.simpleName 처럼 값이 아닌 종류만).
func reasonOf(err error) string {
	var appErr *apperr.Error
	if errors.As(err, &appErr) {
		return appErr.Code
	}
	if err == nil {
		return ""
	}
	return err.Error()
}
