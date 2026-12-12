package testsupport

import (
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// FakeOKECluster 는 가짜 OCI 에 있는 OKE 하나다.
type FakeOKECluster struct {
	Region, Compartment, ID, Name string
	State                         string // 비면 ACTIVE
	Public                        bool
}

// FakeOCIDomain 은 고객 OCI 흉내다 (Kotlin HttpOciAccessGatewayTest 의 FakeOci). 한 서버가 identity domain 의 토큰 교환(/oauth2/v1/token)과
// Container Engine(/ce/{region}/…)·IAM(/identity/{region}/…)·리소스 검색(/query/{region}/…)을 맡는다.
// 토큰 교환 뒤의 모든 호출은 그 교환에서 받은 세션 공개 키로 서명(keyId ST$<UPST>)을 확인하고, 틀리면 401 이다.
type FakeOCIDomain struct {
	*httptest.Server
	exchanges atomic.Int64

	mu            sync.Mutex
	sessionKeys   map[string]*rsa.PublicKey // UPST → 세션 공개 키
	clusters      []FakeOKECluster
	compartments  map[string]string   // id → 이름
	children      map[string][]string // 부모 → 자식 컴파트먼트
	search        map[string][]string // 리전 → 검색이 찾는 컴파트먼트 (없으면 검색 404)
	kubeServer    string
	kubeCA        string
	badSignatures int
	rejectNext    bool
	rejectGrant   bool
	denied        map[string]bool // OKE 목록을 읽을 권한이 없는 컴파트먼트 (404)
	calls         []string
}

// StartFakeOCIDomain 을 띄운다.
func StartFakeOCIDomain() *FakeOCIDomain {
	f := &FakeOCIDomain{sessionKeys: map[string]*rsa.PublicKey{}, compartments: map[string]string{}, children: map[string][]string{},
		search: map[string][]string{}, denied: map[string]bool{}}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	return f
}

// Exchanges 는 받은 토큰 교환 수다.
func (f *FakeOCIDomain) Exchanges() int64 { return f.exchanges.Load() }

// Endpoints 는 서버에 넣을 OCI API 주소 틀이다 (CLUSTER_OCI_*ENDPOINT).
func (f *FakeOCIDomain) Endpoints() (containerEngine, identity, query string) {
	return f.URL + "/ce/{region}", f.URL + "/identity/{region}", f.URL + "/query/{region}"
}

// SetKubernetes 는 kubeconfig 내려받기가 줄 API 주소와 CA 다.
func (f *FakeOCIDomain) SetKubernetes(server, caData string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.kubeServer, f.kubeCA = server, caData
}

// AddCluster 는 OKE 를 하나 둔다.
func (f *FakeOCIDomain) AddCluster(c FakeOKECluster) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if c.State == "" {
		c.State = "ACTIVE"
	}
	f.clusters = append(f.clusters, c)
}

// AddCompartment 는 컴파트먼트를 둔다. parent 가 있으면 그 아래 자식으로 목록에 나온다.
func (f *FakeOCIDomain) AddCompartment(id, name, parent string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.compartments[id] = name
	if parent != "" {
		f.children[parent] = append(f.children[parent], id)
	}
}

// SetSearch 는 그 리전의 리소스 검색이 찾을 컴파트먼트다.
func (f *FakeOCIDomain) SetSearch(region string, compartments ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.search[region] = compartments
}

// Deny 는 그 컴파트먼트의 OKE 목록을 404(NotAuthorizedOrNotFound)로 막거나(true) 다시 연다(false). IAM 정책 밖인 것과 같다.
func (f *FakeOCIDomain) Deny(compartment string, denied bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.denied[compartment] = denied
}

// RejectExchange 는 토큰 교환을 invalid_grant 로 거절한다 (신뢰 설정이 아직 퍼지지 않았거나 지워졌다).
func (f *FakeOCIDomain) RejectExchange(reject bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rejectGrant = reject
}

// RejectNextSession 은 다음 서명 호출 하나를 401 로 거절한다 (OCI 쪽에서 세션이 먼저 끊긴 것).
func (f *FakeOCIDomain) RejectNextSession() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rejectNext = true
}

// BadSignatures 는 서명이 틀린 호출 수다.
func (f *FakeOCIDomain) BadSignatures() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.badSignatures
}

