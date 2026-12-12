package cluster

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/google/uuid"
	goredis "github.com/redis/go-redis/v9"

	"github.com/durokukie/kukie-api/internal/apperr"
	"github.com/durokukie/kukie-api/internal/jsontime"
	"github.com/durokukie/kukie-api/internal/store"
	"github.com/durokukie/kukie-api/internal/team"
)

// OCI Cloud Shell 한 줄 연결 오류 (Kotlin ClusterErrorCode)
var (
	ErrOKEInstallCodeNotFound = apperr.New(http.StatusNotFound, "OKE_INSTALL_CODE_NOT_FOUND",
		"연결 코드가 없거나 만료되었습니다. Kukie 화면에서 명령을 다시 만들어 주세요.")
	ErrOKEInstallTooManyAttempts = apperr.New(http.StatusTooManyRequests, "OKE_INSTALL_TOO_MANY_ATTEMPTS",
		"이 연결 코드로 너무 많이 시도했습니다. Kukie 화면에서 명령을 다시 만들어 주세요.")
	// errOKEInstallOptionsInvalid 는 까닭을 문구로 준다 (Kotlin OkeInstallOptionsInvalidException(reason)).
	errOKEInstallOptionsInvalid = func(reason string) *apperr.Error {
		return apperr.New(http.StatusBadRequest, "OKE_INSTALL_OPTIONS_INVALID", reason)
	}
)

// CloudShellURL 은 OCI 콘솔을 Cloud Shell 을 연 채로 연다 (Kotlin IssueOkeInstallCodeService.CLOUD_SHELL_URL). 리전은 콘솔에 로그인한 사용자의 것이다.
const CloudShellURL = "https://cloud.oracle.com/?cloudshell=true"

// AccessLevel 값 (Kotlin AccessLevel)
const (
	AccessFull    = "full"
	AccessLimited = "limited"
)

const okeMaxNamespaces = 20

// edit 는 그 namespace 의 Secret 을 읽고 그 안의 어떤 ServiceAccount 로든 Pod 를 띄울 수 있다. 그래서 Kukie 자신과
// 컨트롤러·애드온이 사는 namespace 에는 묶지 않는다 (Kotlin OkeInstallOptions.RESERVED). kube-* 는 NamespaceAllowed 가 막는다.
var (
	okeReserved = []string{"kukie-system", "argocd", "cert-manager", "karpenter", "calico-system", "calico-apiserver", "tigera-operator",
		"cilium", "istio-system", "gatekeeper-system", "kyverno", "flux-system", "ingress-nginx", "native-ingress-controller-system",
		"oci-service-operator-system"}
	okeReservedPrefixes = []string{"kube-", "gke-", "openshift-"}
)

func okeNamespaceReserved(ns string) bool {
	if slices.Contains(okeReserved, ns) {
		return true
	}
	for _, p := range okeReservedPrefixes {
		if strings.HasPrefix(ns, p) {
			return true
		}
	}
	return false
}

// OKEInstallOptions 는 팀 관리자가 화면에서 고른 값이다 (Kotlin OkeInstallOptions).
// full 은 cluster-admin, limited 는 Namespaces 마다 edit 를 묶는다. DefaultNamespace 는 등록할 클러스터의 기본 namespace 다.
type OKEInstallOptions struct {
	AccessLevel      string
	Namespaces       []string
	DefaultNamespace string
	ClusterName      *string // 없으면 OKE 클러스터 이름
}

// Problem 은 맞지 않으면 그 까닭, 맞으면 "" 다. Kotlin 과 같은 순서로 본다.
func (o OKEInstallOptions) Problem() string {
	uniq := map[string]bool{}
	for _, ns := range o.Namespaces {
		uniq[ns] = true
	}
	switch {
	case !NamespaceAllowed(o.DefaultNamespace):
		return "기본 namespace 이름이 올바르지 않습니다: " + o.DefaultNamespace
	case o.AccessLevel == AccessFull && len(o.Namespaces) > 0:
		return "전체 권한(full)에는 namespace 를 고르지 않습니다."
	case o.AccessLevel == AccessLimited && len(o.Namespaces) == 0:
		return "제한된 권한(limited)이면 namespace 를 하나 이상 골라야 합니다."
	case len(o.Namespaces) > okeMaxNamespaces:
		return "namespace 는 " + strconv.Itoa(okeMaxNamespaces) + "개까지 고를 수 있습니다."
	case len(o.Namespaces) != len(uniq):
		return "같은 namespace 를 두 번 골랐습니다."
	}
	for _, ns := range o.Namespaces {
		if !NamespaceAllowed(ns) {
			return "namespace 이름이 올바르지 않습니다: " + ns
		}
	}
	for _, ns := range o.Namespaces {
		if okeNamespaceReserved(ns) {
			return ns + " 에는 권한을 묶을 수 없습니다. 클러스터 시스템·컨트롤러가 쓰는 namespace 입니다."
		}
	}
	if o.AccessLevel == AccessLimited && !slices.Contains(o.Namespaces, o.DefaultNamespace) {
		return "기본 namespace 는 고른 namespace 가운데 하나여야 합니다."
	}
	return ""
}

