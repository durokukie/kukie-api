// compare 는 Kotlin 서버와 Go 서버를 각자 빈 DB 로 띄우고 같은 시나리오를 보내 응답을 비교한다.
//
//	go run ./cmd/compare -kotlin-jar ../kukie-server/build/libs/app.jar -go-bin ./bin/server
//
// Postgres 하나(데이터베이스 둘을 만든다)와 Redis 하나(번호 0·1)가 떠 있어야 한다. GitHub Actions 의 compare 잡이 이것을 돌린다.
// 다른 곳이 있으면 1 로 끝난다. -report 를 주면 결과를 Markdown 으로도 쓴다.
package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/jackc/pgx/v5/stdlib"
	goredis "github.com/redis/go-redis/v9"

	"github.com/durokukie/kukie-api/internal/auth"
	"github.com/durokukie/kukie-api/internal/cluster"
	"github.com/durokukie/kukie-api/internal/compare"
	"github.com/durokukie/kukie-api/internal/migrate"
	"github.com/durokukie/kukie-api/internal/testsupport"
)

const (
	jwtSecret     = "compare-secret-0123456789abcdef-0123456789"
	credentialKey = "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8="
	kotlinPort    = "18080"
	goPort        = "18081"
)

// errDifferent 는 다른 곳이 있었다는 뜻이다 (종료 코드 1).
var errDifferent = errors.New("응답이 Kotlin 과 다릅니다")

func main() {
	err := run()
	switch {
	case errors.Is(err, errDifferent):
		fmt.Fprintln(os.Stderr, "compare:", err)
		os.Exit(1)
	case err != nil:
		fmt.Fprintln(os.Stderr, "compare:", err)
		os.Exit(2)
	}
}