// Calls 는 받은 서명 호출(메서드 경로?쿼리)이다.
func (f *FakeOCIDomain) Calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.calls...)
}

// Transport 는 고객 identity domain 주소(https://idcs-….identity.oraclecloud.com)로 가는 요청을 이 가짜로 돌린다.
// 서버는 그 꼴의 주소만 받으므로 시험에서 연결을 마칠 때 쓴다. 다른 주소는 그대로 보낸다.
func (f *FakeOCIDomain) Transport() http.RoundTripper {
	target, _ := url.Parse(f.URL)
	return roundTripper(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Hostname(), ".identity.oraclecloud.com") {
			r = r.Clone(r.Context())
			r.URL.Scheme, r.URL.Host, r.Host = target.Scheme, target.Host, ""
		}
		return http.DefaultTransport.RoundTrip(r)
	})
}

type roundTripper func(*http.Request) (*http.Response, error)

func (rt roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return rt(r) }

func ociReply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

var notFound = map[string]string{"code": "NotAuthorizedOrNotFound"}

func (f *FakeOCIDomain) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	if r.URL.Path == "/oauth2/v1/token" {
		f.token(w, body)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.signatureValid(r, body) {
		f.badSignatures++
		ociReply(w, http.StatusUnauthorized, map[string]string{"code": "NotAuthenticated"})
		return
	}
	if f.rejectNext {
		f.rejectNext = false
		ociReply(w, http.StatusUnauthorized, map[string]string{"code": "NotAuthenticated"})
		return
	}
	call := r.Method + " " + r.URL.EscapedPath()
	if r.URL.RawQuery != "" {
		call += "?" + r.URL.RawQuery
	}
	f.calls = append(f.calls, call)
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/") // ce, {region}, 20180222, clusters, {id}, kubeconfig, content
	if len(parts) < 4 {
		ociReply(w, http.StatusNotFound, notFound)
		return
	}
	region := parts[1]
	switch {
	case parts[0] == "ce" && len(parts) == 7 && parts[5] == "kubeconfig":
		// 실제 OCI 처럼 JSON 만 받겠다는 요청은 406 으로 거절한다 (kubeconfig 는 YAML 이다)
		if r.Header.Get("Accept") == "application/json" {
			ociReply(w, http.StatusNotAcceptable, map[string]string{"code": "NotAcceptable"})
			return
		}
		if f.cluster(region, parts[4]) == nil {
			ociReply(w, http.StatusNotFound, notFound)
			return
		}
		w.Header().Set("Content-Type", "application/x-yaml")
		_, _ = fmt.Fprintf(w, "apiVersion: v1\nclusters:\n- cluster:\n    certificate-authority-data: %s\n    server: %s\n  name: cluster-x\n"+
			"users:\n- name: user-x\n  user:\n    exec:\n      command: oci\n", f.kubeCA, f.kubeServer)
	case parts[0] == "ce" && len(parts) == 5:
		c := f.cluster(region, parts[4])
		if c == nil {
			ociReply(w, http.StatusNotFound, notFound)
			return
		}
		ociReply(w, http.StatusOK, clusterJSON(*c))
	case parts[0] == "ce":
		compartment := r.URL.Query().Get("compartmentId")
		if f.denied[compartment] {
			ociReply(w, http.StatusNotFound, notFound)
			return
		}
		items := []any{}
		for _, c := range f.clusters {
			if c.Region == region && c.Compartment == compartment && (r.URL.Query().Get("lifecycleState") == "" || c.State == r.URL.Query().Get("lifecycleState")) {
				items = append(items, clusterJSON(c))
			}
		}
		ociReply(w, http.StatusOK, items)
	case parts[0] == "identity" && len(parts) == 5:
		name, ok := f.compartments[parts[4]]
		if !ok {
			ociReply(w, http.StatusNotFound, notFound)
			return
		}
		ociReply(w, http.StatusOK, map[string]string{"id": parts[4], "name": name})
	case parts[0] == "identity":
		items := []any{}
		for _, id := range f.children[r.URL.Query().Get("compartmentId")] {
			items = append(items, map[string]string{"id": id, "name": f.compartments[id]})
		}
		ociReply(w, http.StatusOK, items)
	case parts[0] == "query":
		found, ok := f.search[region]
		if !ok {
			ociReply(w, http.StatusNotFound, notFound)
			return
		}
		items := []any{}
		for _, id := range found {
			items = append(items, map[string]string{"compartmentId": id})
		}
		ociReply(w, http.StatusOK, map[string]any{"items": items})
	default:
		ociReply(w, http.StatusNotFound, notFound)
	}
}

