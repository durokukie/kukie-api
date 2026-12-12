// Package app 은 부품을 조립해 HTTP 서버 하나를 만든다. cmd/server 와 통합 시험이 같은 조립을 쓴다.
package app

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/eks"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v5"

	"github.com/durokukie/kukie-api/internal/actionplan"
	"github.com/durokukie/kukie-api/internal/activity"
	"github.com/durokukie/kukie-api/internal/auth"
	"github.com/durokukie/kukie-api/internal/chat"
	"github.com/durokukie/kukie-api/internal/cluster"
	"github.com/durokukie/kukie-api/internal/config"
	"github.com/durokukie/kukie-api/internal/gitops"
	"github.com/durokukie/kukie-api/internal/hosting"
	"github.com/durokukie/kukie-api/internal/httpapi"
	"github.com/durokukie/kukie-api/internal/inbox"
	"github.com/durokukie/kukie-api/internal/llm"
	"github.com/durokukie/kukie-api/internal/mail"
	"github.com/durokukie/kukie-api/internal/modelcatalog"
	"github.com/durokukie/kukie-api/internal/oidc"
	"github.com/durokukie/kukie-api/internal/platform/redis"
	"github.com/durokukie/kukie-api/internal/report"
	"github.com/durokukie/kukie-api/internal/report/outline"
	"github.com/durokukie/kukie-api/internal/serving"
	"github.com/durokukie/kukie-api/internal/store"
	"github.com/durokukie/kukie-api/internal/team"
	"github.com/durokukie/kukie-api/internal/user"
	"github.com/durokukie/kukie-api/internal/verification"
)

// App 은 조립된 서버다. 시험에서 바꿀 부품(GitHub 주소)을 밖으로 내 둔다.
type App struct {
	Echo   *echo.Echo
	API    huma.API
	Health *httpapi.Health
	GitHub *auth.GitHub
	Google *auth.Google
	OIDC   *oidc.Issuer
	// OCI 는 고객 OCI 테넌시에 들어가는 길이다 (시험에서 identity domain 주소를 가짜로 돌린다).
	OCI *cluster.OCIGateway
	// EKS 는 고객 AWS 역할로 EKS 를 다루는 부품이다 (시험에서 기다리는 간격을 줄인다).
	EKS *cluster.EKSTokens
	// Hosting 은 호스팅 일이다 (시험에서 GitHub 주소·기다리는 간격을 바꾼다).
	Hosting *hosting.Service
	// Reports 는 보고서 본문을 뒤에서 만든다. ReportScheduler 는 매분 주간 보고서·멈춘 보고서를 본다 (main 이 띄운다).
	Reports         *report.Generator
	ReportScheduler *report.Scheduler
	// GPU 는 EKS GPU 노드 그룹·사전 검사다 (시험에서 감사 로그를 본다).
	GPU *cluster.GPUService
	// Serving 은 서빙이다. main 이 매시 사용량 정리를 띄운다.
	Serving *serving.Service
}

