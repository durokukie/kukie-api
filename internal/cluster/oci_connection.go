package cluster

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	goredis "github.com/redis/go-redis/v9"

	"github.com/durokukie/kukie-api/internal/apperr"
	"github.com/durokukie/kukie-api/internal/jsontime"
	"github.com/durokukie/kukie-api/internal/store"
	"github.com/durokukie/kukie-api/internal/team"
)

// Oracle 계정 연결 오류 (Kotlin ClusterErrorCode)
var (
	ErrOCIInstallCodeNotFound = apperr.New(http.StatusNotFound, "OCI_INSTALL_CODE_NOT_FOUND",
		"연결 코드가 없거나 만료되었습니다. Kukie 화면에서 명령을 다시 만들어 주세요.")
	ErrOCIInstallTooManyAttempts = apperr.New(http.StatusTooManyRequests, "OCI_INSTALL_TOO_MANY_ATTEMPTS",
		"이 연결 코드로 너무 많이 시도했습니다. Kukie 화면에서 명령을 다시 만들어 주세요.")
	ErrOKERegionNotSubscribed = apperr.New(http.StatusBadRequest, "OKE_REGION_NOT_SUBSCRIBED",
		"이 Oracle 계정이 구독하지 않은 리전입니다. 새 리전을 구독했다면 연결 명령을 다시 실행해 주세요.")
	ErrOKEAccessPending = apperr.New(http.StatusConflict, "OKE_ACCESS_PENDING",
		"클러스터가 아직 Kukie 의 Oracle 권한을 받지 않았습니다. IAM 정책이 퍼지는 데 1분쯤 걸릴 수 있습니다. 잠시 뒤 다시 시도해 주세요.")
	errOCIInstallInvalid = func(reason string) *apperr.Error {
		return apperr.New(http.StatusBadRequest, "OCI_INSTALL_INVALID", reason)
	}
	errOKEEndpointRejected = func(reason string) *apperr.Error {
		return apperr.New(http.StatusBadRequest, "OKE_ENDPOINT_REJECTED", reason)
	}
)

// 스크립트가 보낸 값의 모양 (Kotlin CompleteOciInstallRequest)
var (
	ociTenancyPattern     = regexp.MustCompile(`^ocid1\.tenancy\.oc1\.\.[a-z0-9]{20,100}$`)
	ociCompartmentPattern = regexp.MustCompile(`^ocid1\.(tenancy|compartment)\.oc1\.\.[a-z0-9]{20,100}$`)
	ociUserPattern        = regexp.MustCompile(`^ocid1\.user\.oc1\.\.[a-z0-9]{20,100}$`)
	ociRegionPattern      = regexp.MustCompile(`^[a-z]{2,}(-[a-z]+)+-[0-9]{1,2}$`)
	// 고객 테넌시가 준 주소를 서버가 부르므로 OCI identity domain 주소 꼴만 받는다
	ociDomainPattern = regexp.MustCompile(`^https://idcs-[0-9a-f]{16,64}\.identity\.oraclecloud\.com(:443)?/?$`)
	ociSCIMPattern   = regexp.MustCompile(`^[A-Za-z0-9_-]{8,128}$`)
	ociSecretPattern = regexp.MustCompile(`^[A-Za-z0-9._~+/=-]{8,512}$`)
	// OKE 클러스터 OCID (Kotlin RegisterOkeClusterRequest)
	okeClusterIDPattern = regexp.MustCompile(`^ocid1\.cluster\.oc1\.[a-z0-9-]*\.[a-z0-9]{20,100}$`)
	// ociResourceName 은 연결 해제 뒤 지우기 스크립트에 넣을 수 있는 이름이다 (Kotlin OciInstallScript.NAME).
	ociResourceName = regexp.MustCompile(`^kukie-[0-9a-f]{12}$`)
)

// OCIResourceName 은 고객 테넌시에 만드는 사용자·그룹·정책·앱·신뢰 설정의 이름이다. 팀 ID(UUIDv7)의 난수 쪽 끝 12자리를 쓴다.
func OCIResourceName(teamID uuid.UUID) string {
	hex := strings.ReplaceAll(teamID.String(), "-", "")
	return "kukie-" + hex[len(hex)-12:]
}

