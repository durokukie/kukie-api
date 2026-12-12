// Package config 는 환경변수에서 서버 설정을 읽는다.
//
// 이름은 Kotlin 서버(kukie-server)가 쓰는 것을 그대로 받는다. 같은 쿠버네티스 시크릿(member-env)을
// 그대로 붙여도 뜨게 하려는 것이다. 예: SPRING_DATASOURCE_URL, SPRING_DATA_REDIS_HOST, SERVER_PORT.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Config 는 서버 전체 설정이다. Load 가 한 번 만들고, 그 뒤에는 읽기만 한다.
type Config struct {
	// Port 는 HTTP 서버가 듣는 포트다 (SERVER_PORT, 기본 8080 — Spring 과 같다).
	Port int
	// LogLevel 은 slog 수준이다 (LOG_LEVEL: debug|info|warn|error, 기본 info).
	LogLevel slog.Level
	// LogFormat 은 json(기본, 운영) 또는 text(로컬에서 읽기 쉬움)다 (LOG_FORMAT).
	LogFormat string
	// ShutdownTimeout 은 종료 신호를 받은 뒤 처리 중인 요청을 기다리는 시간이다 (SHUTDOWN_TIMEOUT, 기본 20s).
	ShutdownTimeout time.Duration
	// APIDocs 가 true 면 /openapi.json·/openapi.yaml·/docs 를 연다 (API_DOCS_ENABLED, 기본 false).
	// Kotlin 서버처럼 dev·로컬에서만 켠다.
	APIDocs bool

	Database  Database
	Redis     Redis
	Auth      Auth
	Features  Features
	Cluster   Cluster
	Internal  Internal
	GitHubApp GitHubApp
	Hosting   Hosting
	// Serving 은 서빙 중계·커넥터 자격 설정이다 (Kotlin serving.*).
	Serving Serving
	// HuggingFace 는 모델 후보 갱신이 부른다.
	HuggingFace HuggingFace

	// AI 는 보고서 정리에 쓴다. 키가 다 없으면 보고서는 AI 없는 기본형이다.
	AI AI

	// ReportScheduler 가 true 면 매분 주간 보고서 회차·멈춘 보고서를 본다 (REPORT_SCHEDULER_ENABLED, 기본 true. Kotlin report.scheduler-enabled).
	ReportScheduler bool

	// MailSender 는 메일을 보내는 곳이다 (MAIL_SENDER: ses(기본, Kotlin 과 같다) 또는 log(보내지 않고 로그만, 로컬·시험)).
	MailSender string
	// MailFrom 은 보내는 주소다 (AWS_SES_FROM, 기본 "Kukie <noreply@durokukie.com>", Kotlin aws.ses.from).
	MailFrom string

	// WebAppURL 은 웹 앱 주소다 (WEB_APP_URL. Kotlin 은 프로필 YAML 의 web-app.url). 끝의 / 는 뗀다.
	WebAppURL string
}

// AI 는 보고서를 정리할 모델들이다. 오픈소스 모델이 있으면 먼저, 원래 모델은 Claude 키가 있으면 Claude, 없으면 OpenAI.
type AI struct {
	AnthropicAPIKey string // ANTHROPIC_API_KEY (Kotlin anthropic.api-key)
	OpenAIAPIKey    string // OPENAI_API_KEY (Kotlin openai.api-key)
	// OSS 는 OSS_LLM_BASE_URL·OSS_LLM_API_KEY·OSS_LLM_MODEL (Kotlin oss-llm.*). Redis llm:model 에 저장된 값이 먼저다.
	OSSBaseURL, OSSAPIKey, OSSModel string
	// 보고서 정리 모델과 노력 (Kotlin report.outline-model·claude-model·outline-effort)
	ReportOpenAIModel string // REPORT_OUTLINE_MODEL, 기본 gpt-6-luna
	ReportClaudeModel string // REPORT_CLAUDE_MODEL, 기본 claude-sonnet-5-5
	ReportEffort      string // REPORT_OUTLINE_EFFORT, 기본 medium
}

// GitHubApp 은 GitOps 용 Kukie GitHub App 이다 (Kotlin github-app.*). 로그인용 GitHub OAuth 앱(GITHUB_CLIENT_ID)과 다르다.
type GitHubApp struct {
	// ID·PrivateKey 가 둘 다 있어야 GitHub 을 부른다 (GITHUB_APP_ID, GITHUB_APP_PRIVATE_KEY). 없으면 502 GITHUB_UNAVAILABLE.
	ID         int64
	PrivateKey string
	// Slug 는 설치 링크의 앱 이름이다 (GITHUB_APP_SLUG, 기본 kukie-gitops. Kotlin dev·local 프로필은 kukie-gitops-dev).
	Slug           string
	APIURL, WebURL string // GITHUB_APP_API_URL (https://api.github.com), GITHUB_APP_WEB_URL (https://github.com)
	// 설치 때 사용자 인증(OAuth)을 켜면 넣는다 (GITHUB_APP_CLIENT_ID·SECRET). 없으면 state 발급 뒤 10분 안에 새로 생긴 설치만 묶는다.
	ClientID, ClientSecret string
}

// Configured 는 GitHub 을 부를 수 있는지다.
func (g GitHubApp) Configured() bool { return g.ID > 0 && strings.TrimSpace(g.PrivateKey) != "" }