// New 는 의존성을 손으로 이어 붙인다(수동 의존성 주입). 화살표를 따라가면 무엇이 어디로 가는지 다 보인다.
func New(cfg config.Config, logger *slog.Logger, pool *pgxpool.Pool, rdb *redis.Client) (*App, error) {
	cipher, err := cluster.NewCipher(cfg.Cluster.CredentialKey)
	if err != nil {
		return nil, err
	}
	oidcKeys := oidc.Ephemeral()
	if cfg.Cluster.OIDCSigningKey != "" {
		if oidcKeys, err = oidc.ParseKeys(cfg.Cluster.OIDCSigningKey, cfg.Cluster.OIDCAdditionalPublicKeys); err != nil {
			return nil, err
		}
	} else {
		logger.Warn("OIDC 서명 키가 없어 임시 키를 만듭니다. 재시작하면 바뀌므로 배포한 곳에서는 KUKIE_OIDC_SIGNING_KEY 를 넣어야 합니다")
	}
	issuer := oidc.NewIssuer(cfg.Cluster.OIDCIssuerBase, oidcKeys, 5*time.Minute)
	if cfg.Cluster.OCISigningKey != "" {
		ociKeys, err := oidc.ParseKeys(cfg.Cluster.OCISigningKey, "")
		if err != nil {
			return nil, fmt.Errorf("CLUSTER_OCI_SIGNINGKEY: %w", err)
		}
		issuer.WithOCIKeys(ociKeys)
	}
	if cfg.Cluster.OCITrustKeyMode == "CERTIFICATE" {
		if err := issuer.WithOCICertificate(cfg.Cluster.OCISigningCertificate); err != nil {
			return nil, fmt.Errorf("CLUSTER_OCI_SIGNINGCERTIFICATE: %w", err)
		}
	}
	// 호스팅: 배포기의 S3 상태 버킷을 읽고 SQS 명령 큐에 넣는다. 꺼져 있어도 부품은 만든다(호출 전에 503 으로 막는다)
	hc := cfg.Hosting
	hostingAWS, err := hosting.NewAWS(context.Background(), hosting.AWSConfig{Region: cfg.Cluster.AWSRegion, Bucket: hc.StateBucket, QueueURL: hc.CommandsQueueURL,
		S3Endpoint: hc.S3Endpoint, SQSEndpoint: hc.SQSEndpoint}, logger)
	if err != nil {
		return nil, fmt.Errorf("호스팅 AWS: %w", err)
	}
	// 배포 실패 AI 분석: 오픈소스 모델(Redis llm:model 이 먼저)을 먼저, 답이 없으면 OpenAI (Kotlin FallbackHostingFailureAnalyzer)
	analyzer := hosting.NewAnalyzer(hosting.AnalyzerConfig{OSS: llm.Targets{Redis: rdb.Client, Logger: logger,
		Config: llm.Config{BaseURL: cfg.AI.OSSBaseURL, APIKey: cfg.AI.OSSAPIKey, Model: cfg.AI.OSSModel}},
		OpenAIAPIKey: cfg.AI.OpenAIAPIKey, Model: hc.AnalysisModel, Effort: hc.AnalysisEffort}, logger)
	hostingSvc := hosting.NewService(hosting.Deps{DB: pool, Redis: rdb.Client, State: hostingAWS, Uploads: hostingAWS, Queue: hostingAWS, Logger: logger,
		Analyzer: analyzer},
		hosting.Settings{Enabled: hc.Enabled(), GitHubApp: hc.GitHubApp, AgentPollWait: hc.AgentPollWait, AgentDeployWait: hc.AgentDeployWait,
			WebAppURL: cfg.WebAppURL, GitHubClientID: cfg.Auth.GitHubClientID, GitHubClientSecret: cfg.Auth.GitHubClientSecret})
	tokens := auth.NewTokens(cfg.Auth.JWTSecret, cfg.Auth.AccessTTL, cfg.Auth.RefreshTTL)
	cookies := auth.NewCookies(cfg.Auth.CookieSecure, cfg.Auth.AccessTTL, cfg.Auth.RefreshTTL)
	sessions := auth.NewSessionStore(rdb.Client, cfg.Auth.RefreshTTL)
	github := auth.NewGitHub(cfg.Auth.GitHubClientID, cfg.Auth.GitHubClientSecret)
	google := auth.NewGoogle(cfg.Auth.GoogleClientID, cfg.Auth.GoogleClientSecret)
	authn := auth.NewAuthenticator(tokens, cookies, activity.NewRecorder(rdb.Client, logger)).WithAgentKeys(hostingSvc.Keys())
	// 메일: Kotlin 처럼 AWS SES 로 보낸다. 자격 증명은 SDK 기본 순서(IRSA·환경 변수)로 찾고, 없으면 보낼 때 실패한다
	var mailer mail.Sender = mail.Log{Logger: logger}
	if cfg.MailSender == "ses" {
		if mailer, err = mail.NewSES(context.Background(), cfg.Cluster.AWSRegion, cfg.MailFrom); err != nil {
			return nil, fmt.Errorf("SES: %w", err)
		}
	}
	codes := verification.NewStore(rdb.Client)
	authSvc := auth.NewService(pool, tokens, sessions, github).WithEmail(codes, mailer).
		WithGoogle(google).WithHandoff(rdb.Client)
	teamSvc := team.NewService(pool, team.NewLinkCodec(cfg.Auth.JWTSecret), team.MailMailer{Sender: mailer, WebAppURL: cfg.WebAppURL})
	chatSvc := chat.NewService(pool)
	internal := auth.NewInternalGuard(cfg.Internal.Token)
	planSvc := actionplan.NewService(pool)
	var githubApp gitops.Gateway = gitops.Unconfigured{}
	if g := cfg.GitHubApp; g.Configured() {
		if githubApp, err = gitops.NewGitHub(gitops.GitHubConfig{AppID: g.ID, PrivateKey: g.PrivateKey, APIURL: g.APIURL, WebURL: g.WebURL,
			ClientID: g.ClientID, ClientSecret: g.ClientSecret}, logger); err != nil {
			return nil, err
		}
	} else {
		logger.Warn("GITHUB_APP_ID·GITHUB_APP_PRIVATE_KEY 가 없어 GitOps 의 GitHub 호출은 502 GITHUB_UNAVAILABLE 을 줍니다")
	}
	addresses := cluster.NewAddressChecker(cfg.Cluster.AllowLocal)
	// EKS·OKE 클러스터의 토큰: 서버가 읽을 때(보고서 지표)와 에이전트에 줄 때(연결 정보) 같이 쓴다
	awsCfg := cfg.Cluster.AWS
	var stsOpts []func(*sts.Options)
	var eksOpts []func(*eks.Options)
	var ec2Opts []func(*ec2.Options)
	if awsCfg.STSEndpoint != "" {
		stsOpts = append(stsOpts, func(o *sts.Options) { o.BaseEndpoint = aws.String(awsCfg.STSEndpoint) })
	}
	if awsCfg.EKSEndpoint != "" {
		eksOpts = append(eksOpts, func(o *eks.Options) { o.BaseEndpoint = aws.String(awsCfg.EKSEndpoint) })
	}
	if awsCfg.EC2Endpoint != "" {
		ec2Opts = append(ec2Opts, func(o *ec2.Options) { o.BaseEndpoint = aws.String(awsCfg.EC2Endpoint) })
	}
	eksTokens := cluster.NewEKSTokens(store.New(pool), issuer, cfg.Cluster.AWSRegion, stsOpts...).
		WithAWSEndpoints(eksOpts, ec2Opts).WithLogger(logger)
	ociGateway := cluster.NewOCIGateway(store.New(pool), cipher, issuer, cluster.OCIEndpoints{ContainerEngine: cfg.Cluster.OCIContainerEngineEndpoint,
		Identity: cfg.Cluster.OCIIdentityEndpoint, Query: cfg.Cluster.OCIQueryEndpoint}, logger)
	clusterTokens := map[string]cluster.TokenSource{
		"EKS": eksTokens,
		"OKE": ociGateway,
	}
	clusterSvc := cluster.NewService(pool, logger, cipher, addresses)
	egress := cluster.ParseEgress(cfg.Cluster.EgressCIDRs)
	// OCI Cloud Shell 한 줄 연결: 코드는 Redis 에 Kotlin 과 같은 키로 두고, 등록 전에 클러스터에 닿아 본다
	probe := cluster.NewHTTPProbe(addresses, egress)
	installSvc := cluster.NewInstallService(clusterSvc, rdb.Client, cfg.WebAppURL, probe)
	ociSvc := cluster.NewOCIService(clusterSvc, rdb.Client, ociGateway, issuer, probe, cfg.WebAppURL, logger)
	// AWS 계정 연결: 고객 역할을 Kukie OIDC 토큰으로 맡고(우리 AWS 자격 증명 없이), CloudShell 한 줄 코드는 Redis 에 Kotlin 과 같은 키로 둔다
	awsSvc := cluster.NewAWSService(pool, logger, cipher, addresses, eksTokens, issuer, rdb.Client, cluster.AWSSettings{
		StackName: awsCfg.StackName, ConsoleRegion: awsCfg.ConsoleRegion, Regions: awsCfg.Regions, WebAppURL: cfg.WebAppURL})
	// GPU 화면: EKS 노드 그룹·사전 검사는 고객 역할로, 모델 후보는 허깅페이스에서 (Kotlin GpuClusterController·ModelCandidateController)
	catalog := modelcatalog.NewService(pool, rdb.Client, modelcatalog.NewRestHuggingFace(cfg.HuggingFace.APIURL, cfg.HuggingFace.Token, logger),
		modelcatalog.Settings{RefreshCooldown: cfg.HuggingFace.RefreshCooldown, RefreshLockTimeout: cfg.HuggingFace.RefreshLockTimeout}, logger)
	gpu := cfg.Cluster.GPU
	gpuSvc := cluster.NewGPUService(pool, cipher, eksTokens, cluster.GPUSettings{PrecheckImage: gpu.PrecheckImage, WebAppURL: cfg.WebAppURL,
		EngineImage: gpu.EngineImage, EngineArgs: gpu.EngineArgs, ChatTimeout: gpu.ChatTimeout, ChatHeartbeat: gpu.ChatHeartbeat,
		ChatMaxStreams: gpu.ChatMaxStreams}, logger).WithRedis(rdb.Client).WithFavorites(catalog)
	reports := report.NewGenerator(pool, outline.New(outline.Config{
		AnthropicAPIKey: cfg.AI.AnthropicAPIKey, OpenAIAPIKey: cfg.AI.OpenAIAPIKey,
		OSS:         llm.Config{BaseURL: cfg.AI.OSSBaseURL, APIKey: cfg.AI.OSSAPIKey, Model: cfg.AI.OSSModel},
		OpenAIModel: cfg.AI.ReportOpenAIModel, ClaudeModel: cfg.AI.ReportClaudeModel, Effort: cfg.AI.ReportEffort,
	}, rdb.Client, logger), report.NewPrometheusReader(cluster.NewHTTPAPI(cipher, addresses, clusterTokens), logger), logger)
	gitopsSvc := gitops.NewService(pool, rdb.Client, githubApp, gitops.Config{JWTSecret: cfg.Auth.JWTSecret, Slug: cfg.GitHubApp.Slug,
		GitHubWebURL: cfg.GitHubApp.WebURL, WebAppURL: cfg.WebAppURL}, logger)

	withdrawal := user.NewWithdrawal(pool, sessions)
	withdrawal.AfterCommit = hostingSvc.Withdrawn

	sv := cfg.Serving
	servingSvc := serving.NewService(pool, cipher, serving.Settings{AllowedHosts: sv.AllowedHosts, MaxConnections: sv.MaxConnections,
		MaxConnectionsPerKey: sv.MaxConnectionsPerKey, ConnectSeconds: sv.ConnectSeconds, IdleSeconds: sv.IdleSeconds, TotalSeconds: sv.TotalSeconds,
		PublicAPIBaseURL: sv.PublicAPIBaseURL, CredentialLifetime: sv.CredentialLifetime, CredentialOverlap: sv.CredentialOverlap,
		RenewMinInterval: sv.RenewMinInterval}, logger)

	health := httpapi.NewHealth(map[string]httpapi.Pinger{"db": pool, "redis": rdb}, logger)
	e, api := httpapi.New(httpapi.Deps{
		Logger:  logger,
		Health:  health,
		APIDocs: cfg.APIDocs,
		Modules: []httpapi.Module{
			auth.NewHandler(authSvc, cookies, authn),
			user.NewHandler(pool, cfg.Features, authn, user.NewAccounts(pool, codes, mailer), authSvc).
				WithWithdrawal(withdrawal, cookies),
			team.NewHandler(teamSvc, authn, team.NewGuard(pool)),
			inbox.NewHandler(pool, authn),
			issuer,
			cluster.NewHandler(clusterSvc, authn, egress, eksTokens),
			cluster.NewInstallHandler(installSvc, ociSvc, authn),
			cluster.NewShellHandler(installSvc, ociSvc),
			cluster.NewAWSHandler(awsSvc, authn),
			cluster.NewAWSShellHandler(awsSvc),
			cluster.NewInternalHandler(clusterSvc, internal, authn, clusterTokens),
			cluster.NewGPUHandler(gpuSvc, authn),
			modelcatalog.NewHandler(catalog, authn),
			llm.NewHandler(llm.Targets{Redis: rdb.Client, Logger: logger,
				Config: llm.Config{BaseURL: cfg.AI.OSSBaseURL, APIKey: cfg.AI.OSSAPIKey, Model: cfg.AI.OSSModel}}, internal),
			chat.NewHandler(chatSvc, authn),
			chat.NewInternalHandler(chatSvc, authn, internal),
			actionplan.NewInternalHandler(planSvc, internal),
			actionplan.NewHandler(planSvc, authn, chat.CanReadSession),
			gitops.NewHandler(gitopsSvc, authn, team.NewGuard(pool)),
			gitops.NewReposHandler(gitopsSvc, authn, internal),
			report.NewHandler(report.NewService(pool, rdb.Client, reports), authn),
			hosting.NewHandler(hostingSvc, authn),
			serving.NewHandler(servingSvc, authn),
			// 게이트웨이 토큰으로 만든 가드다. 에이전트 토큰으로는 열리지 않는다 (Kotlin @GatewayApi)
			serving.NewGatewayHandler(servingSvc, auth.NewInternalGuard(cfg.Internal.GatewayToken)),
		},
	})
	return &App{Echo: e, API: api, Health: health, GitHub: github, Google: google, OIDC: issuer, OCI: ociGateway, EKS: eksTokens, Hosting: hostingSvc,
		Reports: reports, ReportScheduler: report.NewScheduler(pool, reports, logger), GPU: gpuSvc, Serving: servingSvc}, nil
}