// OCIInstallURL 은 고객 셸이 부를 Oracle 계정 연결 공개 API 주소다. 스크립트가 끝에 /complete 를 붙여 부른다.
func OCIInstallURL(webAppURL, code string) string {
	return strings.TrimRight(webAppURL, "/") + "/api/oci/install/" + code
}

// OCIUninstallCommand 는 연결 해제 뒤 고객이 OCI Cloud Shell 에서 돌릴 지우기 명령이다.
func OCIUninstallCommand(webAppURL, name string) string {
	return "bash <(curl -sS '" + strings.TrimRight(webAppURL, "/") + "/api/oci/uninstall/" + name + "/script')"
}

var (
	//go:embed scripts/oci/kukie-oci-install.sh
	ociInstallTemplate string
	//go:embed scripts/oci/kukie-oci-uninstall.sh
	ociUninstallTemplate string
	// base64 인증서(+ / =)와 sub(:) 가 들어간다
	ociScriptSafe = regexp.MustCompile(`^[A-Za-z0-9.:_/+= -]*$`)
)

// OCIScriptIdentity 는 연결 스크립트에 넣을 팀 발급자 정보다 (oidc.Issuer).
type OCIScriptIdentity interface {
	URL(teamID uuid.UUID) string
	JWKSURL(teamID uuid.UUID) string
	OCIPublicCertificate() string
}

// RenderOCIInstallScript 는 Kotlin OciInstallScript.install 이다. 넣는 값은 공개 API 주소, 고객 테넌시에 만들 이름, 팀 발급자·sub,
// 공개 키를 얻을 곳뿐이다 (비밀 값 없음).
func RenderOCIInstallScript(installURL string, teamID uuid.UUID, id OCIScriptIdentity) (string, error) {
	if !scriptSafeURL.MatchString(installURL) {
		return "", fmt.Errorf("스크립트에 넣을 수 없는 주소입니다: %s", installURL)
	}
	certificate := id.OCIPublicCertificate()
	mode := "jwks"
	if certificate != "" {
		mode = "certificate"
	}
	return fillScript(ociInstallTemplate, []string{"INSTALL_URL", "NAME", "ISSUER", "SUBJECT", "KEY_MODE", "JWKS_URL", "PUBLIC_CERTIFICATE"}, map[string]string{
		"INSTALL_URL": installURL, "NAME": OCIResourceName(teamID), "ISSUER": id.URL(teamID), "SUBJECT": "kukie:team:" + teamID.String(),
		"KEY_MODE": mode, "JWKS_URL": id.JWKSURL(teamID), "PUBLIC_CERTIFICATE": certificate,
	}, ociScriptSafe)
}

// RenderOCIUninstallScript 는 Kotlin OciInstallScript.uninstall 이다.
func RenderOCIUninstallScript(name string) (string, error) {
	if !ociResourceName.MatchString(name) {
		return "", fmt.Errorf("kukie 가 만든 이름이 아닙니다: %s", name)
	}
	return fillScript(ociUninstallTemplate, []string{"NAME"}, map[string]string{"NAME": name}, ociScriptSafe)
}

// OCIInstallCodeResponse 는 Kotlin OciInstallCodeResponse 다.
type OCIInstallCodeResponse struct {
	Code          string           `json:"code" doc:"연결 코드. 명령에 이미 들어 있다"`
	Command       string           `json:"command" doc:"고객이 OCI Cloud Shell 에 붙여 넣을 한 줄 명령(bash)"`
	ExpiresAt     jsontime.Instant `json:"expiresAt" doc:"코드가 만료되는 때(UTC). 지나면 명령을 다시 만든다"`
	CloudShellURL string           `json:"cloudShellUrl" doc:"명령을 붙여 넣을 OCI 콘솔 Cloud Shell 주소"`
	ResourceName  string           `json:"resourceName" doc:"고객 테넌시에 만드는 사용자·그룹·정책·앱·신뢰 설정의 이름"`
}

