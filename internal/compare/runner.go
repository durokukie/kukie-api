package compare

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/durokukie/kukie-api/internal/cluster"
	"github.com/durokukie/kukie-api/internal/testsupport"
)

// Target 은 비교할 서버 하나와 그 서버만 쓰는 DB·가짜 GitHub 이다.
type Target struct {
	Name   string
	URL    string
	DB     *pgxpool.Pool
	GitHub *testsupport.FakeGitHub
	LLM    *testsupport.FakeLLM
	// OCI 는 이 서버만 쓰는 가짜 OCI identity domain, Cipher 는 두 서버와 같은 자격 정보 암호 키다 (DB 에 OKE 클러스터를 바로 넣을 때).
	OCI *testsupport.FakeOCIDomain
	// AWS 는 이 서버만 쓰는 가짜 STS·EKS 다.
	AWS *testsupport.FakeAWS
	// Hosting 은 이 서버만 쓰는 가짜 호스팅 상태 버킷(S3)·명령 큐(SQS)다.
	Hosting *testsupport.FakeHostingAWS
	// Kube 는 이 서버의 EKS prod 가 가리키는 가짜 Kubernetes API 다 (사전 검사 Job·Pod, ServedModel, 모델 대화).
	Kube   *testsupport.FakeKubernetes
	Cipher *cluster.Cipher
	Tokens map[string]string // 회원 이름 → access token
	Vars   map[string]string // 앞 단계 응답에서 꺼낸 값
	// Replace 는 서버마다 다른 글자를 같은 이름으로 바꾼다 (가짜 GitHub 주소 등)
	Replace map[string]string

	norm *Normalizer
}

// Step 은 요청 하나다. Hook 이 있으면 요청 대신 그것을 부른다 (DB 에 바로 넣기, 가짜 GitHub 설정 등).
type Step struct {
	Name   string
	As     string // 회원 이름. "agent" 면 내부 토큰만, "agent:<회원>" 이면 내부 토큰과 그 회원 토큰. 비면 인증 없이
	Method string
	Path   string // {{var}} 를 Vars 로 채운다
	Body   string // 같음
	// Form 이면 Body 를 폼(application/x-www-form-urlencoded)으로 보낸다 (에이전트의 curl).
	Form bool
	Save map[string]string // var → 응답 JSON 경로 (a.b.0.c)
	Hook func(ctx context.Context, t *Target) error
	// Inspect 가 있으면 요청 대신 그 값을 응답 본문으로 보고 비교한다 (가짜 모델이 받은 요청 등).
	Inspect func(t *Target) any
	// Digits 면 본문 글자의 숫자를 # 로 바꾼 뒤 비교한다 (진짜 클러스터 지표처럼 몇 초 차이로 값이 바뀌는 것).
	Digits bool
	// Want 가 있으면 두 서버의 본문이 서로 같을 뿐 아니라 이 값과도 같아야 한다 (둘 다 똑같이 실패하는 것을 막는다).
	Want any
	// Ignore 는 본문(객체)에서 빼고 비교할 칸이다 (서버마다 따로 재는 경과 초 등).
	Ignore []string
	// Known 은 알고 받아들인 차이의 까닭이다. 있으면 달라도 실패로 세지 않는다.
	Known string
}

// Response 는 비교에 쓰는 응답이다 (정규화한 뒤).
type Response struct {
	Status      int
	ContentType string
	Headers     map[string]string
	Body        any
}

// Result 는 단계 하나의 비교 결과다.
type Result struct {
	Step             Step
	Kotlin, Go       Response
	Differences      []string
	KotlinErr, GoErr error
}

// Failed 는 받아들이지 않은 차이가 있는지다.
func (r Result) Failed() bool {
	return r.Step.Known == "" && (len(r.Differences) > 0 || r.KotlinErr != nil || r.GoErr != nil)
}

// InternalToken 은 두 서버에 똑같이 준 에이전트 토큰이다.
var InternalToken = "compare-agent-token"

var client = &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}}

func (t *Target) fill(s string) string {
	for k, v := range t.Vars {
		s = strings.ReplaceAll(s, "{{"+k+"}}", v)
	}
	return s
}

