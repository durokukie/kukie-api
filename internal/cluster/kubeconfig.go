package cluster

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/durokukie/kukie-api/internal/apperr"
)

// Kubeconfig 는 kubeconfig 에서 꺼낸 접속 정보다 (Kotlin ParsedKubeconfig).
// Credential 에 비밀이 들어 있으니 로그에 이 값을 통째로 찍지 않는다.
type Kubeconfig struct {
	ContextName string
	APIServer   string
	CAData      *string // base64. 없으면 공인 인증서 서버로 보고 기본 신뢰 저장소로 검증한다
	Namespace   string
	Credential  map[string]string // {"token"} 또는 {"client_certificate_data","client_key_data"}
	Insecure    bool
}

// Fingerprint 는 접속 대상의 지문이다: sha256("주소\nCA") 16진수. 대화가 다른 클러스터로 바뀌었는지 볼 때 쓴다.
func Fingerprint(apiServer string, caData *string) string {
	ca := ""
	if caData != nil {
		ca = *caData
	}
	sum := sha256.Sum256([]byte(apiServer + "\n" + ca))
	return hex.EncodeToString(sum[:])
}

// rejected 는 Kotlin KubeconfigRejectedException 이다. 메시지에 무엇이 틀렸는지 적는다.
func rejected(msg string) *apperr.Error {
	return apperr.New(http.StatusBadRequest, "KUBECONFIG_REJECTED", msg)
}

const (
	defaultNamespace = "default"
	// kukie-infra 가 게시하는 ServiceAccount 토큰 템플릿 (Kotlin 과 같은 주소)
	saTokenTemplateURL = "https://kukie-templates-320343233643-ap-northeast-2.s3.ap-northeast-2.amazonaws.com/kukie-access/sa-token-v1.yaml"
)

var strictBase64 = regexp.MustCompile(`^(?:[A-Za-z0-9+/]{4})*(?:[A-Za-z0-9+/]{2}==|[A-Za-z0-9+/]{3}=)?$`)

// ParseKubeconfig 는 kubeconfig 를 읽어 접속 정보를 꺼낸다 (Kotlin SnakeYamlKubeconfigParser).
// 파일 경로·외부 프로그램(exec) 방식은 받지 않고, 안에 적힌 값(토큰·인증서)만 받는다.
func ParseKubeconfig(ctx context.Context, text, contextName string, addrs *AddressChecker) (Kubeconfig, error) {
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(text), &doc); err != nil {
		var anyDoc any
		if yaml.Unmarshal([]byte(text), &anyDoc) == nil {
			return Kubeconfig{}, rejected("kubeconfig 형식이 아닙니다")
		}
		return Kubeconfig{}, rejected("kubeconfig 를 읽을 수 없습니다 (YAML 오류): " + err.Error())
	}
	if doc == nil {
		return Kubeconfig{}, rejected("kubeconfig 형식이 아닙니다")
	}

	contexts, err := named(doc["contexts"], "context")
	if err != nil {
		return Kubeconfig{}, err
	}
	chosen := contextName
	if chosen == "" {
		if cur, ok := doc["current-context"].(string); ok && cur != "" {
			chosen = cur
		} else if len(contexts) == 1 {
			for k := range contexts {
				chosen = k
			}
		} else {
			return Kubeconfig{}, rejected("context 가 여럿입니다. 하나를 골라 주세요: " + sortedKeys(contexts))
		}
	}
	ctxEntry, ok := contexts[chosen]
	if !ok {
		return Kubeconfig{}, rejected(fmt.Sprintf("그런 context 가 없습니다: %s (있는 것: %s)", chosen, sortedKeys(contexts)))
	}

	clusters, err := named(doc["clusters"], "cluster")
	if err != nil {
		return Kubeconfig{}, err
	}
	users, err := named(doc["users"], "user")
	if err != nil {
		return Kubeconfig{}, err
	}
	clusterKey, _ := ctxEntry["cluster"].(string)
	userKey, _ := ctxEntry["user"].(string)
	cluster, ok := clusters[clusterKey]
	if !ok {
		return Kubeconfig{}, rejected(fmt.Sprintf("context 가 가리키는 cluster 가 없습니다: %v", ctxEntry["cluster"]))
	}
	user, ok := users[userKey]
	if !ok {
		return Kubeconfig{}, rejected(fmt.Sprintf("context 가 가리키는 user 가 없습니다: %v", ctxEntry["user"]))
	}

	if _, has := cluster["certificate-authority"]; has {
		return Kubeconfig{}, rejected("파일 경로(certificate-authority)는 쓸 수 없습니다 — 인라인 값만 받습니다")
	}
	rawServer, _ := cluster["server"].(string)
	if strings.TrimSpace(rawServer) == "" {
		return Kubeconfig{}, rejected("클러스터 주소(server)가 없습니다")
	}
	server := strings.TrimSpace(rawServer)
	if why := addrs.Rejection(ctx, server); why != "" {
		return Kubeconfig{}, rejected(why)
	}

	insecure := cluster["insecure-skip-tls-verify"] == true
	ca, hasCA := cluster["certificate-authority-data"]
	if insecure && hasCA && ca != nil {
		return Kubeconfig{}, rejected("CA 인증서와 insecure-skip-tls-verify 를 함께 쓸 수 없습니다 — 하나만 남기세요")
	}
	var caData *string
	if hasCA && ca != nil {
		v, err := base64Field(ca, "certificate-authority-data")
		if err != nil {
			return Kubeconfig{}, err
		}
		caData = &v
	}

	namespace, _ := ctxEntry["namespace"].(string)
	namespace = strings.TrimSpace(namespace)
	if namespace == "" {
		namespace = defaultNamespace
	}

	cred, err := credentialOf(user)
	if err != nil {
		return Kubeconfig{}, err
	}
	return Kubeconfig{
		ContextName: chosen, APIServer: strings.TrimRight(server, "/"), CAData: caData,
		Namespace: namespace, Credential: cred, Insecure: insecure,
	}, nil
}