func run() error {
	pgURL := flag.String("postgres", "postgres://postgres:postgres@localhost:5432/postgres?sslmode=disable", "관리용 Postgres 주소")
	redisAddr := flag.String("redis", "localhost:6379", "Redis host:port")
	kotlinJar := flag.String("kotlin-jar", "", "kukie-server app.jar")
	goBin := flag.String("go-bin", "", "kukie-api 서버 실행 파일")
	report := flag.String("report", "", "결과 Markdown 을 쓸 파일 (GitHub 이면 $GITHUB_STEP_SUMMARY)")
	logs := flag.String("logs", "compare-logs", "두 서버의 로그를 남길 폴더")
	realServer := flag.String("real-kube-server", "", "진짜 클러스터(kind) API 서버 주소. 있으면 진짜 Prometheus 단계를 붙인다")
	realCA := flag.String("real-kube-ca", "", "그 클러스터의 certificate-authority-data (base64)")
	realToken := flag.String("real-kube-token", "", "services list·services/proxy get 권한이 있는 ServiceAccount 토큰")
	flag.Parse()
	if *kotlinJar == "" || *goBin == "" {
		return errors.New("-kotlin-jar 와 -go-bin 이 필요합니다")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if err := os.MkdirAll(*logs, 0o755); err != nil {
		return err
	}

	// 1. 빈 DB 둘, 비운 Redis 둘
	admin, err := pgxpool.New(ctx, *pgURL)
	if err != nil {
		return err
	}
	defer admin.Close()
	dbURL := map[string]string{}
	for _, name := range []string{"kukie_kotlin", "kukie_go"} {
		if _, err := admin.Exec(ctx, "drop database if exists "+name+" with (force)"); err != nil {
			return err
		}
		if _, err := admin.Exec(ctx, "create database "+name); err != nil {
			return err
		}
		u, _ := url.Parse(*pgURL)
		u.Path = "/" + name
		dbURL[name] = u.String()
	}
	for _, n := range []int{0, 1} {
		if err := goredis.NewClient(&goredis.Options{Addr: *redisAddr, DB: n}).FlushDB(ctx).Err(); err != nil {
			return err
		}
	}
	goDB, err := sql.Open("pgx", dbURL["kukie_go"])
	if err != nil {
		return err
	}
	if err := migrate.Up(ctx, goDB, logger); err != nil {
		return err
	}
	_ = goDB.Close()

	// 2. 서버마다 가짜 GitHub
	kotlinGH, err := testsupport.StartFakeGitHub()
	if err != nil {
		return err
	}
	defer kotlinGH.Close()
	goGH, err := testsupport.StartFakeGitHub()
	if err != nil {
		return err
	}
	defer goGH.Close()

	// 서버마다 가짜 오픈소스 모델 (보고서 AI 정리). 정해 둔 답을 준다
	kotlinLLM, goLLM := testsupport.StartFakeLLM(compare.LLMAnswer), testsupport.StartFakeLLM(compare.LLMAnswer)
	defer kotlinLLM.Close()
	defer goLLM.Close()

	// 두 서버가 함께 읽는 가짜 고객 클러스터 (TLS + Prometheus). 등록은 시나리오에서 kubeconfig 로 한다
	kube := testsupport.StartFakeKubernetes("compare-cluster-token")
	defer kube.Close()
	// 서버마다 가짜 OCI identity domain (OKE 토큰 교환). 주소는 시나리오가 DB 의 연결 정보에 넣는다
	kotlinOCI, goOCI := testsupport.StartFakeOCIDomain(), testsupport.StartFakeOCIDomain()
	defer kotlinOCI.Close()
	defer goOCI.Close()
	// 두 가짜 OCI 에 같은 컴파트먼트·OKE 를 둔다. OKE 의 kubeconfig 는 위의 가짜 Kubernetes 를 가리킨다
	ociEnv := func(f *testsupport.FakeOCIDomain) []string {
		compare.SetUpFakeOCI(f, kube.URL, kube.CAData)
		ce, identity, query := f.Endpoints()
		return []string{"CLUSTER_OCI_CONTAINERENGINEENDPOINT=" + ce, "CLUSTER_OCI_IDENTITYENDPOINT=" + identity, "CLUSTER_OCI_QUERYENDPOINT=" + query}
	}
	// 서버마다 가짜 AWS(STS·EKS). 두 서버 모두 AWS SDK 표준 변수 AWS_ENDPOINT_URL_STS·_EKS 로 이 주소를 부른다.
	// EKS 클러스터 prod 의 API 서버는 위의 가짜 Kubernetes API 다
	// EKS 의 API 서버는 서버마다 따로 둔다: 모델 띄우기·사전 검사가 쓰는 ServedModel·Job 이 서로 섞이지 않게
	kotlinAWS, goAWS := testsupport.StartFakeAWS(), testsupport.StartFakeAWS()
	defer kotlinAWS.Close()
	defer goAWS.Close()
	kotlinEKS, goEKS := testsupport.StartFakeKubernetes("compare-cluster-token"), testsupport.StartFakeKubernetes("compare-cluster-token")
	defer kotlinEKS.Close()
	defer goEKS.Close()
	for f, k := range map[*testsupport.FakeAWS]*testsupport.FakeKubernetes{kotlinAWS: kotlinEKS, goAWS: goEKS} {
		f.Do(func(f *testsupport.FakeAWS) {
			f.Clusters["ap-northeast-2"] = []testsupport.FakeEKSCluster{{Name: "prod", Status: "ACTIVE", Version: "1.33", Endpoint: k.URL, CAData: k.CAData}}
		})
	}
	// 서버마다 가짜 호스팅 상태 버킷(S3)·명령 큐(SQS). 두 서버 모두 AWS SDK 표준 변수 AWS_ENDPOINT_URL_S3·_SQS 로 이 주소(127.0.0.1)를 부른다.
	// 버킷 이름에 밑줄을 넣어 두 SDK 모두 경로 방식(/<버킷>/<키>)으로 부르게 한다
	kotlinHosting, goHosting := testsupport.StartFakeHostingAWS(), testsupport.StartFakeHostingAWS()
	defer kotlinHosting.Close()
	defer goHosting.Close()
	hostingEnv := func(f *testsupport.FakeHostingAWS) []string {
		return []string{"HOSTING_STATE_BUCKET=kukie_hosting_state", "HOSTING_COMMANDS_QUEUE_URL=" + f.QueueURL(), "AWS_ENDPOINT_URL_S3=" + f.URL,
			"AWS_ENDPOINT_URL_SQS=" + f.URL, "HOSTING_GITHUBAPP=kukie-hosting-dev", "HOSTING_AGENTPOLLWAIT=1s", "HOSTING_AGENTDEPLOYWAIT=1s"}
	}
	// GPU 노드 그룹: 서버마다 가짜 EKS 의 prod 에 GPU 그룹 하나, 일반 그룹 하나
	for _, f := range []*testsupport.FakeAWS{kotlinAWS, goAWS} {
		f.Do(func(f *testsupport.FakeAWS) {
			f.Nodegroups["prod"] = []testsupport.FakeNodegroup{
				{Name: "gpu", InstanceTypes: []string{"g6e.xlarge"}, Status: "ACTIVE", Desired: 0, Min: 0, Max: 2},
				{Name: "general", InstanceTypes: []string{"m7g.large"}, Status: "ACTIVE", Desired: 2, Min: 1, Max: 3},
			}
		})
	}
	// 모델 후보: 두 서버가 같은 가짜 허깅페이스를 부른다
	hf := testsupport.StartFakeHuggingFace()
	defer hf.Close()
	compare.SetUpFakeHuggingFace(hf)
	cipher, err := cluster.NewCipher(credentialKey)
	if err != nil {
		return err
	}

	// 3. 두 서버 띄우기
	pg, _ := url.Parse(*pgURL)
	password, _ := pg.User.Password()
	redisHost, redisPort, _ := strings.Cut(*redisAddr, ":")
	common := []string{
		"JWT_SECRET=" + jwtSecret, "KUKIE_CREDENTIAL_KEY=" + credentialKey, "KUKIE_INTERNAL_TOKEN=" + compare.InternalToken,
		"GITHUB_CLIENT_ID=cid", "GITHUB_CLIENT_SECRET=cs", "GOOGLE_CLIENT_ID=gid", "GOOGLE_CLIENT_SECRET=gs",
		"GITHUB_APP_ID=42", "AWS_REGION=ap-northeast-2", "AWS_ACCESS_KEY_ID=compare", "AWS_SECRET_ACCESS_KEY=compare",
		"SPRING_DATA_REDIS_HOST=" + redisHost, "SPRING_DATA_REDIS_PORT=" + redisPort,
		// AI 키는 없다: 보고서는 가짜 오픈소스 모델만 정리한다
		"OSS_LLM_MODEL=compare-model", "OSS_LLM_API_KEY=compare-llm-key", "ANTHROPIC_API_KEY=", "OPENAI_API_KEY=",
		"HUGGINGFACE_APIURL=" + hf.APIURL(), "HF_TOKEN=",
		// 서빙: 게이트웨이 토큰과 카운터로 받을 호스트
		"KUKIE_GATEWAY_INTERNAL_TOKEN=" + compare.GatewayToken, "SERVING_RELAY_ALLOWEDHOSTS=" + compare.ServingAllowedHosts,
		"SERVING_PORTAL_PUBLICAPIBASEURL=https://api.compare.invalid/serving/v1",
	}
	kotlinCmd := exec.CommandContext(ctx, "java", "-jar", *kotlinJar,
		"--server.port="+kotlinPort, "--spring.profiles.active=local", "--report.scheduler-enabled=false",
		"--github-app.api-url="+kotlinGH.URL, "--github-app.web-url="+kotlinGH.URL)
	kotlinCmd.Env = append(os.Environ(), append(common,
		"SPRING_DATASOURCE_URL=jdbc:postgresql://"+pg.Host+"/kukie_kotlin", "SPRING_DATASOURCE_USERNAME="+pg.User.Username(),
		"SPRING_DATASOURCE_PASSWORD="+password, "SPRING_DATA_REDIS_DATABASE=0", "GITHUB_APP_PRIVATE_KEY="+kotlinGH.PEM,
		"OSS_LLM_BASE_URL="+kotlinLLM.URL+"/v1", "AWS_ENDPOINT_URL_STS="+kotlinAWS.URL, "AWS_ENDPOINT_URL_EKS="+kotlinAWS.URL)...)
	kotlinCmd.Env = append(kotlinCmd.Env, ociEnv(kotlinOCI)...)
	kotlinCmd.Env = append(kotlinCmd.Env, hostingEnv(kotlinHosting)...)
	goCmd := exec.CommandContext(ctx, *goBin)
	goCmd.Env = append(os.Environ(), append(common,
		"DATABASE_URL="+dbURL["kukie_go"], "SPRING_DATA_REDIS_DATABASE=1", "SERVER_PORT="+goPort, "LOG_FORMAT=text",
		"AUTH_COOKIE_SECURE=false", "API_DOCS_ENABLED=true", "CLUSTER_ALLOW_LOCAL=true", "REPORT_SCHEDULER_ENABLED=false", "GITHUB_APP_SLUG=kukie-gitops-dev",
		"GITHUB_APP_API_URL="+goGH.URL, "GITHUB_APP_WEB_URL="+goGH.URL, "GITHUB_APP_PRIVATE_KEY="+goGH.PEM,
		"OSS_LLM_BASE_URL="+goLLM.URL+"/v1", "AWS_ENDPOINT_URL_STS="+goAWS.URL, "AWS_ENDPOINT_URL_EKS="+goAWS.URL)...)
	goCmd.Env = append(goCmd.Env, ociEnv(goOCI)...)
	goCmd.Env = append(goCmd.Env, hostingEnv(goHosting)...)
	for name, cmd := range map[string]*exec.Cmd{"kotlin": kotlinCmd, "go": goCmd} {
		f, err := os.Create(*logs + "/" + name + ".log")
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		cmd.Stdout, cmd.Stderr = f, f
		if err := cmd.Start(); err != nil {
			return fmt.Errorf("%s 서버를 띄우지 못했습니다: %w", name, err)
		}
		defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	}
	for name, port := range map[string]string{"kotlin": kotlinPort, "go": goPort} {
		if err := waitHealthy(ctx, "http://localhost:"+port, 4*time.Minute); err != nil {
			return fmt.Errorf("%s 서버가 뜨지 않았습니다 (%s/%s.log 참고): %w", name, *logs, name, err)
		}
		logger.Info("서버가 떴습니다", "server", name)
	}

	// 4. 시나리오
	tokens := map[string]string{}
	issuer := auth.NewTokens(jwtSecret, 30*time.Minute, 30*24*time.Hour)
	for name, id := range compare.Users {
		if tokens[name], err = issuer.Access(uuid.MustParse(id), "compare-"+name); err != nil {
			return err
		}
	}
	target := func(name, port, db string, gh *testsupport.FakeGitHub, llm *testsupport.FakeLLM, oci *testsupport.FakeOCIDomain, fakeAWS *testsupport.FakeAWS,
		fakeHosting *testsupport.FakeHostingAWS, eksKube *testsupport.FakeKubernetes) (*compare.Target, error) {
		pool, err := pgxpool.New(ctx, dbURL[db])
		return &compare.Target{Name: name, URL: "http://localhost:" + port, DB: pool, GitHub: gh, LLM: llm, OCI: oci, AWS: fakeAWS, Hosting: fakeHosting, Kube: eksKube, Cipher: cipher, Tokens: tokens,
			Vars: map[string]string{"kubeServer": kube.URL, "kubeCA": kube.CAData, "kubeToken": kube.Token,
				"realServer": *realServer, "realCA": *realCA, "realToken": *realToken},
			Replace: map[string]string{gh.URL: "<fake-github>", llm.URL: "<fake-llm>", kube.URL: "<fake-kubernetes>", oci.URL: "<fake-oci>",
				hf.URL: "<fake-huggingface>", fakeHosting.URL: "<fake-s3>", eksKube.URL: "<fake-eks-kubernetes>", eksKube.CAData: "<fake-eks-ca>",
				// EKS 클러스터의 지문은 주소·CA 로 만든다. 서버마다 가짜 Kubernetes 가 달라 같은 이름으로 바꾼다
				cluster.Fingerprint(eksKube.URL, &eksKube.CAData): "<eks-fingerprint>"}}, err
	}
	kotlin, err := target("Kotlin", kotlinPort, "kukie_kotlin", kotlinGH, kotlinLLM, kotlinOCI, kotlinAWS, kotlinHosting, kotlinEKS)
	if err != nil {
		return err
	}
	golang, err := target("Go", goPort, "kukie_go", goGH, goLLM, goOCI, goAWS, goHosting, goEKS)
	if err != nil {
		return err
	}
	steps := compare.Scenario()
	if *realServer != "" {
		steps = compare.WithRealPrometheus(steps)
	}
	results := compare.Run(ctx, kotlin, golang, steps, compare.Fixed())
	logger.Info("가짜 Kubernetes 가 OKE·EKS 토큰으로 받은 요청", "oke", kube.OKECalls(), "kotlinEKS", kotlinEKS.EKSCalls(), "goEKS", goEKS.EKSCalls())

	// 5. 결과 (+ 경로 지도)
	text := compare.Report(results)
	if coverage, err := routeCoverage(ctx); err != nil {
		text += "\n경로 지도를 만들지 못했습니다: " + err.Error() + "\n"
	} else {
		text += coverage
	}
	fmt.Print(text)
	if *report != "" {
		if err := appendFile(*report, text); err != nil {
			return err
		}
	}
	for _, r := range results {
		if r.Failed() {
			return errDifferent
		}
	}
	return nil
}

func waitHealthy(ctx context.Context, base string, limit time.Duration) error {
	deadline := time.Now().Add(limit)
	for time.Now().Before(deadline) {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, base+"/actuator/health/liveness", nil)
		if res, err := http.DefaultClient.Do(req); err == nil {
			_, _ = io.Copy(io.Discard, res.Body)
			_ = res.Body.Close()
			if res.StatusCode == http.StatusOK {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return errors.New("시간 초과")
}

func appendFile(path, text string) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	_, err = f.WriteString(text)
	return err
}

// routeCoverage 는 두 서버의 OpenAPI 문서를 받아 Kotlin 경로 중 Go 에 있는 것을 센다.
// Kotlin 은 local 프로필에서 /v3/api-docs, Go 는 API_DOCS_ENABLED 일 때 /openapi.json 을 연다.
func routeCoverage(ctx context.Context) (string, error) {
	fetch := func(u string) ([]compare.Route, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, err
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			return nil, err
		}
		defer func() { _ = res.Body.Close() }()
		if res.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("%s: %d", u, res.StatusCode)
		}
		raw, err := io.ReadAll(res.Body)
		if err != nil {
			return nil, err
		}
		return compare.Routes(raw)
	}
	kotlin, err := fetch("http://localhost:" + kotlinPort + "/v3/api-docs")
	if err != nil {
		return "", err
	}
	golang, err := fetch("http://localhost:" + goPort + "/openapi.json")
	if err != nil {
		return "", err
	}
	return compare.CoverageReport(compare.Coverage(kotlin, golang)), nil
}