// Internal 은 에이전트·게이트웨이가 쓰는 내부 API 토큰이다 (Kotlin internal.*). X-Kukie-Internal-Token 헤더로 온다.
type Internal struct {
	// Token 은 에이전트 토큰이다 (KUKIE_INTERNAL_TOKEN). 비어 있으면 내부 API 는 모두 401 이다.
	Token string
	// GatewayToken 은 서빙 게이트웨이 토큰이다 (KUKIE_GATEWAY_INTERNAL_TOKEN). 있으면 Token 과 달라야 한다.
	GatewayToken string
}

// Database 는 Postgres 접속 정보다.
type Database struct {
	// URL 은 pgx 가 읽는 postgres:// 주소다. 비밀번호가 들어 있으니 로그에 찍지 않는다.
	URL string
	// Host 는 로그용으로 남기는 host:port/db 다 (비밀번호 없음).
	Host string
	// IgnoredParams 는 JDBC 주소에 있었지만 pgx 에 넘기지 않은 쿼리 매개변수 이름이다.
	IgnoredParams []string
}

// Redis 는 Redis 접속 정보다.
type Redis struct {
	Addr     string
	Password string
	DB       int
}

// Auth 는 로그인 설정이다. 이름은 Kotlin application.yaml 의 jwt.* · auth.cookie.* · oauth.github.* 와 같다.
type Auth struct {
	// JWTSecret 은 HS256 서명 키다 (JWT_SECRET, 32바이트 이상). Kotlin 과 같은 값이면 서로의 토큰을 읽는다.
	JWTSecret string
	// AccessTTL·RefreshTTL 은 토큰 수명이다 (JWT_ACCESS_TOKEN_EXPIRATION 30m, JWT_REFRESH_TOKEN_EXPIRATION 30d).
	AccessTTL  time.Duration
	RefreshTTL time.Duration
	// CookieSecure 가 true 면 쿠키에 Secure 와 __Host- 접두사를 붙인다 (AUTH_COOKIE_SECURE, 기본 true. 로컬 http 는 false).
	CookieSecure bool
	// GitHubClientID·Secret 은 GitHub OAuth 앱 값이다 (GITHUB_CLIENT_ID, GITHUB_CLIENT_SECRET).
	GitHubClientID     string
	GitHubClientSecret string
	// GoogleClientID·Secret 은 Google OAuth 값이다 (GOOGLE_CLIENT_ID, GOOGLE_CLIENT_SECRET). 없으면 Google 로그인은 401.
	GoogleClientID     string
	GoogleClientSecret string
}

// Validate 는 서버를 띄울 때만 부른다 (migrate 명령은 JWT 가 필요 없다).
func (a Auth) Validate() error {
	if len(a.JWTSecret) < 32 {
		return errors.New("JWT_SECRET 은 32바이트 이상이어야 합니다 (Kotlin 과 같은 값)")
	}
	return nil
}

// Cluster 는 클러스터 연결 설정이다 (Kotlin cluster.*).
type Cluster struct {
	// CredentialKey 는 kubeconfig 자격 정보를 DB 에 암호화할 AES-256 키다 (KUKIE_CREDENTIAL_KEY, base64 32바이트).
	// Kotlin 과 같은 값이어야 서로가 저장한 자격 정보를 푼다.
	CredentialKey string
	// AllowLocal 이 true 면 사설·로컬 주소 클러스터도 받는다 (CLUSTER_ALLOW_LOCAL). Kotlin 은 dev·local 프로필에서 켠다.
	AllowLocal bool

	// OIDCIssuerBase 는 Kukie OIDC 발급자 주소의 앞부분이다 (KUKIE_OIDC_ISSUER_BASE_URL, 기본 <WEB_APP_URL>/oidc).
	// 고객 템플릿 v7 은 https://durokukie.com/oidc/… 과 https://dev.durokukie.com/oidc/… 만 받는다.
	OIDCIssuerBase string
	// OIDCSigningKey 는 PKCS#8 PEM 개인 키다 (KUKIE_OIDC_SIGNING_KEY). 비면 임시 키 (로컬·테스트 전용).
	OIDCSigningKey string
	// OIDCAdditionalPublicKeys 는 키 교체 중 JWKS 에 함께 낼 X.509 PEM 공개 키들이다 (KUKIE_OIDC_ADDITIONAL_PUBLIC_KEYS).
	OIDCAdditionalPublicKeys string
	// OCISigningKey 는 OCI 토큰 교환에 낼 토큰만 따로 서명할 PKCS#8 PEM 개인 키다 (CLUSTER_OCI_SIGNINGKEY, Kotlin cluster.oci.signing-key).
	// 비우면 OIDC 서명 키로 서명한다. OCI 가 ES256 을 받지 않으면 RSA 키를 넣는다.
	OCISigningKey string
	// OCITrustKeyMode 는 고객 테넌시의 신뢰 설정이 공개 키를 어디서 얻는지다 (CLUSTER_OCI_TRUSTKEYMODE: JWKS(기본) 또는 CERTIFICATE, Kotlin cluster.oci.trust-key-mode).
	// JWKS 면 <팀 발급자>/jwks.json 을 가리키고, CERTIFICATE 면 OCISigningCertificate 를 올린다.
	OCITrustKeyMode string
	// OCISigningCertificate 는 OCI 토큰 서명 키의 공개 키를 담은 X.509 PEM 인증서다 (CLUSTER_OCI_SIGNINGCERTIFICATE). CERTIFICATE 일 때만 쓴다.
	OCISigningCertificate string
	// OCI API 주소 틀 (CLUSTER_OCI_CONTAINERENGINEENDPOINT·IDENTITYENDPOINT·QUERYENDPOINT). {region} 을 리전으로 바꾼다. 시험에서만 바꾼다.
	OCIContainerEngineEndpoint, OCIIdentityEndpoint, OCIQueryEndpoint string
	// EgressCIDRs 는 고객이 클러스터 API 허용 목록에 넣을 Kukie 나가는 주소다 (KUKIE_EGRESS_CIDRS, 쉼표로 나눔, Kotlin cluster.egress-cidrs).
	EgressCIDRs string
	// AWSRegion 은 EKS 역할을 맡을 STS 지역이다 (AWS_REGION, 기본 ap-northeast-2).
	AWSRegion string
	// AWS 는 고객 AWS 계정 연결 설정이다 (Kotlin cluster.aws.*).
	AWS AWSConnection
	// GPU 는 Kotlin ClusterGpuProperties (cluster.gpu.*) 다.
	GPU GPU
}

