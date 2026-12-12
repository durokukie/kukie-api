package testsupport

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// FakeAWS 는 고객 AWS 계정의 STS(AssumeRoleWithWebIdentity)와 EKS(클러스터·access entry) 흉내다.
// 서버의 AWS_ENDPOINT_URL_STS·AWS_ENDPOINT_URL_EKS 를 이 주소로 두면 두 서버(Kotlin·Go)가 같은 규칙의 가짜 AWS 를 부른다.
// 리전은 요청 서명(Authorization 의 Credential=…/<날짜>/<리전>/eks/aws4_request)에서 읽는다.
type FakeAWS struct {
	*httptest.Server

	mu sync.Mutex
	// Clusters 는 리전마다 EKS 클러스터다.
	Clusters map[string][]FakeEKSCluster
	// DeniedRoles 의 역할 ARN 은 맡을 수 없다 (403 AccessDenied). 스택을 만들지 않았거나 지운 것과 같다.
	DeniedRoles map[string]bool
	// BrokenRoles 의 역할은 맡으려 하면 거부가 아닌 다른 STS 오류다 (확인하지 못함).
	BrokenRoles map[string]bool
	// DeniedClusters 의 EKS 는 정책 붙이기가 거부된다. DeniedNamespaces 의 namespace 를 범위에 넣는 Edit 정책도 거부된다.
	DeniedClusters, DeniedNamespaces map[string]bool
	// NoGroups 면 kubernetesGroups 를 단 entry 만들기가 거부된다 (템플릿 v1~v3 역할).
	NoGroups bool
	// Entries 는 클러스터 이름 → 역할 ARN → access entry 다.
	Entries map[string]map[string]*FakeAccessEntry
	// Assumed 는 맡은(또는 맡으려 한) 역할 ARN 들이다.
	Assumed []string
	// Calls 는 받은 EKS 쓰기 호출이다 ("CreateAccessEntry prod", "AssociateAccessPolicy prod AmazonEKSEditPolicy [web]" 등).
	Calls []string
	// Nodegroups 는 클러스터 이름 → 관리형 노드 그룹이다.
	Nodegroups map[string][]FakeNodegroup
	// NodegroupReadError·NodegroupUpdateError 는 노드 그룹 읽기·desired 바꾸기에 줄 오류 종류다
	// ("AccessDeniedException", "ResourceInUseException", "ClientException" 등). 비면 성공.
	NodegroupReadError, NodegroupUpdateError string
}

// FakeNodegroup 은 관리형 노드 그룹 하나다.
type FakeNodegroup struct {
	Name          string
	InstanceTypes []string
	Status        string
	Desired       int
	Min           int
	Max           int
}

// nodegroupErrors 는 오류 종류마다 EKS 가 주는 상태 코드다.
var nodegroupErrors = map[string]int{"AccessDeniedException": 403, "ResourceInUseException": 409, "InvalidRequestException": 400,
	"InvalidParameterException": 400, "ResourceNotFoundException": 404, "ClientException": 400}

// FakeEKSCluster 는 가짜 EKS 클러스터 하나다.
type FakeEKSCluster struct {
	Name, Status, Version, Endpoint, CAData, AuthenticationMode string
}

// FakeAccessEntry 는 역할 하나의 access entry 다. Policies 는 정책 ARN → 범위("cluster" 또는 namespace 목록).
type FakeAccessEntry struct {
	CreatedAt time.Time
	Groups    []string
	Policies  map[string][]string
}

// StartFakeAWS 를 띄운다. 끝나면 Close 한다.
func StartFakeAWS() *FakeAWS {
	f := &FakeAWS{Clusters: map[string][]FakeEKSCluster{}, DeniedRoles: map[string]bool{}, BrokenRoles: map[string]bool{}, DeniedClusters: map[string]bool{},
		DeniedNamespaces: map[string]bool{}, Entries: map[string]map[string]*FakeAccessEntry{}, Nodegroups: map[string][]FakeNodegroup{}}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	return f
}