// named 는 [{name: x, <kind>: {...}}] 목록을 이름 → 내용 map 으로 바꾼다. 모양이 틀린 항목은 건너뛴다.
func named(entries any, kind string) (map[string]map[string]any, error) {
	list, ok := entries.([]any)
	if !ok {
		return nil, rejected(fmt.Sprintf("kubeconfig 에 %s 목록이 없습니다", kind))
	}
	found := map[string]map[string]any{}
	for _, e := range list {
		m, ok := e.(map[string]any)
		if !ok {
			continue
		}
		name, ok1 := m["name"].(string)
		body, ok2 := m[kind].(map[string]any)
		if ok1 && ok2 {
			found[name] = body
		}
	}
	if len(found) == 0 {
		return nil, rejected(fmt.Sprintf("kubeconfig 에 %s 가 없습니다", kind))
	}
	return found, nil
}

func credentialOf(user map[string]any) (map[string]string, error) {
	if _, has := user["exec"]; has {
		return nil, rejected("외부 인증 프로그램(exec)을 쓰는 kubeconfig 는 받지 않습니다. OKE·GKE·EKS 와 Entra ID 연동 AKS 가 만들어 주는 " +
			"kubeconfig 가 이 방식입니다(oci·gke-gcloud-auth-plugin·aws·kubelogin 이 짧은 토큰을 그때그때 만듭니다). 클러스터에 Kukie 용 " +
			"ServiceAccount 토큰을 만들어 토큰 kubeconfig 로 등록하세요: kubectl apply -f " + saTokenTemplateURL +
			" — 권한 고르기와 kubeconfig 만드는 명령은 그 파일 맨 위 주석에 있습니다")
	}
	if _, has := user["auth-provider"]; has {
		return nil, rejected("auth-provider 방식은 아직 지원하지 않습니다")
	}
	for _, f := range []string{"client-certificate", "client-key", "tokenFile"} {
		if _, has := user[f]; has {
			return nil, rejected(fmt.Sprintf("파일 경로(%s)는 쓸 수 없습니다 — 인라인 값만 받습니다", f))
		}
	}

	if tok, ok := user["token"].(string); ok && strings.TrimSpace(tok) != "" {
		return map[string]string{"token": strings.TrimSpace(tok)}, nil
	}

	cert, hasCert := user["client-certificate-data"]
	key, hasKey := user["client-key-data"]
	if (hasCert && cert != nil) || (hasKey && key != nil) {
		c, err := base64Field(cert, "client-certificate-data")
		if err != nil {
			return nil, err
		}
		k, err := base64Field(key, "client-key-data")
		if err != nil {
			return nil, err
		}
		return map[string]string{"client_certificate_data": c, "client_key_data": k}, nil
	}

	_, hasUser := user["username"]
	_, hasPass := user["password"]
	if hasUser || hasPass {
		return nil, rejected("아이디·비밀번호 방식은 지원하지 않습니다 (토큰 또는 인증서를 쓰세요)")
	}
	return nil, rejected("kubeconfig 에 자격증명(토큰 또는 client certificate)이 없습니다")
}

func base64Field(v any, field string) (string, error) {
	s, ok := v.(string)
	if !ok || strings.TrimSpace(s) == "" {
		return "", rejected(field + " 값이 비어 있습니다")
	}
	if !strictBase64.MatchString(s) {
		return "", rejected(field + " 가 base64 가 아닙니다")
	}
	return s, nil
}

func sortedKeys(m map[string]map[string]any) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return strings.Join(keys, ", ")
}