// GPU 는 서버가 고객 클러스터에 만드는 GPU 리소스의 설정이다 (Kotlin ClusterGpuProperties). 이미지는 digest 로 고정한다.
type GPU struct {
	// PrecheckImage 는 사전 검사 Job 의 이미지다 (CLUSTER_GPU_PRECHECKIMAGE). 고객 클러스터가 받을 수 있는지도 같이 본다.
	PrecheckImage string
	// EngineImage·EngineArgs 는 서버가 만드는 ServedModel 의 엔진이다 (CLUSTER_GPU_ENGINEIMAGE, CLUSTER_GPU_ENGINEARGS 쉼표로 나눔).
	EngineImage string
	EngineArgs  []string
	// ChatTimeout 은 대화 하나의 응답 전체 시간 상한이다 (CLUSTER_GPU_CHATTIMEOUT, 기본 PT10M).
	ChatTimeout time.Duration
	// ChatHeartbeat 는 말이 없는 동안 보내는 keep-alive 간격이다 (CLUSTER_GPU_CHATHEARTBEAT, 기본 PT5S).
	// CloudFront origin_read_timeout(60초)보다 짧아야 한다.
	ChatHeartbeat time.Duration
	// ChatMaxStreams 는 서버 한 대가 동시에 옮기는 대화 수다 (CLUSTER_GPU_CHATMAXSTREAMS, 기본 32).
	ChatMaxStreams int
}

// HuggingFace 는 GPU 화면의 모델 후보를 받아 오는 허깅페이스 API 다 (Kotlin HuggingFaceProperties, hugging-face.*).
type HuggingFace struct {
	// APIURL 은 HUGGINGFACE_APIURL (기본 https://huggingface.co/api).
	APIURL string
	// Token 은 HF_TOKEN. 없으면 익명으로 부른다.
	Token string
	// RefreshCooldown 은 성공한 갱신 뒤 다음 갱신까지 기다리는 시간이다 (HUGGINGFACE_REFRESHCOOLDOWN, 기본 PT1M).
	RefreshCooldown time.Duration
	// RefreshLockTimeout 은 갱신이 도는 동안 잠금을 쥐는 시간이다 (HUGGINGFACE_REFRESHLOCKTIMEOUT, 기본 PT5M).
	RefreshLockTimeout time.Duration
}

// AWSConnection 은 Kotlin ClusterAwsProperties 다. 환경 변수 이름은 Spring 이 cluster.aws.* 를 읽는 이름과 같다.
type AWSConnection struct {
	// StackName 은 고객 스택 이름 앞부분이다 (CLUSTER_AWS_STACKNAME, 기본 kukie-access).
	StackName string
	// ConsoleRegion 은 CloudFormation·CloudShell 콘솔을 여는 리전이다 (CLUSTER_AWS_CONSOLEREGION, 기본 ap-northeast-2).
	ConsoleRegion string
	// Regions 는 EKS 를 찾고 등록할 리전들이다 (CLUSTER_AWS_REGIONS, 쉼표로 나눔, 기본 ap-northeast-2).
	Regions []string
	// STSEndpoint·EKSEndpoint·EC2Endpoint 는 AWS 를 부를 주소를 바꾼다 (AWS_ENDPOINT_URL_STS 등, 없으면 AWS_ENDPOINT_URL).
	// AWS SDK 가 읽는 표준 변수와 같아 Kotlin 서버도 같은 값으로 가짜 AWS 를 부른다 (시험·비교용). 비면 진짜 AWS 다.
	STSEndpoint, EKSEndpoint, EC2Endpoint string
}