// OCIConnectionResponse 는 연결된 Oracle 테넌시 하나다 (Kotlin OciConnectionResponse). client secret 은 내지 않는다.
type OCIConnectionResponse struct {
	ID            uuid.UUID         `json:"id"`
	TenancyID     string            `json:"tenancyId"`
	HomeRegion    string            `json:"homeRegion"`
	Regions       []string          `json:"regions" doc:"OKE 후보를 찾는 리전(테넌시가 구독한 리전)"`
	CompartmentID string            `json:"compartmentId" doc:"Kukie 에 준 범위. 테넌시 전체면 테넌시 OCID 다"`
	WholeTenancy  bool              `json:"wholeTenancy"`
	DomainURL     string            `json:"domainUrl"`
	ResourceName  string            `json:"resourceName" doc:"고객 테넌시에 만든 사용자·그룹·정책·앱·신뢰 설정의 이름"`
	ConnectedAt   jsontime.DateTime `json:"connectedAt"`
}

func ociConnectionResponse(c store.TblOciConnection) OCIConnectionResponse {
	return OCIConnectionResponse{ID: c.ID, TenancyID: c.TenancyID, HomeRegion: c.HomeRegion, Regions: regionList(c.Regions),
		CompartmentID: c.CompartmentID, WholeTenancy: c.CompartmentID == c.TenancyID, DomainURL: c.DomainUrl,
		ResourceName: OCIResourceName(c.TeamID), ConnectedAt: jsontime.At(c.ConnectedAt)}
}

// OCIDisconnectionResponse 는 Kotlin OciDisconnectionResponse 다.
type OCIDisconnectionResponse struct {
	UninstallCommand string `json:"uninstallCommand" doc:"고객이 OCI Cloud Shell 에서 Kukie 가 만든 것(신뢰 설정·앱·정책·그룹·사용자)을 지우는 한 줄 명령"`
	ResourceName     string `json:"resourceName"`
	CloudShellURL    string `json:"cloudShellUrl"`
}

// OKEClusterCandidateResponse 는 Kotlin OkeClusterCandidateResponse 다.
type OKEClusterCandidateResponse struct {
	ClusterID         string   `json:"clusterId"`
	Name              string   `json:"name"`
	Region            string   `json:"region"`
	CompartmentID     string   `json:"compartmentId"`
	CompartmentName   *string  `json:"compartmentName" doc:"읽지 못했으면 null"`
	KubernetesVersion *string  `json:"kubernetesVersion"`
	PublicEndpoint    bool     `json:"publicEndpoint" doc:"공개 API 엔드포인트가 있는지. 없으면 Kukie 가 닿지 못할 수 있다"`
	LifecycleState    string   `json:"lifecycleState"`
	RegisteredAs      []string `json:"registeredAs" doc:"이 팀에 이미 등록했으면 그 Kukie 클러스터 이름들"`
}

// OCISettings 는 스크립트가 알려 준 테넌시 설정이다 (Kotlin OciConnectionSettings + tenancyId·clientSecret). 이미 다듬은 값이다.
type OCISettings struct {
	TenancyID, HomeRegion    string
	Regions                  []string
	DomainURL, CompartmentID string
	ServiceUserID, ClientID  string
	TrustID                  string
	clientSecret             string
}

func (s OCISettings) String() string {
	return "CompleteOciInstallRequest(tenancyId=" + s.TenancyID + ")"
}

// OCIService 는 Oracle 계정 연결이다 (Kotlin IssueOciInstallCodeService·GetOciInstallScriptService·CompleteOciInstallService·
// GetOciConnectionsService·DisconnectOciConnectionService·GetOkeCandidatesService·RegisterOkeClusterService).
type OCIService struct {
	clusters  *Service
	codes     installCodeStore
	gateway   *OCIGateway
	identity  OCIScriptIdentity
	probe     Probe
	webAppURL string
	logger    *slog.Logger
	now       func() time.Time
}

// NewOCIService 를 만든다.
func NewOCIService(clusters *Service, rdb *goredis.Client, gateway *OCIGateway, identity OCIScriptIdentity, probe Probe, webAppURL string, logger *slog.Logger) *OCIService {
	return &OCIService{clusters: clusters, codes: installCodeStore{rdb: rdb, prefix: "oci-install-code:"}, gateway: gateway, identity: identity,
		probe: probe, webAppURL: webAppURL, logger: logger, now: time.Now}
}

type ociTicket struct{ TeamID, IssuedBy uuid.UUID }

func (t ociTicket) owner() string { return "issuer:" + t.TeamID.String() + ":" + t.IssuedBy.String() }

func (s *OCIService) q() *store.Queries { return store.New(s.clusters.db) }