// okeTicket 은 코드 한 장이다 (Kotlin OkeInstallTicket). 등록할 때는 IssuedBy 의 이름으로 kubeconfig 등록과 같은 일을 한다.
type okeTicket struct {
	TeamID, IssuedBy uuid.UUID
	Options          OKEInstallOptions
}

func (t okeTicket) owner() string { return "issuer:" + t.TeamID.String() + ":" + t.IssuedBy.String() }

// fields 는 Kotlin RedisOkeInstallCodeRepository 와 같은 칸 이름이다. namespace 이름에는 쉼표가 없다(DNS label).
func (t okeTicket) fields() map[string]string {
	f := map[string]string{"teamId": t.TeamID.String(), "issuedBy": t.IssuedBy.String(), "accessLevel": t.Options.AccessLevel,
		"namespaces": strings.Join(t.Options.Namespaces, ","), "defaultNamespace": t.Options.DefaultNamespace}
	if t.Options.ClusterName != nil {
		f["clusterName"] = *t.Options.ClusterName
	}
	return f
}

// okeTicketOf 는 칸이 모자라거나 모양이 틀리면(만료되며 일부만 남은 옛 값) 없는 코드로 본다.
func okeTicketOf(f map[string]string) (okeTicket, bool) {
	teamID, err1 := uuid.Parse(f["teamId"])
	issuedBy, err2 := uuid.Parse(f["issuedBy"])
	level, okLevel := f["accessLevel"]
	namespaces, okNS := f["namespaces"]
	defaultNS, okDefault := f["defaultNamespace"]
	if err1 != nil || err2 != nil || !okLevel || !okNS || !okDefault || (level != AccessFull && level != AccessLimited) {
		return okeTicket{}, false
	}
	t := okeTicket{TeamID: teamID, IssuedBy: issuedBy, Options: OKEInstallOptions{AccessLevel: level, Namespaces: []string{}, DefaultNamespace: defaultNS}}
	for _, ns := range strings.Split(namespaces, ",") {
		if ns != "" {
			t.Options.Namespaces = append(t.Options.Namespaces, ns)
		}
	}
	if name, ok := f["clusterName"]; ok {
		t.Options.ClusterName = &name
	}
	return t, true
}

//go:embed scripts/oke/kukie-oke-install.sh
var okeInstallTemplate string

var (
	scriptSafeURL     = regexp.MustCompile(`^https?://[A-Za-z0-9.:_/-]+$`)
	okeScriptSafe     = regexp.MustCompile(`^[A-Za-z0-9.:_/ -]*$`)
	scriptPlaceholder = regexp.MustCompile(`\{\{[A-Z_]+}}`)
)

// fillScript 는 {{KEY}} 칸을 채운다. 값이 모두 작은따옴표 안에 들어가므로 셸이 특별히 읽는 글자가 없는지 다시 본다 (Kotlin fill).
// keys 순서대로 채운다 (Kotlin 의 mapOf 순서).
func fillScript(template string, keys []string, values map[string]string, safe *regexp.Regexp) (string, error) {
	for _, k := range keys {
		if !safe.MatchString(values[k]) {
			return "", fmt.Errorf("스크립트에 넣을 수 없는 값입니다: %s", k)
		}
	}
	out := template
	for _, k := range keys {
		out = strings.ReplaceAll(out, "{{"+k+"}}", values[k])
	}
	if scriptPlaceholder.MatchString(out) {
		return "", errors.New("채우지 않은 칸이 남았습니다")
	}
	return out, nil
}

// RenderOKEInstallScript 는 Kotlin OkeInstallScript.render 다. installURL 은 <web>/api/oke/install/<code> 다.
func RenderOKEInstallScript(installURL string, o OKEInstallOptions) (string, error) {
	if !scriptSafeURL.MatchString(installURL) {
		return "", fmt.Errorf("스크립트에 넣을 수 없는 주소입니다: %s", installURL)
	}
	return fillScript(okeInstallTemplate, []string{"INSTALL_URL", "ACCESS_LEVEL", "NAMESPACES", "DEFAULT_NAMESPACE"}, map[string]string{
		"INSTALL_URL": installURL, "ACCESS_LEVEL": o.AccessLevel, "NAMESPACES": strings.Join(o.Namespaces, " "), "DEFAULT_NAMESPACE": o.DefaultNamespace,
	}, okeScriptSafe)
}