// Hosting 은 호스팅 배포기가 상태 파일을 적는 S3 버킷과 명령을 꺼내 가는 SQS 큐다 (Kotlin HostingProperties, hosting.*).
// 버킷과 큐가 둘 다 있어야 켜진다. 꺼져 있으면 호스팅 경로는 503 HOSTING_DISABLED 다.
type Hosting struct {
	StateBucket      string // HOSTING_STATE_BUCKET
	CommandsQueueURL string // HOSTING_COMMANDS_QUEUE_URL
	// GitHubApp 은 호스팅용 GitHub App 의 slug 다 (HOSTING_GITHUBAPP, Kotlin hosting.github-app). 켠 서버에서는 꼭 있어야 한다.
	GitHubApp string
	// AgentPollWait 은 에이전트의 토큰 요청을 붙잡는 최대 시간이다 (HOSTING_AGENTPOLLWAIT, 기본 25s).
	AgentPollWait time.Duration
	// AgentDeployWait 은 에이전트의 배포 결과 요청을 붙잡는 최대 시간이다 (HOSTING_AGENTDEPLOYWAIT, 기본 40s).
	AgentDeployWait time.Duration
	// AnalysisModel·AnalysisEffort 는 배포 실패 AI 분석의 OpenAI 모델이다 (HOSTING_ANALYSISMODEL 기본 gpt-6-luna, HOSTING_ANALYSISEFFORT 기본 medium).
	AnalysisModel, AnalysisEffort string
	// S3Endpoint·SQSEndpoint 는 AWS 를 부를 주소를 바꾼다 (AWS_ENDPOINT_URL_S3·_SQS, 없으면 AWS_ENDPOINT_URL). 시험·비교용.
	S3Endpoint, SQSEndpoint string
}

// Enabled 는 Kotlin HostingProperties.enabled 다.
func (h Hosting) Enabled() bool { return h.StateBucket != "" && h.CommandsQueueURL != "" }

// Serving 은 Kotlin ServingRelayProperties·ServingPortalProperties·ConnectorCredentialProperties 다. 이름은 Spring 이 붙이는 환경변수 그대로다.
type Serving struct {
	// AllowedHosts 는 카운터로 받을 호스트다 (SERVING_RELAY_ALLOWEDHOSTS, 쉼표로 나눔, 기본 없음).
	AllowedHosts []string
	// 동시 중계 수: 서버 전체 (SERVING_RELAY_MAXCONNECTIONS, 32), 키 하나 (SERVING_RELAY_MAXCONNECTIONSPERKEY, 4)
	MaxConnections, MaxConnectionsPerKey int
	// 초 단위 상한: 연결 (SERVING_RELAY_CONNECTSECONDS, 5), 무응답 (SERVING_RELAY_IDLESECONDS, 30), 전체 (SERVING_RELAY_TOTALSECONDS, 300)
	ConnectSeconds, IdleSeconds, TotalSeconds int64
	// PublicAPIBaseURL 은 화면에 보여 줄 API 주소다 (SERVING_PORTAL_PUBLICAPIBASEURL). 비면 null.
	PublicAPIBaseURL string
	// 커넥터 자격 수명 (KUKIE_CONNECTOR_CREDENTIAL_LIFETIME, 24h, 24시간 이하), 회전 뒤 겹침 (KUKIE_CONNECTOR_CREDENTIAL_OVERLAP, 30m, 수명보다 짧게),
	// 최소 갱신 간격 (KUKIE_CONNECTOR_RENEW_MIN_INTERVAL, 30s, 겹침보다 짧게)
	CredentialLifetime, CredentialOverlap, RenewMinInterval time.Duration
}

// Features 는 /users/me 가 화면에 알려 주는 켜짐·꺼짐이다. Kotlin 과 같은 변수로 판단한다.
type Features struct {
	// Serving 은 KUKIE_GATEWAY_INTERNAL_TOKEN 이 있으면 true (게이트웨이 API 가 동작한다).
	Serving bool
	// Hosting 은 HOSTING_STATE_BUCKET 과 HOSTING_COMMANDS_QUEUE_URL 이 둘 다 있으면 true.
	Hosting bool
}

// Load 는 실제 환경변수에서 읽는다.
func Load() (Config, error) {
	return LoadFrom(os.Getenv)
}