// IssueCode 는 팀 관리자가 Oracle 계정을 연결할 1회용 코드와 한 줄 명령을 만든다. 같은 팀에서 같은 관리자가 다시 만들면 앞 코드는 못 쓴다.
func (s *OCIService) IssueCode(ctx context.Context, userID, teamID uuid.UUID) (OCIInstallCodeResponse, error) {
	if err := team.RequireAdmin(ctx, s.q(), teamID, userID); err != nil {
		return OCIInstallCodeResponse{}, err
	}
	code := NewInstallCode()
	t := ociTicket{TeamID: teamID, IssuedBy: userID}
	if err := s.codes.replace(ctx, HashInstallCode(code), t.owner(), map[string]string{"teamId": teamID.String(), "issuedBy": userID.String()}, InstallCodeTTL); err != nil {
		return OCIInstallCodeResponse{}, err
	}
	// 스크립트가 범위를 터미널에서 묻기 때문에 파이프가 아니라 프로세스 치환으로 돌린다. 코드가 없으면 서버가 실패 스크립트를 준다
	return OCIInstallCodeResponse{Code: code, Command: "bash <(curl -sS '" + OCIInstallURL(s.webAppURL, code) + "/script')",
		ExpiresAt: jsontime.InstantAt(s.now().Add(InstallCodeTTL)), CloudShellURL: CloudShellURL, ResourceName: OCIResourceName(teamID)}, nil
}

func (s *OCIService) ticket(ctx context.Context, code string) (ociTicket, error) {
	fields, err := findInstallCode(ctx, s.codes, code)
	if err != nil {
		return ociTicket{}, err
	}
	teamID, err1 := uuid.Parse(fields["teamId"])
	issuedBy, err2 := uuid.Parse(fields["issuedBy"])
	if fields == nil || err1 != nil || err2 != nil {
		// 없거나, 만료되며 일부 칸만 남았거나 형식이 바뀐 옛 값이다
		return ociTicket{}, ErrOCIInstallCodeNotFound
	}
	return ociTicket{TeamID: teamID, IssuedBy: issuedBy}, nil
}

// Script 는 OCI Cloud Shell 이 받을 Oracle 계정 연결 스크립트다. 코드는 쓰지 않는다.
func (s *OCIService) Script(ctx context.Context, code string) (string, error) {
	t, err := s.ticket(ctx, code)
	if err != nil {
		return "", err
	}
	return RenderOCIInstallScript(OCIInstallURL(s.webAppURL, code), t.TeamID, s.identity)
}