// OKEInstallURL 은 웹 앱 주소의 /api 아래(Caddy 가 접두사를 떼고 이 서버로 넘긴다)의 공개 API 주소다.
func OKEInstallURL(webAppURL, code string) string {
	return strings.TrimRight(webAppURL, "/") + "/api/oke/install/" + code
}

// FailureScript 는 스크립트 대신 줄 실패 스크립트다. 셸이 그대로 돌려 message 를 찍고 실패로 끝난다 (Kotlin OkeInstallScript.failure).
func FailureScript(message string) string {
	return "printf '%s\\n' '" + strings.ReplaceAll(message, "'", `'\''`) + "' >&2\nexit 1\n"
}

// OKEInstallCodeResponse 는 Kotlin OkeInstallCodeResponse 다.
type OKEInstallCodeResponse struct {
	Code          string           `json:"code" doc:"연결 코드. 명령에 이미 들어 있다"`
	Command       string           `json:"command" doc:"고객이 OCI Cloud Shell 에 붙여 넣을 한 줄 명령(bash)"`
	ExpiresAt     jsontime.Instant `json:"expiresAt" doc:"코드가 만료되는 때(UTC). 지나면 명령을 다시 만든다"`
	CloudShellURL string           `json:"cloudShellUrl" doc:"명령을 붙여 넣을 OCI 콘솔 Cloud Shell 주소"`
}

// InstallService 는 클라우드 셸 한 줄 연결이다 (Kotlin IssueOkeInstallCodeService·GetOkeInstallScriptService·CompleteOkeInstallService).
type InstallService struct {
	clusters  *Service
	oke       installCodeStore
	webAppURL string
	probe     Probe
	now       func() time.Time
}

// NewInstallService 를 만든다. webAppURL 은 고객 셸이 부를 공개 주소의 앞부분이다 (WEB_APP_URL).
func NewInstallService(clusters *Service, rdb *goredis.Client, webAppURL string, probe Probe) *InstallService {
	return &InstallService{clusters: clusters, oke: installCodeStore{rdb: rdb, prefix: "oke-install-code:"}, webAppURL: webAppURL,
		probe: probe, now: time.Now}
}

// IssueOKECode 는 팀 관리자가 고른 권한·namespace 를 담은 1회용 코드와 한 줄 명령을 만든다. 같은 팀에서 같은 관리자가 다시 만들면 앞 코드는 못 쓴다.
func (s *InstallService) IssueOKECode(ctx context.Context, userID, teamID uuid.UUID, o OKEInstallOptions) (OKEInstallCodeResponse, error) {
	if err := team.RequireAdmin(ctx, store.New(s.clusters.db), teamID, userID); err != nil {
		return OKEInstallCodeResponse{}, err
	}
	if p := o.Problem(); p != "" {
		return OKEInstallCodeResponse{}, errOKEInstallOptionsInvalid(p)
	}
	code := NewInstallCode()
	t := okeTicket{TeamID: teamID, IssuedBy: userID, Options: o}
	if err := s.oke.replace(ctx, HashInstallCode(code), t.owner(), t.fields(), InstallCodeTTL); err != nil {
		return OKEInstallCodeResponse{}, err
	}
	// 스크립트는 클러스터 번호를 터미널에서 묻기 때문에 파이프가 아니라 프로세스 치환으로 돌린다.
	// curl 에 -f 를 주지 않는다 — 코드가 없거나 만료되면 서버가 그 까닭을 찍고 실패하는 스크립트를 준다.
	return OKEInstallCodeResponse{Code: code, Command: "bash <(curl -sS '" + OKEInstallURL(s.webAppURL, code) + "/script')",
		ExpiresAt: jsontime.InstantAt(s.now().Add(InstallCodeTTL)), CloudShellURL: CloudShellURL}, nil
}

func (s *InstallService) okeTicket(ctx context.Context, code string) (okeTicket, error) {
	fields, err := findInstallCode(ctx, s.oke, code)
	if err != nil {
		return okeTicket{}, err
	}
	t, ok := okeTicketOf(fields)
	if fields == nil || !ok {
		return okeTicket{}, ErrOKEInstallCodeNotFound
	}
	return t, nil
}