// LoadFrom 은 getenv 함수로 값을 읽는다. 테스트에서 가짜 환경을 넣으려고 함수로 받는다.
// (Go 에서는 이렇게 "함수를 값으로" 넘기는 일이 흔하다. 인터페이스를 따로 만들 필요가 없다.)
func LoadFrom(getenv func(string) string) (Config, error) {
	env := func(key, def string) string {
		if v := strings.TrimSpace(getenv(key)); v != "" {
			return v
		}
		return def
	}

	var cfg Config
	var errs []error

	port, err := strconv.Atoi(env("SERVER_PORT", "8080"))
	if err != nil || port <= 0 || port > 65535 {
		errs = append(errs, fmt.Errorf("SERVER_PORT 가 올바른 포트가 아닙니다: %q", getenv("SERVER_PORT")))
	}
	cfg.Port = port

	if err := cfg.LogLevel.UnmarshalText([]byte(env("LOG_LEVEL", "info"))); err != nil {
		errs = append(errs, fmt.Errorf("LOG_LEVEL: %w", err))
	}

	cfg.LogFormat = env("LOG_FORMAT", "json")
	if cfg.LogFormat != "json" && cfg.LogFormat != "text" {
		errs = append(errs, fmt.Errorf("LOG_FORMAT 은 json 또는 text 입니다: %q", cfg.LogFormat))
	}

	cfg.APIDocs, err = strconv.ParseBool(env("API_DOCS_ENABLED", "false"))
	if err != nil {
		errs = append(errs, fmt.Errorf("API_DOCS_ENABLED 는 true 또는 false 입니다: %w", err))
	}

	cfg.ShutdownTimeout, err = time.ParseDuration(env("SHUTDOWN_TIMEOUT", "20s"))
	if err != nil {
		errs = append(errs, fmt.Errorf("SHUTDOWN_TIMEOUT: %w", err))
	}

	// DATABASE_URL(postgres://…)이 있으면 그것을 쓰고, 없으면 Spring 의 세 값으로 만든다.
	// 기본값은 docker-compose.yaml 의 로컬 Postgres 다 (kukie-server 의 로컬 컴포즈와 같다).
	if raw := env("DATABASE_URL", ""); raw != "" {
		u, err := url.Parse(raw)
		if err != nil {
			errs = append(errs, fmt.Errorf("DATABASE_URL 을 읽지 못했습니다: %w", err))
		} else {
			cfg.Database = Database{URL: raw, Host: u.Host + u.Path}
		}
	} else {
		db, err := FromJDBC(
			env("SPRING_DATASOURCE_URL", "jdbc:postgresql://localhost:5432/kukie"),
			env("SPRING_DATASOURCE_USERNAME", "kukie"),
			env("SPRING_DATASOURCE_PASSWORD", "kukie"),
		)
		if err != nil {
			errs = append(errs, err)
		}
		cfg.Database = db
	}

	redisDB, err := strconv.Atoi(env("SPRING_DATA_REDIS_DATABASE", "0"))
	if err != nil {
		errs = append(errs, fmt.Errorf("SPRING_DATA_REDIS_DATABASE: %w", err))
	}
	cfg.Redis = Redis{
		Addr:     net.JoinHostPort(env("SPRING_DATA_REDIS_HOST", "localhost"), env("SPRING_DATA_REDIS_PORT", "6379")),
		Password: getenv("SPRING_DATA_REDIS_PASSWORD"),
		DB:       redisDB,
	}

	cfg.Auth = Auth{
		JWTSecret:          getenv("JWT_SECRET"),
		GitHubClientID:     env("GITHUB_CLIENT_ID", ""),
		GitHubClientSecret: env("GITHUB_CLIENT_SECRET", ""),
		GoogleClientID:     env("GOOGLE_CLIENT_ID", ""),
		GoogleClientSecret: env("GOOGLE_CLIENT_SECRET", ""),
	}
	if cfg.Auth.AccessTTL, err = springDuration(env("JWT_ACCESS_TOKEN_EXPIRATION", "30m")); err != nil {
		errs = append(errs, fmt.Errorf("JWT_ACCESS_TOKEN_EXPIRATION: %w", err))
	}
	if cfg.Auth.RefreshTTL, err = springDuration(env("JWT_REFRESH_TOKEN_EXPIRATION", "30d")); err != nil {
		errs = append(errs, fmt.Errorf("JWT_REFRESH_TOKEN_EXPIRATION: %w", err))
	}
	if cfg.Auth.CookieSecure, err = strconv.ParseBool(env("AUTH_COOKIE_SECURE", "true")); err != nil {
		errs = append(errs, fmt.Errorf("AUTH_COOKIE_SECURE: %w", err))
	}

	cfg.Cluster.CredentialKey = getenv("KUKIE_CREDENTIAL_KEY")
	// web-app.url 은 Kotlin 프로필 YAML 에 있다(prod https://durokukie.com, dev https://dev.durokukie.com, local http://localhost:5173)
	webApp := strings.TrimRight(env("WEB_APP_URL", "http://localhost:5173"), "/")
	cfg.WebAppURL = webApp
	cfg.MailSender = env("MAIL_SENDER", "ses")
	if cfg.MailSender != "ses" && cfg.MailSender != "log" {
		errs = append(errs, fmt.Errorf("MAIL_SENDER 는 ses 또는 log 입니다: %q", cfg.MailSender))
	}
	cfg.MailFrom = env("AWS_SES_FROM", "Kukie <noreply@durokukie.com>")
	if cfg.ReportScheduler, err = strconv.ParseBool(env("REPORT_SCHEDULER_ENABLED", "true")); err != nil {
		errs = append(errs, fmt.Errorf("REPORT_SCHEDULER_ENABLED: %w", err))
	}
	cfg.AI = AI{
		AnthropicAPIKey: env("ANTHROPIC_API_KEY", ""), OpenAIAPIKey: env("OPENAI_API_KEY", ""),
		OSSBaseURL: env("OSS_LLM_BASE_URL", ""), OSSAPIKey: env("OSS_LLM_API_KEY", ""), OSSModel: env("OSS_LLM_MODEL", ""),
		ReportOpenAIModel: env("REPORT_OUTLINE_MODEL", "gpt-6-luna"), ReportClaudeModel: env("REPORT_CLAUDE_MODEL", "claude-sonnet-5-5"),
		ReportEffort: env("REPORT_OUTLINE_EFFORT", "medium"),
	}
	cfg.GitHubApp = GitHubApp{
		PrivateKey: getenv("GITHUB_APP_PRIVATE_KEY"), Slug: env("GITHUB_APP_SLUG", "kukie-gitops"),
		APIURL: env("GITHUB_APP_API_URL", "https://api.github.com"), WebURL: env("GITHUB_APP_WEB_URL", "https://github.com"),
		ClientID: getenv("GITHUB_APP_CLIENT_ID"), ClientSecret: getenv("GITHUB_APP_CLIENT_SECRET"),
	}
	if id := getenv("GITHUB_APP_ID"); id != "" {
		if cfg.GitHubApp.ID, err = strconv.ParseInt(id, 10, 64); err != nil || cfg.GitHubApp.ID <= 0 {
			errs = append(errs, fmt.Errorf("GITHUB_APP_ID 는 양수여야 합니다: %q", id))
		}
	}
	cfg.Cluster.OIDCIssuerBase = env("KUKIE_OIDC_ISSUER_BASE_URL", webApp+"/oidc")
	cfg.Cluster.OIDCSigningKey = getenv("KUKIE_OIDC_SIGNING_KEY")
	cfg.Cluster.OIDCAdditionalPublicKeys = getenv("KUKIE_OIDC_ADDITIONAL_PUBLIC_KEYS")
	cfg.Cluster.OCISigningKey = getenv("CLUSTER_OCI_SIGNINGKEY")
	cfg.Cluster.OCITrustKeyMode = strings.ToUpper(env("CLUSTER_OCI_TRUSTKEYMODE", "JWKS"))
	if cfg.Cluster.OCITrustKeyMode != "JWKS" && cfg.Cluster.OCITrustKeyMode != "CERTIFICATE" {
		errs = append(errs, fmt.Errorf("CLUSTER_OCI_TRUSTKEYMODE 는 JWKS 또는 CERTIFICATE 입니다: %q", cfg.Cluster.OCITrustKeyMode))
	}
	cfg.Cluster.OCISigningCertificate = getenv("CLUSTER_OCI_SIGNINGCERTIFICATE")
	if cfg.Cluster.OCITrustKeyMode == "CERTIFICATE" && strings.TrimSpace(cfg.Cluster.OCISigningCertificate) == "" {
		errs = append(errs, errors.New("CLUSTER_OCI_TRUSTKEYMODE 가 CERTIFICATE 면 CLUSTER_OCI_SIGNINGCERTIFICATE 가 있어야 합니다"))
	}
	cfg.Cluster.OCIContainerEngineEndpoint = env("CLUSTER_OCI_CONTAINERENGINEENDPOINT", "https://containerengine.{region}.oraclecloud.com")
	cfg.Cluster.OCIIdentityEndpoint = env("CLUSTER_OCI_IDENTITYENDPOINT", "https://identity.{region}.oraclecloud.com")
	cfg.Cluster.OCIQueryEndpoint = env("CLUSTER_OCI_QUERYENDPOINT", "https://query.{region}.oraclecloud.com")
	cfg.Cluster.AWSRegion = env("AWS_REGION", "ap-northeast-2")
	cfg.Cluster.EgressCIDRs = getenv("KUKIE_EGRESS_CIDRS")
	awsEndpoint := getenv("AWS_ENDPOINT_URL")
	cfg.Cluster.AWS = AWSConnection{
		StackName: env("CLUSTER_AWS_STACKNAME", "kukie-access"), ConsoleRegion: env("CLUSTER_AWS_CONSOLEREGION", "ap-northeast-2"),
		STSEndpoint: env("AWS_ENDPOINT_URL_STS", awsEndpoint), EKSEndpoint: env("AWS_ENDPOINT_URL_EKS", awsEndpoint),
		EC2Endpoint: env("AWS_ENDPOINT_URL_EC2", awsEndpoint),
	}
	for _, r := range strings.Split(env("CLUSTER_AWS_REGIONS", "ap-northeast-2"), ",") {
		if r = strings.TrimSpace(r); r != "" {
			cfg.Cluster.AWS.Regions = append(cfg.Cluster.AWS.Regions, r)
		}
	}
	if len(cfg.Cluster.AWS.Regions) == 0 {
		errs = append(errs, errors.New("CLUSTER_AWS_REGIONS 에 리전이 하나는 있어야 합니다"))
	}
	if cfg.Cluster.AllowLocal, err = strconv.ParseBool(env("CLUSTER_ALLOW_LOCAL", "false")); err != nil {
		errs = append(errs, fmt.Errorf("CLUSTER_ALLOW_LOCAL: %w", err))
	}

	cfg.Cluster.GPU.PrecheckImage = env("CLUSTER_GPU_PRECHECKIMAGE",
		"curlimages/curl:8.11.1@sha256:c1fe1679c34d9784c1b0d1e5f62ac0a79fca01fb6377cdd33e90473c6f9f9a69")
	if !digestPinned.MatchString(cfg.Cluster.GPU.PrecheckImage) {
		errs = append(errs, fmt.Errorf("CLUSTER_GPU_PRECHECKIMAGE 는 @sha256:<64자> 로 고정해야 합니다: %q", cfg.Cluster.GPU.PrecheckImage))
	}
	cfg.Cluster.GPU.EngineImage = env("CLUSTER_GPU_ENGINEIMAGE",
		"vllm/vllm-openai:v0.32.0@sha256:6ee133356d49ed24cee03dd0cda3d3980279a11c107ce3e752c89e76540f41c9")
	if !digestPinned.MatchString(cfg.Cluster.GPU.EngineImage) {
		errs = append(errs, fmt.Errorf("CLUSTER_GPU_ENGINEIMAGE 는 @sha256:<64자> 로 고정해야 합니다: %q", cfg.Cluster.GPU.EngineImage))
	}
	for _, a := range strings.Split(env("CLUSTER_GPU_ENGINEARGS", "--max-model-len,16384,--gpu-memory-utilization,0.92"), ",") {
		if a = strings.TrimSpace(a); a != "" {
			cfg.Cluster.GPU.EngineArgs = append(cfg.Cluster.GPU.EngineArgs, a)
		}
	}
	if len(cfg.Cluster.GPU.EngineArgs) == 0 {
		errs = append(errs, errors.New("CLUSTER_GPU_ENGINEARGS 가 비어 있습니다"))
	}
	if cfg.Cluster.GPU.ChatTimeout, err = springDuration(env("CLUSTER_GPU_CHATTIMEOUT", "PT10M")); err != nil {
		errs = append(errs, fmt.Errorf("CLUSTER_GPU_CHATTIMEOUT: %w", err))
	}
	if cfg.Cluster.GPU.ChatHeartbeat, err = springDuration(env("CLUSTER_GPU_CHATHEARTBEAT", "PT5S")); err != nil || cfg.Cluster.GPU.ChatHeartbeat <= 0 {
		errs = append(errs, fmt.Errorf("CLUSTER_GPU_CHATHEARTBEAT 는 0 보다 긴 기간이어야 합니다: %q", getenv("CLUSTER_GPU_CHATHEARTBEAT")))
	}
	if cfg.Cluster.GPU.ChatMaxStreams, err = strconv.Atoi(env("CLUSTER_GPU_CHATMAXSTREAMS", "32")); err != nil || cfg.Cluster.GPU.ChatMaxStreams < 1 {
		errs = append(errs, fmt.Errorf("CLUSTER_GPU_CHATMAXSTREAMS 는 1 이상이어야 합니다: %q", getenv("CLUSTER_GPU_CHATMAXSTREAMS")))
	}
	cfg.HuggingFace = HuggingFace{APIURL: env("HUGGINGFACE_APIURL", "https://huggingface.co/api"), Token: getenv("HF_TOKEN")}
	if strings.TrimSpace(cfg.HuggingFace.APIURL) == "" {
		errs = append(errs, errors.New("HUGGINGFACE_APIURL 이 비어 있습니다"))
	}
	if cfg.HuggingFace.RefreshCooldown, err = springDuration(env("HUGGINGFACE_REFRESHCOOLDOWN", "PT1M")); err != nil {
		errs = append(errs, fmt.Errorf("HUGGINGFACE_REFRESHCOOLDOWN: %w", err))
	}
	if cfg.HuggingFace.RefreshLockTimeout, err = springDuration(env("HUGGINGFACE_REFRESHLOCKTIMEOUT", "PT5M")); err != nil {
		errs = append(errs, fmt.Errorf("HUGGINGFACE_REFRESHLOCKTIMEOUT: %w", err))
	}

	cfg.Internal = Internal{Token: getenv("KUKIE_INTERNAL_TOKEN"), GatewayToken: getenv("KUKIE_GATEWAY_INTERNAL_TOKEN")}
	// Kotlin InternalProperties 와 같은 규칙: 게이트웨이 토큰이 새면 에이전트 API 까지 열리지 않게 둘이 달라야 한다.
	if g := cfg.Internal.GatewayToken; g != "" && (strings.TrimSpace(g) == "" || g == cfg.Internal.Token) {
		errs = append(errs, errors.New("KUKIE_GATEWAY_INTERNAL_TOKEN 은 공백이 아니어야 하고 KUKIE_INTERNAL_TOKEN 과 달라야 합니다"))
	}

	cfg.Hosting = Hosting{StateBucket: env("HOSTING_STATE_BUCKET", ""), CommandsQueueURL: env("HOSTING_COMMANDS_QUEUE_URL", ""),
		// Kotlin 오류 문구는 HOSTING_GITHUB_APP 이라 그 이름도 받는다
		GitHubApp:     env("HOSTING_GITHUBAPP", env("HOSTING_GITHUB_APP", "")),
		AnalysisModel: env("HOSTING_ANALYSISMODEL", "gpt-6-luna"), AnalysisEffort: env("HOSTING_ANALYSISEFFORT", "medium"),
		S3Endpoint: env("AWS_ENDPOINT_URL_S3", awsEndpoint), SQSEndpoint: env("AWS_ENDPOINT_URL_SQS", awsEndpoint)}
	if cfg.Hosting.AgentPollWait, err = springDuration(env("HOSTING_AGENTPOLLWAIT", "25s")); err != nil {
		errs = append(errs, fmt.Errorf("HOSTING_AGENTPOLLWAIT: %w", err))
	}
	if cfg.Hosting.AgentDeployWait, err = springDuration(env("HOSTING_AGENTDEPLOYWAIT", "40s")); err != nil {
		errs = append(errs, fmt.Errorf("HOSTING_AGENTDEPLOYWAIT: %w", err))
	}
	// 다른 환경의 App 을 설치하게 하면 push 가 그 환경의 배포기로 간다 (Kotlin 은 서버가 뜨지 않는다)
	if cfg.Hosting.Enabled() && cfg.Hosting.GitHubApp == "" {
		errs = append(errs, errors.New("HOSTING_GITHUB_APP must be set when hosting is enabled"))
	}

	cfg.Serving = Serving{PublicAPIBaseURL: env("SERVING_PORTAL_PUBLICAPIBASEURL", "")}
	for _, h := range strings.Split(env("SERVING_RELAY_ALLOWEDHOSTS", ""), ",") {
		if h = strings.TrimSpace(h); h != "" {
			cfg.Serving.AllowedHosts = append(cfg.Serving.AllowedHosts, h)
		}
	}
	for _, v := range []struct {
		key string
		def int64
		to  func(int64)
	}{
		{"SERVING_RELAY_MAXCONNECTIONS", 32, func(n int64) { cfg.Serving.MaxConnections = int(n) }},
		{"SERVING_RELAY_MAXCONNECTIONSPERKEY", 4, func(n int64) { cfg.Serving.MaxConnectionsPerKey = int(n) }},
		{"SERVING_RELAY_CONNECTSECONDS", 5, func(n int64) { cfg.Serving.ConnectSeconds = n }},
		{"SERVING_RELAY_IDLESECONDS", 30, func(n int64) { cfg.Serving.IdleSeconds = n }},
		{"SERVING_RELAY_TOTALSECONDS", 300, func(n int64) { cfg.Serving.TotalSeconds = n }},
	} {
		n, err := strconv.ParseInt(env(v.key, strconv.FormatInt(v.def, 10)), 10, 32)
		if err != nil || n < 1 {
			errs = append(errs, fmt.Errorf("%s 는 1 이상이어야 합니다: %q", v.key, getenv(v.key)))
		}
		v.to(n)
	}
	if cfg.Serving.CredentialLifetime, err = springDuration(env("KUKIE_CONNECTOR_CREDENTIAL_LIFETIME", "24h")); err != nil ||
		cfg.Serving.CredentialLifetime <= 0 || cfg.Serving.CredentialLifetime > 24*time.Hour {
		errs = append(errs, errors.New("KUKIE_CONNECTOR_CREDENTIAL_LIFETIME 는 0 보다 길고 24시간 이하여야 합니다"))
	}
	if cfg.Serving.CredentialOverlap, err = springDuration(env("KUKIE_CONNECTOR_CREDENTIAL_OVERLAP", "30m")); err != nil ||
		cfg.Serving.CredentialOverlap <= 0 || cfg.Serving.CredentialOverlap >= cfg.Serving.CredentialLifetime {
		errs = append(errs, errors.New("KUKIE_CONNECTOR_CREDENTIAL_OVERLAP 는 0 보다 길고 수명보다 짧아야 합니다"))
	}
	if cfg.Serving.RenewMinInterval, err = springDuration(env("KUKIE_CONNECTOR_RENEW_MIN_INTERVAL", "30s")); err != nil ||
		cfg.Serving.RenewMinInterval < 0 || cfg.Serving.RenewMinInterval >= cfg.Serving.CredentialOverlap {
		errs = append(errs, errors.New("KUKIE_CONNECTOR_RENEW_MIN_INTERVAL 은 음수가 아니고 겹침보다 짧아야 합니다"))
	}

	cfg.Features = Features{
		Serving: env("KUKIE_GATEWAY_INTERNAL_TOKEN", "") != "",
		Hosting: cfg.Hosting.Enabled(),
	}

	// errors.Join 은 여러 오류를 하나로 묶는다. 잘못된 값을 한 번에 다 보여 주려는 것이다.
	return cfg, errors.Join(errs...)
}