// Do 는 잠근 채로 fn 을 부른다 (시험이 상태를 읽고 바꿀 때).
func (f *FakeAWS) Do(fn func(f *FakeAWS)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

// TakeCalls 는 지금까지의 EKS 쓰기 호출을 주고 비운다.
func (f *FakeAWS) TakeCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	calls := f.Calls
	f.Calls = nil
	return calls
}

// TakeAssumed 는 지금까지 맡으려 한 역할을 주고 비운다.
func (f *FakeAWS) TakeAssumed() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	roles := f.Assumed
	f.Assumed = nil
	return roles
}

var credentialRegion = regexp.MustCompile(`Credential=[^/]+/\d{8}/([^/]+)/`)

func (f *FakeAWS) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	raw, _ := io.ReadAll(r.Body)
	if form, err := url.ParseQuery(string(raw)); err == nil && form.Get("Action") == "AssumeRoleWithWebIdentity" {
		f.assume(w, form)
		return
	}
	region := ""
	if m := credentialRegion.FindStringSubmatch(r.Header.Get("Authorization")); m != nil {
		region = m[1]
	}
	// 역할 ARN 의 / 는 %2F 로 온다. 나눈 뒤 조각마다 푼다
	var parts []string
	for _, p := range strings.Split(strings.Trim(r.URL.EscapedPath(), "/"), "/") {
		u, _ := url.PathUnescape(p)
		parts = append(parts, u)
	}
	f.eks(w, r.Method, region, parts, raw)
}

func (f *FakeAWS) assume(w http.ResponseWriter, form url.Values) {
	role := form.Get("RoleArn")
	f.Assumed = append(f.Assumed, role)
	w.Header().Set("Content-Type", "text/xml")
	if f.BrokenRoles[role] {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `<ErrorResponse><Error><Type>Sender</Type><Code>RegionDisabledException</Code><Message>STS is not activated in this region</Message></Error></ErrorResponse>`)
		return
	}
	if f.DeniedRoles[role] || form.Get("WebIdentityToken") == "" {
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `<ErrorResponse><Error><Type>Sender</Type><Code>AccessDenied</Code><Message>Not authorized to perform sts:AssumeRoleWithWebIdentity</Message></Error></ErrorResponse>`)
		return
	}
	_, _ = fmt.Fprintf(w, `<AssumeRoleWithWebIdentityResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/"><AssumeRoleWithWebIdentityResult>`+
		`<Credentials><AccessKeyId>ASIAFAKE</AccessKeyId><SecretAccessKey>fake-secret</SecretAccessKey><SessionToken>fake-session</SessionToken>`+
		`<Expiration>%s</Expiration></Credentials></AssumeRoleWithWebIdentityResult></AssumeRoleWithWebIdentityResponse>`,
		time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
}