// Complete 는 스크립트의 마지막 단계다. 스크립트가 만든 기밀 앱·신뢰 설정으로 Kukie 가 실제로 토큰을 맞바꾸고 홈 리전의 OKE 목록을
// 읽어 본 뒤에야 코드를 만든 팀 관리자의 이름으로 연결을 저장한다. 같은 팀이 같은 테넌시를 다시 연결하면 그 연결을 새 값으로 바꾼다.
// 성공하면 코드를 지운다. 실패하면 코드는 남아 같은 명령을 다시 돌릴 수 있다.
// OCI 를 부르는 동안 DB 연결을 쥐지 않게 트랜잭션을 걸지 않는다.
func (s *OCIService) Complete(ctx context.Context, code string, in OCISettings) (string, error) {
	t, err := s.ticket(ctx, code)
	if err != nil {
		return "", err
	}
	hash := HashInstallCode(code)
	// 시도마다 고객 테넌시에서 토큰을 맞바꾸므로 한 코드로 끝없이 부르지 못하게 한다
	n, err := s.codes.countAttempt(ctx, hash, InstallCodeTTL)
	if err != nil {
		return "", err
	}
	if n > InstallCodeMaxAttempts {
		return "", ErrOCIInstallTooManyAttempts
	}
	q := s.q()
	if err := team.RequireAdmin(ctx, q, t.TeamID, t.IssuedBy); err != nil {
		return "", err
	}
	for _, r := range in.Regions {
		if !ociRegionPattern.MatchString(r) {
			return "", errOCIInstallInvalid("regions 에 OCI 리전이 아닌 값이 있습니다.")
		}
	}
	if !slices.Contains(in.Regions, in.HomeRegion) {
		return "", errOCIInstallInvalid("홈 리전이 구독한 리전 목록에 없습니다.")
	}
	target := OCITarget{TeamID: t.TeamID, TenancyID: in.TenancyID, HomeRegion: in.HomeRegion, Regions: in.Regions, DomainURL: in.DomainURL,
		CompartmentID: in.CompartmentID, ClientID: in.ClientID, secret: in.clientSecret}
	if err := s.gateway.Verify(ctx, target); err != nil {
		return "", err
	}

	now := time.Now().UTC()
	secret, err := s.clusters.cipher.Encrypt(map[string]string{ociClientSecret: in.clientSecret})
	if err != nil {
		return "", err
	}
	reconnect := func(existing store.TblOciConnection) error {
		_, err := q.ReconnectOciConnection(ctx, store.ReconnectOciConnectionParams{ID: existing.ID, CreatedBy: t.IssuedBy, HomeRegion: in.HomeRegion,
			Regions: strings.Join(in.Regions, ","), DomainUrl: in.DomainURL, CompartmentID: in.CompartmentID, ServiceUserID: in.ServiceUserID,
			ClientID: in.ClientID, ClientSecret: secret, TrustID: in.TrustID, ConnectedAt: now})
		return err
	}
	existing, err := q.GetOciConnectionByTeamAndTenancy(ctx, store.GetOciConnectionByTeamAndTenancyParams{TeamID: t.TeamID, TenancyID: in.TenancyID})
	switch {
	case err == nil:
		previous, err := s.gateway.TargetOf(existing)
		if err != nil {
			return "", err
		}
		if err := reconnect(existing); err != nil {
			return "", err
		}
		s.gateway.Forget(previous)
	case errors.Is(err, pgx.ErrNoRows):
		_, err := q.CreateOciConnection(ctx, store.CreateOciConnectionParams{ID: uuid.Must(uuid.NewV7()), TeamID: t.TeamID, CreatedBy: t.IssuedBy,
			TenancyID: in.TenancyID, HomeRegion: in.HomeRegion, Regions: strings.Join(in.Regions, ","), DomainUrl: in.DomainURL,
			CompartmentID: in.CompartmentID, ServiceUserID: in.ServiceUserID, ClientID: in.ClientID, ClientSecret: secret, TrustID: in.TrustID, ConnectedAt: now})
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			// 같은 명령을 두 번 동시에 돌렸다. 먼저 저장한 쪽을 새 값으로 바꾼다
			saved, err := q.GetOciConnectionByTeamAndTenancy(ctx, store.GetOciConnectionByTeamAndTenancyParams{TeamID: t.TeamID, TenancyID: in.TenancyID})
			if errors.Is(err, pgx.ErrNoRows) {
				return "", ErrOCIInstallCodeNotFound
			}
			if err != nil {
				return "", err
			}
			if err := reconnect(saved); err != nil {
				return "", err
			}
		} else if err != nil {
			return "", err
		}
	default:
		return "", err
	}
	if err := s.codes.delete(ctx, hash, t.owner()); err != nil {
		return "", err
	}
	scope := "컴파트먼트 하나"
	if in.CompartmentID == in.TenancyID {
		scope = "테넌시 전체"
	}
	return "Kukie: Oracle 계정(테넌시 …" + takeLastUTF16(in.TenancyID, 8) + ", 범위 " + scope + ")을 연결했습니다. Kukie 화면으로 돌아가 OKE 클러스터를 고르세요.", nil
}

// Connections 는 팀이 연결한 Oracle 테넌시 목록이다. 팀 관리자만. 화면이 연결을 기다리는 동안 몇 초마다 묻는다.
func (s *OCIService) Connections(ctx context.Context, teamID, userID uuid.UUID) ([]OCIConnectionResponse, error) {
	q := s.q()
	if err := team.RequireAdmin(ctx, q, teamID, userID); err != nil {
		return nil, err
	}
	cs, err := q.ListOciConnectionsByTeam(ctx, teamID)
	if err != nil {
		return nil, err
	}
	out := make([]OCIConnectionResponse, 0, len(cs))
	for _, c := range cs {
		out = append(out, ociConnectionResponse(c))
	}
	return out, nil
}