// FromJDBC 는 Spring 의 JDBC 주소(jdbc:postgresql://host:5432/db?…)를 pgx 가 읽는 postgres:// 주소로 바꾼다.
//
// JDBC 전용 매개변수는 pgx 가 모르는 이름이라 그대로 넘기면 서버 실행 매개변수로 보내져 접속이 실패한다.
// 그래서 sslmode 만 넘기고, ssl=true 는 sslmode=require 로 바꾸고, 나머지는 IgnoredParams 로 알린다.
func FromJDBC(jdbcURL, user, password string) (Database, error) {
	raw, ok := strings.CutPrefix(jdbcURL, "jdbc:")
	if !ok || !strings.HasPrefix(raw, "postgresql://") {
		return Database{}, fmt.Errorf("SPRING_DATASOURCE_URL 은 jdbc:postgresql:// 로 시작해야 합니다")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return Database{}, fmt.Errorf("SPRING_DATASOURCE_URL 을 읽지 못했습니다: %w", err)
	}

	in := u.Query()
	out := url.Values{}
	var ignored []string
	for key := range in {
		switch key {
		case "sslmode":
			out.Set("sslmode", in.Get(key))
		case "ssl":
			if in.Get(key) == "true" && in.Get("sslmode") == "" {
				out.Set("sslmode", "require")
			}
		default:
			ignored = append(ignored, key)
		}
	}

	u.Scheme = "postgres"
	u.User = url.UserPassword(user, password)
	u.RawQuery = out.Encode()

	return Database{URL: u.String(), Host: u.Host + u.Path, IgnoredParams: ignored}, nil
}

// digestPinned 는 Kotlin ClusterGpuProperties 의 @Pattern 이다.
var digestPinned = regexp.MustCompile(`.*@sha256:[a-f0-9]{64}$`)

// springDuration 은 Spring 의 기간 표기(30m, 30d, ISO-8601 의 PT1M)를 읽는다. Go 의 time.ParseDuration 은 "d"(일)와 ISO 를 모른다.
func springDuration(s string) (time.Duration, error) {
	if iso, ok := strings.CutPrefix(strings.ToUpper(s), "PT"); ok && iso != "" {
		return time.ParseDuration(strings.ToLower(iso))
	}
	if days, ok := strings.CutSuffix(s, "d"); ok {
		n, err := strconv.Atoi(days)
		if err != nil || n < 0 {
			return 0, fmt.Errorf("기간을 읽지 못했습니다: %q", s)
		}
		return time.Duration(n) * 24 * time.Hour, nil
	}
	return time.ParseDuration(s)
}