// Do 는 단계를 이 서버에 보낸다.
func (t *Target) Do(ctx context.Context, s Step) (Response, error) {
	if s.Hook != nil {
		return Response{}, s.Hook(ctx, t)
	}
	if s.Inspect != nil {
		v := s.Inspect(t)
		// 한 번 JSON 으로 돌려 응답과 같은 모양(map·[]any·float64)으로 만든다
		raw, err := json.Marshal(v)
		if err != nil {
			return Response{}, err
		}
		var decoded any
		_ = json.Unmarshal(raw, &decoded)
		return Response{Status: http.StatusOK, Headers: map[string]string{}, Body: t.norm.Value(decoded)}, nil
	}
	if strings.Contains(t.fill(s.Path), "{{") {
		return Response{}, fmt.Errorf("채우지 못한 값: %s", t.fill(s.Path))
	}
	var body io.Reader
	if s.Body != "" {
		body = strings.NewReader(t.fill(s.Body))
	}
	req, err := http.NewRequestWithContext(ctx, s.Method, t.URL+t.fill(s.Path), body)
	if err != nil {
		return Response{}, err
	}
	if s.Body != "" {
		req.Header.Set("Content-Type", "application/json")
		if s.Form {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
	}
	user := s.As
	// "key:<변수>" 는 앞 단계에서 받은 호스팅 에이전트 키(hk_…)로 부른다
	if v, ok := strings.CutPrefix(user, "key:"); ok {
		req.Header.Set("Authorization", "Bearer "+t.Vars[v])
		user = ""
	}
	// "gateway" 는 서빙 게이트웨이 토큰만
	if user == "gateway" {
		req.Header.Set("X-Kukie-Internal-Token", GatewayToken)
		user = ""
	}
	if rest, ok := strings.CutPrefix(user, "agent"); ok {
		req.Header.Set("X-Kukie-Internal-Token", InternalToken)
		user = strings.TrimPrefix(rest, ":")
	}
	if user == "bad-token" {
		req.Header.Set("Authorization", "Bearer not.a.jwt")
		user = ""
	}
	if user != "" {
		token, ok := t.Tokens[user]
		if !ok {
			return Response{}, fmt.Errorf("모르는 회원 %q", user)
		}
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := client.Do(req)
	if err != nil {
		return Response{}, err
	}
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		return Response{}, err
	}
	out := Response{Status: res.StatusCode, ContentType: res.Header.Get("Content-Type"), Headers: map[string]string{}}
	for _, h := range []string{"Location", "Content-Disposition", "Cache-Control"} {
		if v := res.Header.Get(h); v != "" {
			out.Headers[h] = t.norm.String(v)
		}
	}
	var decoded any
	if len(bytes.TrimSpace(raw)) > 0 {
		if json.Unmarshal(raw, &decoded) != nil {
			decoded = string(raw) // JSON 이 아니면 글자 그대로 (Markdown 등)
		}
	}
	for name, path := range s.Save {
		// "~bearer" 는 글 응답 "Authorization: Bearer <값>" 의 값이다 (에이전트 키 받기)
		if text, ok := decoded.(string); ok && path == "~bearer" {
			if m := bearerLine.FindStringSubmatch(text); m != nil {
				t.Vars[name] = m[1]
			}
			continue
		}
		if v, ok := lookup(decoded, path); ok {
			t.Vars[name] = fmt.Sprint(v)
			// 클라우드 셸 연결 코드는 서버마다 다른 난수다. 이 응답부터 그 변수 이름으로 바꿔 비교한다
			// AWS 연결의 ExternalId 도 서버마다 다른 난수다
			// 호스팅 에이전트 로그인 코드·pollToken 과 에이전트 배포 id 도 서버마다 다른 난수다
			if installCode.MatchString(t.Vars[name]) || externalID.MatchString(t.Vars[name]) || loginCode.MatchString(t.Vars[name]) ||
				pollToken.MatchString(t.Vars[name]) || deployID.MatchString(t.Vars[name]) ||
				precheckJob.MatchString(t.Vars[name]) || measureRequest.MatchString(t.Vars[name]) {
				t.Replace[t.Vars[name]] = "<" + name + ">"
			}
		}
	}
	if location := res.Header.Get("Location"); location != "" {
		t.Vars["location"] = location
	}
	if m, ok := decoded.(map[string]any); ok {
		for _, k := range s.Ignore {
			delete(m, k)
		}
	}
	out.Body = t.norm.Value(decoded)
	if s.Digits {
		out.Body = hashDigits(out.Body)
	}
	return out, nil
}

// lookup 은 a.b.0.c 경로의 값이다.
func lookup(v any, path string) (any, bool) {
	for _, part := range strings.Split(path, ".") {
		switch t := v.(type) {
		case map[string]any:
			var ok bool
			if v, ok = t[part]; !ok {
				return nil, false
			}
		case []any:
			i, err := strconv.Atoi(part)
			if err != nil || i < 0 || i >= len(t) {
				return nil, false
			}
			v = t[i]
		default:
			return nil, false
		}
	}
	if f, ok := v.(float64); ok && f == float64(int64(f)) {
		return int64(f), true
	}
	return v, true
}

// Run 은 단계마다 Kotlin 다음 Go 로 보내고 비교한다. 두 서버의 상태가 같은 순서로 쌓인다.
func Run(ctx context.Context, kotlin, golang *Target, steps []Step, fixed map[string]string) []Result {
	kotlin.norm, golang.norm = NewNormalizer(fixed), NewNormalizer(fixed)
	kotlin.norm.replace, golang.norm.replace = kotlin.Replace, golang.Replace
	results := make([]Result, 0, len(steps))
	for _, s := range steps {
		r := Result{Step: s}
		r.Kotlin, r.KotlinErr = kotlin.Do(ctx, s)
		r.Go, r.GoErr = golang.Do(ctx, s)
		if s.Want != nil && r.KotlinErr == nil && r.GoErr == nil {
			want := normalizedWant(s.Want)
			for name, got := range map[string]any{"Kotlin": r.Kotlin.Body, "Go": r.Go.Body} {
				for _, d := range Diff(want, got) {
					r.Differences = append(r.Differences, name+" 가 기대와 다름: "+d)
				}
			}
		}
		if s.Hook == nil && r.KotlinErr == nil && r.GoErr == nil {
			r.Differences = append(r.Differences, Diff(
				map[string]any{"status": float64(r.Kotlin.Status), "contentType": mediaType(r.Kotlin.ContentType), "headers": anyMap(r.Kotlin.Headers), "body": r.Kotlin.Body},
				map[string]any{"status": float64(r.Go.Status), "contentType": mediaType(r.Go.ContentType), "headers": anyMap(r.Go.Headers), "body": r.Go.Body},
			)...)
		}
		results = append(results, r)
	}
	return results
}

// mediaType 은 Content-Type 을 비교할 모양으로 맞춘다 (charset 표기 차이 "; charset=UTF-8" 과 ";charset=UTF-8" 는 같다).
func mediaType(ct string) string {
	return strings.ToLower(strings.ReplaceAll(ct, " ", ""))
}

func anyMap(m map[string]string) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// installCode 는 클라우드 셸 한 줄 연결 코드(256비트 base64url) 모양이다.
var installCode = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

// externalID 는 AWS 연결의 ExternalId(kukie-<16자리 16진수>) 모양이다.
var externalID = regexp.MustCompile(`^kukie-[0-9a-f]{16}$`)

// 호스팅 에이전트 로그인 코드(ABCD-EFGH), pollToken, 에이전트 배포 id(40자리 16진수) 모양이다.
var (
	loginCode  = regexp.MustCompile(`^[A-HJ-NP-Z2-9]{4}-[A-HJ-NP-Z2-9]{4}$`)
	pollToken  = regexp.MustCompile(`^pt_[A-Za-z0-9_-]{43}$`)
	deployID   = regexp.MustCompile(`^[0-9a-f]{40}$`)
	bearerLine = regexp.MustCompile(`Authorization: Bearer (\S+)`)
)

// precheckJob 은 사전 검사 Job 이름(kukie-gpu-precheck-<epoch 초>) 모양이다.
var precheckJob = regexp.MustCompile(`^kukie-gpu-precheck-[0-9]+$`)

// measureRequest 는 측정 요청 값(m-<epoch 초>) 모양이다.
var measureRequest = regexp.MustCompile(`^m-[0-9]{9,}$`)

var digits = regexp.MustCompile(`\d+(\.\d+)?`)

// hashDigits 는 글자 안의 숫자를 # 로 바꾼다.
func hashDigits(v any) any {
	switch x := v.(type) {
	case string:
		return digits.ReplaceAllString(x, "#")
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = hashDigits(e)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = hashDigits(e)
		}
		return out
	}
	return v
}

// normalizedWant 는 기대값을 응답과 같은 모양(JSON 을 거친 값)으로 만든다.
func normalizedWant(v any) any {
	raw, _ := json.Marshal(v)
	var out any
	_ = json.Unmarshal(raw, &out)
	return out
}