func awsReply(w http.ResponseWriter, status int, errType string, body any) {
	w.Header().Set("Content-Type", "application/json")
	if errType != "" {
		w.Header().Set("X-Amzn-Errortype", errType)
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func shortPolicy(arn string) string { return arn[strings.LastIndex(arn, "/")+1:] }

func (f *FakeAWS) cluster(region, name string) (FakeEKSCluster, bool) {
	for _, c := range f.Clusters[region] {
		if c.Name == name {
			return c, true
		}
	}
	return FakeEKSCluster{}, false
}

func (f *FakeAWS) eks(w http.ResponseWriter, method, region string, parts []string, raw []byte) {
	notFound := func(what string) {
		awsReply(w, 404, "ResourceNotFoundException", map[string]string{"message": what + " not found"})
	}
	denied := func() {
		awsReply(w, 403, "AccessDeniedException", map[string]string{"message": "not authorized to perform this action"})
	}
	if len(parts) == 1 && parts[0] == "clusters" && method == http.MethodGet {
		names := []string{}
		for _, c := range f.Clusters[region] {
			names = append(names, c.Name)
		}
		awsReply(w, 200, "", map[string]any{"clusters": names})
		return
	}
	if len(parts) < 2 || parts[0] != "clusters" {
		notFound("path")
		return
	}
	c, ok := f.cluster(region, parts[1])
	if !ok {
		notFound("cluster " + parts[1])
		return
	}
	if len(parts) == 2 && method == http.MethodGet {
		body := map[string]any{"name": c.Name, "status": c.Status, "version": c.Version}
		if c.Endpoint != "" {
			body["endpoint"] = c.Endpoint
		}
		if c.CAData != "" {
			body["certificateAuthority"] = map[string]string{"data": c.CAData}
		}
		mode := c.AuthenticationMode
		if mode == "" {
			mode = "API_AND_CONFIG_MAP"
		}
		body["accessConfig"] = map[string]string{"authenticationMode": mode}
		awsReply(w, 200, "", map[string]any{"cluster": body})
		return
	}
	if len(parts) >= 3 && parts[2] == "node-groups" {
		f.nodegroups(w, method, c.Name, parts[3:], raw)
		return
	}
	if len(parts) < 3 || parts[2] != "access-entries" {
		notFound("path")
		return
	}
	entries := f.Entries[c.Name]
	if entries == nil {
		entries = map[string]*FakeAccessEntry{}
		f.Entries[c.Name] = entries
	}
	var in struct {
		PrincipalArn     string   `json:"principalArn"`
		KubernetesGroups []string `json:"kubernetesGroups"`
		PolicyArn        string   `json:"policyArn"`
		AccessScope      struct {
			Type       string   `json:"type"`
			Namespaces []string `json:"namespaces"`
		} `json:"accessScope"`
	}
	_ = json.Unmarshal(raw, &in)
	if len(parts) == 3 && method == http.MethodPost {
		if len(in.KubernetesGroups) > 0 && f.NoGroups {
			denied()
			return
		}
		if entries[in.PrincipalArn] != nil {
			awsReply(w, 409, "ResourceInUseException", map[string]string{"message": "The specified access entry resource is already in use on this cluster."})
			return
		}
		entries[in.PrincipalArn] = &FakeAccessEntry{CreatedAt: time.Now(), Groups: in.KubernetesGroups, Policies: map[string][]string{}}
		f.Calls = append(f.Calls, "CreateAccessEntry "+c.Name)
		awsReply(w, 200, "", map[string]any{"accessEntry": map[string]any{"clusterName": c.Name, "principalArn": in.PrincipalArn}})
		return
	}
	if len(parts) < 4 {
		notFound("path")
		return
	}
	principal := parts[3]
	entry := entries[principal]
	switch {
	case len(parts) == 4 && method == http.MethodGet:
		if entry == nil {
			notFound("access entry")
			return
		}
		awsReply(w, 200, "", map[string]any{"accessEntry": map[string]any{"clusterName": c.Name, "principalArn": principal,
			"createdAt": float64(entry.CreatedAt.UnixMilli()) / 1000, "kubernetesGroups": entry.Groups, "type": "STANDARD"}})
	case len(parts) == 4 && method == http.MethodDelete:
		if entry == nil {
			notFound("access entry")
			return
		}
		delete(entries, principal)
		f.Calls = append(f.Calls, "DeleteAccessEntry "+c.Name)
		awsReply(w, 200, "", map[string]any{})
	case len(parts) == 5 && parts[4] == "access-policies" && method == http.MethodGet:
		if entry == nil {
			notFound("access entry")
			return
		}
		policies := []any{}
		arns := make([]string, 0, len(entry.Policies))
		for arn := range entry.Policies {
			arns = append(arns, arn)
		}
		sort.Strings(arns)
		for _, arn := range arns {
			scope := map[string]any{"type": "cluster"}
			if ns := entry.Policies[arn]; ns != nil {
				scope = map[string]any{"type": "namespace", "namespaces": ns}
			}
			policies = append(policies, map[string]any{"policyArn": arn, "accessScope": scope})
		}
		awsReply(w, 200, "", map[string]any{"clusterName": c.Name, "principalArn": principal, "associatedAccessPolicies": policies})
	case len(parts) == 5 && parts[4] == "access-policies" && method == http.MethodPost:
		if entry == nil {
			notFound("access entry")
			return
		}
		if f.DeniedClusters[c.Name] || slices.ContainsFunc(in.AccessScope.Namespaces, func(ns string) bool { return f.DeniedNamespaces[ns] }) {
			denied()
			return
		}
		var ns []string
		if in.AccessScope.Type == "namespace" {
			ns = append([]string{}, in.AccessScope.Namespaces...)
		}
		entry.Policies[in.PolicyArn] = ns
		call := "AssociateAccessPolicy " + c.Name + " " + shortPolicy(in.PolicyArn)
		if ns != nil {
			call += " " + fmt.Sprint(ns)
		}
		f.Calls = append(f.Calls, call)
		awsReply(w, 200, "", map[string]any{"clusterName": c.Name, "principalArn": principal})
	case len(parts) == 6 && parts[4] == "access-policies" && method == http.MethodDelete:
		if entry == nil || entry.Policies == nil {
			notFound("access entry")
			return
		}
		if _, ok := entry.Policies[parts[5]]; !ok {
			notFound("policy")
			return
		}
		delete(entry.Policies, parts[5])
		f.Calls = append(f.Calls, "DisassociateAccessPolicy "+c.Name+" "+shortPolicy(parts[5]))
		awsReply(w, 200, "", map[string]any{})
	default:
		notFound("path")
	}
}

// nodegroups 는 ListNodegroups·DescribeNodegroup·UpdateNodegroupConfig 다.
func (f *FakeAWS) nodegroups(w http.ResponseWriter, method, clusterName string, rest []string, raw []byte) {
	fail := func(errType string) bool {
		if errType == "" {
			return false
		}
		awsReply(w, nodegroupErrors[errType], errType, map[string]string{"message": errType})
		return true
	}
	groups := f.Nodegroups[clusterName]
	find := func(name string) int {
		for i, g := range groups {
			if g.Name == name {
				return i
			}
		}
		return -1
	}
	switch {
	case len(rest) == 0 && method == http.MethodGet:
		if fail(f.NodegroupReadError) {
			return
		}
		names := []string{}
		for _, g := range groups {
			names = append(names, g.Name)
		}
		awsReply(w, 200, "", map[string]any{"nodegroups": names})
	case len(rest) == 1 && method == http.MethodGet:
		if fail(f.NodegroupReadError) {
			return
		}
		i := find(rest[0])
		if i < 0 {
			awsReply(w, 404, "ResourceNotFoundException", map[string]string{"message": "No node group found for name: " + rest[0]})
			return
		}
		g := groups[i]
		awsReply(w, 200, "", map[string]any{"nodegroup": map[string]any{"nodegroupName": g.Name, "clusterName": clusterName,
			"instanceTypes": g.InstanceTypes, "status": g.Status,
			"scalingConfig": map[string]any{"minSize": g.Min, "maxSize": g.Max, "desiredSize": g.Desired}}})
	case len(rest) == 2 && rest[1] == "update-config" && method == http.MethodPost:
		if fail(f.NodegroupUpdateError) {
			return
		}
		i := find(rest[0])
		if i < 0 {
			awsReply(w, 404, "ResourceNotFoundException", map[string]string{"message": "No node group found for name: " + rest[0]})
			return
		}
		var in struct {
			ScalingConfig struct {
				MinSize, MaxSize, DesiredSize int
			} `json:"scalingConfig"`
		}
		_ = json.Unmarshal(raw, &in)
		sc := in.ScalingConfig
		f.Calls = append(f.Calls, fmt.Sprintf("UpdateNodegroupConfig %s %s desired=%d min=%d max=%d", clusterName, rest[0], sc.DesiredSize, sc.MinSize, sc.MaxSize))
		groups[i].Desired, groups[i].Status = sc.DesiredSize, "UPDATING"
		awsReply(w, 200, "", map[string]any{"update": map[string]any{"id": "fake-update", "status": "InProgress", "type": "ConfigUpdate"}})
	default:
		awsReply(w, 404, "ResourceNotFoundException", map[string]string{"message": "path not found"})
	}
}