// OKEScript 는 코드에 담긴 권한·namespace 와 이 코드의 공개 API 주소를 채운 스크립트다. 코드는 쓰지 않는다.
func (s *InstallService) OKEScript(ctx context.Context, code string) (string, error) {
	t, err := s.okeTicket(ctx, code)
	if err != nil {
		return "", err
	}
	return RenderOKEInstallScript(OKEInstallURL(s.webAppURL, code), t.Options)
}

// 이름이 팀에 이미 있을 때 붙여 볼 뒤 번호 (-2 … -9)
const (
	okeNameMax     = 100
	okeNameTries   = 9
	okeDefaultName = "oke"
)

// CompleteOKE 는 스크립트가 만든 ServiceAccount 토큰 kubeconfig 를 받아, 코드를 만든 팀 관리자의 이름으로 kubeconfig 등록과 똑같이 등록한다.
// 그 전에 Kukie 서버가 그 주소와 토큰으로 기본 namespace 를 실제로 읽어 본다. 성공하면 코드를 지운다. 실패하면 코드는 남아 같은 명령을 다시 돌릴 수 있다.
func (s *InstallService) CompleteOKE(ctx context.Context, code, kubeconfig string, okeClusterName *string) (string, error) {
	t, err := s.okeTicket(ctx, code)
	if err != nil {
		return "", err
	}
	hash := HashInstallCode(code)
	// 시도마다 고객 클러스터에 닿아 보므로 한 코드로 끝없이 부르지 못하게 한다
	n, err := s.oke.countAttempt(ctx, hash, InstallCodeTTL)
	if err != nil {
		return "", err
	}
	if n > InstallCodeMaxAttempts {
		return "", ErrOKEInstallTooManyAttempts
	}
	// 클러스터에 닿아 보기 전에 코드를 만든 사람이 아직 관리자인지 본다(등록도 다시 본다)
	if err := team.RequireAdmin(ctx, store.New(s.clusters.db), t.TeamID, t.IssuedBy); err != nil {
		return "", err
	}
	if p := t.Options.Problem(); p != "" {
		return "", errOKEInstallOptionsInvalid(p)
	}
	namespace := t.Options.DefaultNamespace
	parsed, err := ParseKubeconfig(ctx, kubeconfig, "", s.clusters.addrs)
	if err != nil {
		return "", err
	}
	if err := s.probe.Check(ctx, parsed, namespace); err != nil {
		return "", err
	}
	c, err := s.registerOKE(ctx, t, kubeconfig, okeClusterName)
	if err != nil {
		return "", err
	}
	if err := s.oke.delete(ctx, hash, t.owner()); err != nil {
		return "", err
	}
	return "Kukie: OKE 클러스터를 '" + c.Name + "' 이름으로 등록했습니다(기본 namespace " + namespace + "). Kukie 화면으로 돌아가세요.", nil
}

// registerOKE 는 화면에서 이름을 정했으면 그 이름, 아니면 OKE 클러스터 이름으로 등록한다. OKE 이름이 팀에 이미 있으면 뒤에 -2, -3… 을 붙인다
// (화면에서 정한 이름은 바꾸지 않고 거절한다).
func (s *InstallService) registerOKE(ctx context.Context, t okeTicket, kubeconfig string, okeClusterName *string) (ClusterResponse, error) {
	var names []string
	if t.Options.ClusterName != nil {
		names = []string{*t.Options.ClusterName}
	} else {
		base := okeDefaultName
		if okeClusterName != nil {
			if trimmed := takeUTF16(ktTrim(*okeClusterName), okeNameMax); trimmed != "" {
				base = trimmed
			}
		}
		names = []string{base}
		for i := 2; i <= okeNameTries; i++ {
			names = append(names, takeUTF16(base, okeNameMax-3)+"-"+strconv.Itoa(i))
		}
	}
	for i, name := range names {
		c, err := s.clusters.Register(ctx, RegisterInput{UserID: t.IssuedBy, TeamID: t.TeamID, Name: name, Kubeconfig: kubeconfig, Namespace: t.Options.DefaultNamespace})
		if errors.Is(err, ErrNameTaken) && i < len(names)-1 {
			continue
		}
		return c, err
	}
	return ClusterResponse{}, errors.New("unreachable")
}

// takeUTF16 은 Kotlin String.take(n) 이다 (UTF-16 단위).
func takeUTF16(s string, n int) string {
	units := utf16.Encode([]rune(s))
	if len(units) <= n {
		return s
	}
	return string(utf16.Decode(units[:n]))
}

// ktTrim 은 Kotlin String.trim() 이다 (Char.isWhitespace).
func ktTrim(s string) string { return strings.TrimSpace(s) }