// writableConnection 은 Kotlin ClusterPermission.requireWritableOciConnection 이다. 다른 팀의 연결도 없는 것과 같게 404 다.
func (s *OCIService) writableConnection(ctx context.Context, q *store.Queries, connectionID, userID uuid.UUID) (store.TblOciConnection, error) {
	c, err := q.GetOciConnection(ctx, connectionID)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrOCIConnectionNotFound
	}
	if err != nil {
		return c, err
	}
	if _, err := team.RequireMember(ctx, q, c.TeamID, userID); errors.Is(err, team.ErrNotTeamMember) {
		return c, ErrOCIConnectionNotFound
	} else if err != nil {
		return c, err
	}
	return c, team.RequireAdmin(ctx, q, c.TeamID, userID)
}

// Disconnect 는 Kukie 쪽 연결(client secret 포함)을 지우고, 고객이 Cloud Shell 에서 Kukie 가 만든 것을 지울 한 줄 명령을 준다.
// 등록한 OKE 는 남긴다 — 그 사이 연결할 때 오류가 나고, 같은 테넌시를 다시 연결하면 그대로 이어진다.
func (s *OCIService) Disconnect(ctx context.Context, connectionID, userID uuid.UUID) (OCIDisconnectionResponse, error) {
	q := s.q()
	c, err := s.writableConnection(ctx, q, connectionID, userID)
	if err != nil {
		return OCIDisconnectionResponse{}, err
	}
	if err := q.DeleteOciConnection(ctx, c.ID); err != nil {
		return OCIDisconnectionResponse{}, err
	}
	if target, err := s.gateway.TargetOf(c); err != nil {
		s.logger.WarnContext(ctx, "OCI 세션을 버리지 못했습니다", "connection", c.ID, "err", err)
	} else {
		s.gateway.Forget(target)
	}
	name := OCIResourceName(c.TeamID)
	return OCIDisconnectionResponse{UninstallCommand: OCIUninstallCommand(s.webAppURL, name), ResourceName: name, CloudShellURL: CloudShellURL}, nil
}

// Candidates 는 연결한 테넌시의 범위 안에서 등록할 수 있는 OKE 다. OCI 를 부르는 동안 DB 연결을 쥐지 않는다.
func (s *OCIService) Candidates(ctx context.Context, connectionID, userID uuid.UUID) ([]OKEClusterCandidateResponse, error) {
	q := s.q()
	c, err := s.writableConnection(ctx, q, connectionID, userID)
	if err != nil {
		return nil, err
	}
	target, err := s.gateway.TargetOf(c)
	if err != nil {
		return nil, err
	}
	candidates, err := s.gateway.ListClusters(ctx, target)
	if err != nil {
		return nil, err
	}
	clusters, err := q.ListClustersByTeamAndProvider(ctx, store.ListClustersByTeamAndProviderParams{TeamID: c.TeamID, Provider: "OKE"})
	if err != nil {
		return nil, err
	}
	registered := map[string][]string{}
	for _, cl := range clusters {
		stored, err := s.clusters.cipher.Decrypt(cl.Credential)
		clusterID, ok := stored["clusterId"]
		_, hasTenancy := stored["tenancyId"]
		_, hasRegion := stored["region"]
		if err != nil || stored["type"] != "oke" || !ok || !hasTenancy || !hasRegion {
			s.logger.WarnContext(ctx, "OKE 클러스터 연결 정보를 읽지 못했습니다", "cluster", cl.ID)
			continue
		}
		registered[clusterID] = append(registered[clusterID], cl.Name)
	}
	out := make([]OKEClusterCandidateResponse, 0, len(candidates))
	for _, k := range candidates {
		names := registered[k.ID]
		if names == nil {
			names = []string{}
		}
		out = append(out, OKEClusterCandidateResponse{ClusterID: k.ID, Name: k.Name, Region: k.Region, CompartmentID: k.CompartmentID,
			CompartmentName: k.CompartmentName, KubernetesVersion: k.KubernetesVersion, PublicEndpoint: k.PublicEndpoint,
			LifecycleState: k.LifecycleState, RegisteredAs: names})
	}
	return out, nil
}

// RegisterOKEInput 은 Kotlin RegisterOkeClusterCommand 다 (다듬은 값).
type RegisterOKEInput struct {
	UserID, ConnectionID               uuid.UUID
	Region, ClusterID, Namespace, Name string
}