func (f *FakeOCIDomain) cluster(region, id string) *FakeOKECluster {
	for i, c := range f.clusters {
		if c.Region == region && c.ID == id {
			return &f.clusters[i]
		}
	}
	return nil
}

func clusterJSON(c FakeOKECluster) map[string]any {
	endpoints := map[string]any{"privateEndpoint": "10.0.0.5:6443"}
	if c.Public {
		endpoints["publicEndpoint"] = "93.184.216.34:6443"
	}
	return map[string]any{"id": c.ID, "name": c.Name, "compartmentId": c.Compartment, "kubernetesVersion": "v1.33.1",
		"lifecycleState": c.State, "endpoints": endpoints}
}

// token 은 토큰 교환이다. 세션 공개 키를 받아 두고, 교환마다 다른 UPST 를 준다.
func (f *FakeOCIDomain) token(w http.ResponseWriter, body []byte) {
	form, _ := url.ParseQuery(string(body))
	if form.Get("requested_token_type") != "urn:oci:token-type:oci-upst" || form.Get("public_key") == "" {
		ociReply(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}
	f.mu.Lock()
	reject := f.rejectGrant
	f.mu.Unlock()
	if reject {
		ociReply(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant", "error_description": "trust not found"})
		return
	}
	der, _ := base64.StdEncoding.DecodeString(form.Get("public_key"))
	pub, err := x509.ParsePKIXPublicKey(der)
	key, ok := pub.(*rsa.PublicKey)
	if err != nil || !ok {
		ociReply(w, http.StatusBadRequest, map[string]string{"error": "invalid_request", "error_description": "bad public key"})
		return
	}
	n := f.exchanges.Add(1)
	claims, _ := json.Marshal(map[string]any{"exp": time.Now().Add(time.Hour).Unix(), "jti": strconv.FormatInt(n, 10)})
	upst := "eyJhbGciOiJSUzI1NiJ9." + base64.RawURLEncoding.EncodeToString(claims) + ".sig"
	f.mu.Lock()
	f.sessionKeys[upst] = key
	f.mu.Unlock()
	ociReply(w, http.StatusOK, map[string]string{"token": upst})
}

var (
	keyIDPattern     = regexp.MustCompile(`keyId="ST\$([^"]+)"`)
	headersPattern   = regexp.MustCompile(`headers="([^"]+)"`)
	signaturePattern = regexp.MustCompile(`signature="([^"]+)"`)
)

// signatureValid 는 OCI 서명(Kotlin OciRequestSigner)을 받은 세션 공개 키로 확인한다.
func (f *FakeOCIDomain) signatureValid(r *http.Request, body []byte) bool {
	authorization := r.Header.Get("Authorization")
	keyID, headers, signature := keyIDPattern.FindStringSubmatch(authorization), headersPattern.FindStringSubmatch(authorization),
		signaturePattern.FindStringSubmatch(authorization)
	if keyID == nil || headers == nil || signature == nil {
		return false
	}
	key, ok := f.sessionKeys[keyID[1]]
	if !ok {
		return false
	}
	var lines []string
	for _, name := range strings.Split(headers[1], " ") {
		var value string
		switch name {
		case "(request-target)":
			value = strings.ToLower(r.Method) + " " + r.URL.EscapedPath()
			if r.URL.RawQuery != "" {
				value += "?" + r.URL.RawQuery
			}
		case "host":
			value = r.Host
		case "content-length":
			value = strconv.Itoa(len(body))
		case "x-content-sha256":
			sum := sha256.Sum256(body)
			if r.Header.Get(name) != base64.StdEncoding.EncodeToString(sum[:]) {
				return false
			}
			value = r.Header.Get(name)
		default:
			value = r.Header.Get(name)
		}
		if value == "" {
			return false
		}
		lines = append(lines, name+": "+value)
	}
	sig, err := base64.StdEncoding.DecodeString(signature[1])
	if err != nil {
		return false
	}
	digest := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return rsa.VerifyPKCS1v15(key, crypto.SHA256, digest[:], sig) == nil
}