const okeContextMax = 200

// RegisterOKE 는 Oracle 계정 연결로 OKE 를 등록한다. 쿠버네티스 쪽에 따로 만드는 것은 없다 — Kukie 그룹의 IAM 정책이 곧 클러스터 관리자
// 권한이고, Kukie 는 요청마다 세션 키로 서명한 짧은 토큰을 쓴다. 저장하기 전에 그 토큰으로 기본 namespace 를 실제로 읽어 본다.
// OCI 와 클러스터를 부르는 동안 DB 연결을 쥐지 않게 트랜잭션을 걸지 않는다.
func (s *OCIService) RegisterOKE(ctx context.Context, in RegisterOKEInput) (ClusterResponse, error) {
	q := s.q()
	c, err := s.writableConnection(ctx, q, in.ConnectionID, in.UserID)
	if err != nil {
		return ClusterResponse{}, err
	}
	if !slices.Contains(regionList(c.Regions), in.Region) {
		return ClusterResponse{}, ErrOKERegionNotSubscribed
	}
	if !NamespaceAllowed(in.Namespace) {
		return ClusterResponse{}, ErrInvalidNamespace
	}
	taken, err := q.ExistsClusterName(ctx, store.ExistsClusterNameParams{TeamID: c.TeamID, Name: in.Name})
	if err != nil {
		return ClusterResponse{}, err
	}
	if taken {
		return ClusterResponse{}, ErrNameTaken
	}
	target, err := s.gateway.TargetOf(c)
	if err != nil {
		return ClusterResponse{}, err
	}
	endpoint, err := s.gateway.DescribeCluster(ctx, target, in.Region, in.ClusterID)
	if err != nil {
		return ClusterResponse{}, err
	}
	if reason := s.clusters.addrs.Rejection(ctx, endpoint.APIServer); reason != "" {
		return ClusterResponse{}, errOKEEndpointRejected(reason)
	}
	registered, err := q.ExistsOtherClusterTarget(ctx, store.ExistsOtherClusterTargetParams{TeamID: c.TeamID, ApiServer: endpoint.APIServer,
		DefaultNamespace: in.Namespace, ID: uuid.Nil})
	if err != nil {
		return ClusterResponse{}, err
	}
	if registered {
		return ClusterResponse{}, ErrAlreadyRegistered
	}
	token, err := s.gateway.IssueToken(ctx, target, in.Region, in.ClusterID)
	if err != nil {
		return ClusterResponse{}, err
	}
	ca := endpoint.CAData
	err = s.probe.Check(ctx, Kubeconfig{ContextName: endpoint.Name, APIServer: endpoint.APIServer, CAData: &ca, Namespace: in.Namespace,
		Credential: map[string]string{"token": token}}, in.Namespace)
	var appErr *apperr.Error
	if errors.As(err, &appErr) && appErr.Code == "CLUSTER_TOKEN_REJECTED" {
		// 정책을 방금 만들었거나 고쳤으면 OKE 가 그 권한을 보기까지 조금 걸린다
		return ClusterResponse{}, ErrOKEAccessPending
	}
	if err != nil {
		return ClusterResponse{}, err
	}

	sealed, err := s.clusters.cipher.Encrypt(map[string]string{"type": "oke", "tenancyId": c.TenancyID, "region": in.Region, "clusterId": in.ClusterID})
	if err != nil {
		return ClusterResponse{}, err
	}
	contextName := endpoint.Name
	if contextName == "" {
		contextName = in.ClusterID
	}
	created, err := q.CreateOKECluster(ctx, store.CreateOKEClusterParams{ID: uuid.Must(uuid.NewV7()), TeamID: c.TeamID, RegisteredBy: in.UserID,
		Name: in.Name, ApiServer: endpoint.APIServer, CaData: &ca, Credential: sealed, ContextName: takeUTF16(contextName, okeContextMax),
		DefaultNamespace: in.Namespace, Fingerprint: Fingerprint(endpoint.APIServer, &ca), CreatedAt: s.clusters.now()})
	if err != nil {
		return ClusterResponse{}, uniqueToDomain(err)
	}
	return response(created), nil
}

// takeLastUTF16 은 Kotlin String.takeLast(n) 이다.
func takeLastUTF16(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[len(r)-n:])
}
