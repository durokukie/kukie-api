# 옮긴 범위와 확인한 정도

Kotlin 서버(`durokukie/kukie-server`, `develop`)에서 무엇을 옮겼는지, 무엇으로 같은지 확인했는지, 아직 확인하지 않은 것은 무엇인지 적는다.
도메인을 옮기거나 [응답 비교](compare.md)를 돌리면 이 문서를 고친다.

확인한 정도는 세 단계로 적는다.

| 표시 | 뜻 |
| -- | -- |
| **시험** | Kotlin 통합 시험의 경우를 Go 시험으로 옮겨 진짜 Postgres·Redis 에서 통과했다. 기대값은 Kotlin 코드를 읽고 적었다 |
| **비교** | [응답 비교 잡](compare.md)에서 Kotlin 서버와 같은 요청을 보내 같은 응답이 나왔다. 결과는 [실행 기록](compare.md#실행-기록) |
| **실제** | dev 에서 실제 화면·에이전트·외부 서비스와 붙여 보았다 (7단계) |

## 도메인별

비교 열의 ✅ 는 [2회차 비교](compare.md#2회차--2026-12-12-같은-kotlin-커밋-pr-22-둘째-커밋)(132 단계 중 131 같음, 1 은 알고 있는 차이) 기준이다.

| 도메인 | 경로 | PR | 시험 | 비교 | 실제 |
| -- | -- | -- | -- | -- | -- |
| 뼈대·health | `/actuator/health*` | #1, #2 | ✅ | ✅ | ❌ |
| 로그인 (GitHub) | `/auth/oauth/github`, `/auth/refresh`, `/auth/logout`, `/users/me` | #3 | ✅ (JWT·쿠키·Redis 세션 Lua 를 Kotlin 과 같게) | ✅ (`/users/me`, 토큰 없음·망가짐) — OAuth 교환은 아직 | ❌ |
| Flyway V40 | — | #4 | ✅ | ✅ (두 서버가 각자 만든 같은 스키마 위에서 돈다) | ❌ |
| 팀·초대·초대함 | `/teams/**`, `/inbox/**` | #5 | ✅ | ✅ | ❌ |
| 클러스터 (kubeconfig) | `/clusters/**` | #6, #13 | ✅ (자격 정보 암호문을 JDK 로 만들어 Go 가 푸는 시험 포함) | ✅ | ❌ |
| Kukie OIDC | `/oidc/{teamId}/…` | #14 | ✅ (RFC 7638 kid 예시값) | ✅ (discovery) | ❌ |
| 대화 | `/conversations/**` | #15 | ✅ | ✅ | ❌ |
| 에이전트 내부 API | `/internal/conversations/**`, `/internal/runs/**` | #16 | ✅ | ✅ | ❌ (kukie-agent 를 붙여 보지 않음) |
| 작업 기록 | `/conversations/{id}/worklog(/markdown)` | #17 | ✅ (`WorklogMarkdownTest`, `ChatIntegrationTest` 작업내역 경우) | ✅ | ❌ |
| Action Plan | `/action-plans/**`, `/internal/runs/{id}/plans`, `/internal/plans/**` | #18, #19 | ✅ (`InternalActionPlanIntegrationTest` 19, `ActionPlanIntegrationTest` 6) | ✅ | ❌ |
| 보고서 | `/conversations/{id}/reports`, `/clusters/{id}/weekly-reports`, `/reports/**`, 매분 스케줄러 | #23 | ✅ (`ReportIntegrationTest` 13, `ReportMarkdownTest` 11, `WeeklyReportSchedulerTest` 4, `ReportTest`) | ✅ (보고서 본문까지, [4회차](compare.md#4회차--2026-12-12-pr-23-보고서)) | ❌ |
| 보고서의 AI 정리 | 오픈소스 모델 → Claude(키 있으면) 또는 OpenAI, 프롬프트·답 스키마, 비밀 가리기 | #24 | ✅ (`ReportOutlinePromptTest`, `ClaudeReportOutlineClientTest`, `OpenAiReportOutlineClientTest`, `FallbackReportOutlineClientTest`, `HostingSecretMaskTest` + 오픈소스 모델 클라이언트·Redis 설정 시험) | ✅ (가짜 오픈소스 모델이 받은 요청과 그 답으로 만든 보고서, [5회차](compare.md#5회차--2026-12-12-pr-24-보고서-ai-정리)) | ❌ (실제 Claude·OpenAI·vLLM 으로 안 해 봄) |
| 고객 클러스터 API (kubeconfig 클러스터) | `ClusterApi`: 주소 다시 확인, TLS 검증 끈 클러스터 거절, CA 확인, 토큰·클라이언트 인증서, 리다이렉트 안 따라감, 답 1MiB | #25 | ✅ (Kotlin 에 단독 시험이 없어 진짜 TLS 가짜 서버로 새로 씀: CA·mTLS·리다이렉트·크기·거절 경우) | ✅ (아래 보고서 지표로) | ❌ |
| EKS·OKE 클러스터 토큰 | EKS: 팀의 Kukie OIDC 토큰으로 `AssumeRoleWithWebIdentity`(세션 캐시, 5분 여유) → `aws eks get-token` 과 같은 STS presigned 토큰. OKE: 세션 RSA 키 + OCI 용 OIDC 토큰을 identity domain 에서 UPST 로 맞바꿈(캐시) → `oci ce cluster generate-token` 과 같은 서명 토큰. `CLUSTER_OCI_SIGNINGKEY` 와 JWKS 에 OCI 키 | #26 | ✅ (가짜 STS·가짜 identity domain, OKE 서명은 받은 세션 공개 키로 확인. Kotlin 에 단독 시험 없음) | OKE ✅ (가짜 OCI 로 두 서버가 토큰을 받아 같은 가짜 API 를 읽음, [7회차](compare.md#7회차--2026-12-12-pr-26-eksoke-토큰)). EKS ❌ (Kotlin STS 주소를 바꿀 수 없음) | ❌ (실제 AWS·OCI 계정으로 안 해 봄) |
| 에이전트 클러스터 API·나가는 주소·LLM 설정 | `/internal/clusters/{id}/connection`·`/status`·`/gpu`, `GET /clusters/egress`, `/internal/llm-model` | #28 | ✅ (`InternalClusterIntegrationTest` kubeconfig 경우, `LlmModelIntegrationTest`) | ✅ | ❌ |
| 클러스터 구성 | `GET /clusters/{id}/setup` (EKS: 버전·엔드포인트·애드온·노드 그룹·서브넷, 템플릿 v3 이전이면 permission_required, 그 밖은 unsupported) | #30 | ✅ (`AwsClusterIntegrationTest` 구성 조회 5 경우를 가짜 STS·EKS·EC2 로) | ✅ (kubeconfig 클러스터·남의 팀) | ❌ |
| 이메일 계정 | `POST /users/verification-code`, `POST /users`, `PUT /users/me`, `PUT /users/me/password`, `POST /auth/login`, `POST /auth/password-reset/code`, `POST /auth/password-reset`, SES 메일(인증 코드·재설정 코드·팀 초대) | #31 | ✅ (`TestEmailAccounts`: Kotlin 이 쓰는 Redis 키에서 코드를 읽어 가입·로그인·재설정, 템플릿 시험) | ✅ (메일을 보내지 않는 경우 20 단계, 같은 bcrypt 해시로 로그인·비밀번호 바꾸기) | ❌ (실제 SES 로 안 보냄 — OCI 에는 AWS 자격 증명이 없어 Kotlin 도 못 보낸다) |
| 로그인 나머지 | Google 로그인(`POST /auth/oauth/google`), `POST`·`DELETE /auth/oauth/github/link`, `POST /auth/handoff`, `POST /auth/exchange` | #32 | ✅ (`TestGoogleLogIn`·`TestGitHubLink`·`TestHandoff`: 가짜 Google·GitHub, PKCE, 코드 한 번만) | ✅ (12 단계. 실제 GitHub·Google 을 부르는 경우는 뺌) | ❌ (OCI 에 GOOGLE_CLIENT_ID 가 있는지는 반영 때 본다) |
| 탈퇴 | `DELETE /users/me`: 마지막 관리자 거절, 혼자인 팀 지우기, 개인 대화·보고서·알림·호스팅 에이전트 키 지우기, 서빙 접근 회수, 회원 익명화, 로그인 세션 모두 지우기 | #33 | ✅ (`TestWithdraw`) | ✅ (4 단계, 탈퇴한 회원 행을 두 DB 에서 읽어 비교) | ❌ |
| OCI Cloud Shell 한 줄 OKE 연결 | `POST /clusters/oke/install-code`, `GET /oke/install/{code}/script`, `POST /oke/install/{code}/complete` (Redis 코드 키·Lua 가 Kotlin 과 같다, 셸이 읽는 text/plain 답, 등록 전 클러스터에 닿아 보기) | #34 | ✅ (`OkeInstallIntegrationTest` 13 경우 — Kotlin 의 가짜 probe 대신 TLS 가짜 Kubernetes API 에 진짜로 닿는다, `OkeInstallOptionsTest`, `OkeInstallScriptTest`) | ✅ (#34 비교 다름 0) | ❌ (실제 OCI Cloud Shell 에서 안 돌려 봄) |
| Oracle 계정 연결·OKE 등록 | `POST /clusters/oci/install-code`, `GET /oci/install/{code}/script`, `POST /oci/install/{code}/complete`, `GET /oci/uninstall/{name}/script`, `GET /clusters/oci/connections`, `DELETE /clusters/oci/connections/{id}`, `GET …/{id}/candidates`, `POST …/{id}/clusters` (`HttpOciAccessGateway` 전부: 토큰 교환 거절·접근 거부·닿지 못함, 세션 401 이면 한 번 다시 맞바꿈, 리소스 검색·컴파트먼트 BFS·리전별 후보, kubeconfig 내려받기, 본문 있는 서명. `CLUSTER_OCI_TRUSTKEYMODE`·`SIGNINGCERTIFICATE`·`*ENDPOINT`) | #35 | ✅ (`OciConnectionIntegrationTest` 16 경우·`HttpOciAccessGatewayTest`·`OciInstallScriptTest` — 서명을 확인하는 가짜 OCI 와 TLS 가짜 Kubernetes 에 진짜로 닿는다. 연결 마치기는 고객 identity domain 주소를 가짜로 돌린다) | ✅ (#35 비교 다름 0. 연결 마치기는 검사까지만: 고객 identity domain 주소만 받아 가짜로 돌릴 수 없다) | ❌ (실제 OCI 테넌시로 안 해 봄) |
| AWS 계정 연결·EKS 등록 | `POST`·`GET /clusters/aws/connections`, `DELETE …/{id}`, `GET …/{id}/template`, `POST …/{id}/role`, `POST …/{id}/install-code`, `GET /aws/install/{code}/template`, `POST /aws/install/{code}/complete`, `POST /clusters/aws/candidates`, `POST /clusters/aws` (`AwsEksAccessGateway` 중 이 경로들이 쓰는 것: verify·roleExists·listClusters·describeCluster·registerSelf·selfEntrySettled·unregisterSelf·changeAccessLevel·namespaceStatus. 템플릿 v7 사본을 넣어 `AwsAccessTemplate` 처럼 줄 단위로 채움. Redis `aws-install-code:*` 키가 Kotlin 과 같다. `CLUSTER_AWS_*`, `AWS_ENDPOINT_URL_STS`·`_EKS`·`_EC2`) | #36 | ✅ (`AwsClusterIntegrationTest`·`ConnectAwsRoleIntegrationTest`·`AwsInstallIntegrationTest` 의 연결·등록 경우, `AwsAccessTemplateTest` — Kotlin 의 가짜 gateway 대신 진짜 SDK 호출을 가짜 STS·EKS 로 보내고 namespace 확인은 EKS 토큰으로 TLS 가짜 Kubernetes 에 묻는다) | ✅ (서버마다 가짜 STS·EKS 를 `AWS_ENDPOINT_URL_*` 로 붙여 후보·등록·한 줄 마치기·레벨 바꾸기·해제까지, 가짜 EKS 가 받은 쓰기 호출도 비교) | ❌ (실제 AWS 계정으로 안 해 봄) |
| GPU 노드 그룹·사전 검사 | `GET /clusters/{id}/gpu/node-groups`, `PUT …/node-groups/{name}`, `POST …/gpu/precheck`, `GET …/gpu/precheck/{name}` (`EksGpuAccess`: 연결의 AccessLevel·GpuNodeControl·GpuClusterPattern, `AwsEksAccessGateway` 의 listNodegroupStates·describeNodegroupState·updateNodegroupDesired·createPrecheckJob·getPrecheckPod, `GpuAuditLog`. `CLUSTER_GPU_PRECHECKIMAGE`) | #39 | ✅ (`GpuClusterIntegrationTest` 노드 그룹·사전 검사 경우를 진짜 SDK 호출 → 가짜 EKS 노드 그룹, EKS 토큰 → TLS 가짜 Kubernetes Job·Pod 로. `GpuClusterPatternTest`, `GpuAuditLogTest`, `ServedModelNameTest`) | ✅ (서버마다 가짜 EKS·가짜 Kubernetes. 가짜 EKS 가 받은 쓰기 호출과 만든 Job 본문도 비교) | ❌ (실제 EKS·GPU 노드로 안 해 봄) |
| 모델 후보·즐겨찾기 | `GET /gpu/model-candidates`, `POST /gpu/model-candidates/refresh`, `GET`·`PUT`·`DELETE /clusters/{id}/gpu/model-favorites` (허깅페이스 회사별 다운로드 순 목록 → 규칙으로 거르기 → 회사별 3개 섞기 → 단건으로 크기 읽기, 검증 모델·순위 밖 즐겨찾기 따로 받기, Redis 잠금 `model-candidate:refresh-lock` 과 Lua 가 Kotlin 과 같다. `HUGGINGFACE_APIURL`·`HF_TOKEN`·`HUGGINGFACE_REFRESHCOOLDOWN`·`_REFRESHLOCKTIMEOUT`) | #39 | ✅ (`ModelCandidateIntegrationTest` 23·`ModelFavoriteIntegrationTest` 5 경우를 가짜 허깅페이스 HTTP 서버로, `ModelCandidateRulesTest`(2026-11-03 픽스처 그대로)·`RestHuggingFaceClientTest`) | ✅ (두 서버가 같은 가짜 허깅페이스를 불러 같은 후보·저장 행) | ❌ (실제 허깅페이스로 안 해 봄) |
| 모델 띄우기·대화 | `POST /clusters/{id}/gpu/served-models`, `DELETE …/served-models/{name}`, `POST …/{name}/chat`(SSE), `POST …/{name}/extend`, `POST …/{name}/measure` (ServedModel CRD 만들기·지우기·읽기, resourceVersion 으로 annotation merge patch 3번까지, 시작한 모델 즐겨찾기, 대화: Redis 사용자 잠금 `model-chat:lock:<회원>`·서버당 슬롯, 1MiB 본문 상한, keep-alive·시간 상한, Service 프록시로 vLLM 스트림 옮기기, 줄 1MiB·전체 64MiB. `CLUSTER_GPU_ENGINEIMAGE`·`_ENGINEARGS`·`_CHATTIMEOUT`·`_CHATHEARTBEAT`·`_CHATMAXSTREAMS`) | #42 | ✅ (`GpuClusterIntegrationTest` 모델 경우와 `ModelChatStreamIntegrationTest` 를 진짜 HTTP 서버 → EKS 토큰 → TLS 가짜 Kubernetes(ServedModel·대화 프록시)로, `VllmChatLineTest`·`ModelChatRelayTest`) | ✅ (서버마다 가짜 Kubernetes 를 따로 두고 만든 ServedModel·annotation 패치·모델이 받은 대화 요청과 SSE 본문(숫자 빼고)까지) | ❌ (실제 GPU·오븐으로 안 해 봄) |
| 보고서의 운영 지표 | Prometheus 서비스 찾기(권한 없으면 `monitoring`·등록 namespace), 서비스 프록시 쿼리 10개, 60초 예산 | #25 | ✅ (`PrometheusClusterMetricsReaderTest` 3 + 이름 모양 검사) | ✅ (가짜 Kubernetes API 로 지표 든 주간 보고서 본문, [6회차](compare.md#6회차--2026-12-12-pr-25-고객-클러스터-apiprometheus-지표)) | ❌ (실제 kube-prometheus-stack 으로 안 해 봄) |
| 호스팅 (앱·명령·로그·기록·DB 내보내기·에이전트 로그인·키) | `GET`·`POST /hosting/apps`, `DELETE /hosting/apps/{app}`, `POST …/{app}/redeploy`·`/connect`, `GET …/{app}/deployments/{id}/log`·`/logs`·`/record`, `GET /hosting/history`, `GET /hosting/history/{app}/{generation}/deployments/{id}/log`, `GET`·`POST /hosting/db/exports`, `POST /hosting/membership`, `POST /hosting/agent/login`, `GET /hosting/agent/login/{code}`, `POST …/{code}/approve`·`/deny`, `POST /hosting/agent/token`, `GET /hosting/agent-keys`, `DELETE /hosting/agent-keys/{id}`, 탈퇴 뒤 앱 삭제 명령, 에이전트 키(`hk_`)·에이전트 토큰은 에이전트 API 에서만 받기. S3 상태 버킷·SQS 명령 큐(`HOSTING_STATE_BUCKET`·`HOSTING_COMMANDS_QUEUE_URL`·`HOSTING_GITHUBAPP`·`HOSTING_AGENTPOLLWAIT`, `AWS_ENDPOINT_URL_S3`·`_SQS`), Redis 키(`hosting:agent:*`, `hosting:command:*`)가 Kotlin 과 같다 | #40 | ✅ (`HostingIntegrationTest`·`HostingDataIntegrationTest`·`HostingHistoryIntegrationTest`·`HostingAgentLoginIntegrationTest`·`HostingAgentKeyIntegrationTest`(키 수)·`DeleteAccountHostingDisabledIntegrationTest` 의 경우, `HostingIdentityTest`·`HostingCommandTest` — Kotlin 의 가짜 저장소·큐 대신 진짜 SDK 호출을 가짜 S3·SQS 로) | ✅ (서버마다 가짜 S3·SQS, 큐에 들어온 명령까지) | ❌ (실제 버킷·큐·배포기로 안 해 봄) |
| 호스팅 앱 상세·AI 분석·에이전트 배포 | `GET /hosting/apps/{app}`(시작하지 못한 마지막 배포면 AI 가 고른 시작 명령으로 한 번 더 배포), `POST /hosting/apps/{app}/deployments/{id}/analysis`(오픈소스 모델 → OpenAI, Redis `hosting:analysis:*` 30일, 하루 10번), `POST /hosting/agent/deploys`(폼), `POST …/{id}/start`, `GET …/{id}/wait`(롱 폴, 단계·실패 안내·로그 끝·재시도 따라가기). Redis `hosting:agent:deploy:*`·`active`·`start`·`hosting:start-retry:*` 값이 Kotlin 과 같다 | #41 | ✅ (`HostingAgentDeployIntegrationTest`·`HostingAgentKeyIntegrationTest`·`HostingIntegrationTest`(AI 분석·상세)·`AnalyzeHostingFailureServiceTest`·`HostingStartRetriesTest` 의 경우 — AI 는 가짜 오픈소스 모델, 업로드는 미리 서명한 주소로 가짜 S3 에 진짜 PUT) | ✅ (상세·분석(AI 가 받은 물음까지)·에이전트 배포 만들기·시작·기다리기. 시작 명령 재시도는 뒤에서 돌아 비교하지 않고 Go 시험으로만 본다) | ❌ |
| 서빙 | 관리자: `GET`·`PUT`·`DELETE /clusters/{id}/serving/endpoint`(허용한 공개 HTTPS 호스트의 `/v1` 만, 찾은 주소가 모두 공인), `GET …/serving/info`, `POST`·`DELETE …/connector-credential`, `POST …/invitations`, `GET …/accesses`, `DELETE …/accesses/{id}`, `GET …/accesses/{id}/keys`, `DELETE …/keys/{keyId}`, `GET`·`PATCH …/model-access`, `GET …/usage`, `GET …/usage/overview`. 초대받은 사람: `GET /serving/clusters`, `GET /serving/invitations`, `POST …/{id}/accept`·`/decline`, `GET /serving/accesses/{id}/info`, `GET`·`POST …/keys`, `DELETE …/keys/{keyId}`, `GET …/usage`. OpenAI 모양 입구 `GET /serving/v1/models`·`POST /serving/v1/chat/completions`(`kk_` 키, OpenAI 모양 오류, 키·서버 동시 상한, 연결·무응답·전체 시간, SSE 그대로, 사용량 시작·완료 행). 게이트웨이 내부 API `POST /internal/serving-gateway/connector-bindings`·`connector-credential/renew`·`key-snapshot`·`model-status`·`usage`(`KUKIE_GATEWAY_INTERNAL_TOKEN` 만). 매시 사용량 정리. `SERVING_RELAY_*`·`SERVING_PORTAL_PUBLICAPIBASEURL`·`KUKIE_CONNECTOR_*`. 키 해시(`kk_…` 의 SHA-256 16진수)·커넥터 해시·표 값이 Kotlin 과 같다 | #43 | ✅ (`ServingAccessIntegrationTest`·`ServingApiKeyIntegrationTest`·`ConnectorCredentialIntegrationTest`·`ConnectorModelStatusIntegrationTest`·`ServingModelAccessIntegrationTest`·`GatewayKeySnapshotIntegrationTest`·`ServingUsageIntegrationTest`·`ServingRelayIntegrationTest` 의 주요 경우를 가짜 DNS + TLS 가짜 카운터로, `ServingDestinationPolicyTest`·`ServingRelaySlotsTest`·`ServingAccessTest`·사용량 읽기 단위 시험) | ✅ ([21회차](compare.md#1921회차--2026-12-12-pr-43-서빙). 중계는 카운터에 붙기 전까지: Kotlin 은 루프백을 막고 DNS 를 바꿀 수 없어 성공 경로는 Go 시험만) | ❌ (실제 게이트웨이·카운터로 안 해 봄) |
| GitOps | `/teams/{id}/github-app/**`, `/github-app/setup`, `/clusters/{id}/manifest-repos/**`, `/internal/clusters/{id}/manifest-repos/**` | #20, #21 | ✅ (가짜 GitHub HTTP 서버로 7개 시험 파일) | ✅ | ❌ (실제 `kukie-gitops-dev` 앱으로 안 해 봄) |

## 아직 옮기지 않은 것

| 도메인 | 까닭 / 다음 |
| -- | -- |
| EKS 클러스터를 지울 때 access entry 정리 (`AwsEksAccessGateway` 의 나머지) | 클러스터 삭제는 지금 경고만 남긴다 |

## Kotlin 과 다르게 둔 것 (알고 있는 차이)

| 무엇 | Kotlin | Go | 까닭 |
| -- | -- | -- | -- |
| 필수 설정이 없을 때 (`KUKIE_INTERNAL_TOKEN`, `GITHUB_APP_ID`·`PRIVATE_KEY`) | 서버가 뜨지 않는다 | 뜨고 경고를 남긴다. 그 기능만 401 / 502 | 로컬에서 일부 기능 없이 띄우기 쉽게. 바꿀 수 있다 |
| Action Plan 계획서 `markdown` 의 YAML 글자 모양 | SnakeYAML: 작은따옴표, 80자에서 줄 접기 | yaml.v3: 큰따옴표, 접지 않음 | 칸 순서·값은 같다. 화면(`PlanDetailDialog`)은 이 원문을 그리지 않는다 |
| 시간대 이름 대소문자 (`asia/seoul`) | 거절 | macOS 에서는 받는다 | Go `time.LoadLocation` 이 macOS 파일 시스템을 따른다. 배포 이미지(Linux)는 같다 |
| 검사 둘 이상에 걸린 칸의 오류 문구 (예: 이메일 `"  "` → @NotBlank·@Email) | Hibernate 가 Set 으로 모아 실행마다 다른 문구 | 늘 Kotlin 주석 순서의 첫 문구 | Kotlin 쪽이 정해져 있지 않다. 화면은 `code` 로 판단한다 |
| 비밀 가리기의 `basic <값>` | 앞보기(`(?=…)`)로 숫자·`+/=` 가 섞인 값만 고른다 | RE2 에 앞보기가 없어 찾은 뒤 따로 본다 | 결과는 같다 (`HostingSecretMaskTest` 그대로 통과). `\b`·`\s` 는 둘 다 ASCII 기준 |
| Claude 를 부르는 방법 | Java SDK (`client.beta().messages()`) | Go SDK (`client.Beta.Messages.New`) | 둘 다 공식 SDK. 보내는 칸(`output_config.effort`·`format`, `fallbacks: "default"`, beta `server-side-fallback-2026-07-01`, 키는 `Authorization: Bearer`)은 같다 |
| 쿼리 글자 인코딩 | `URLEncoder` (`*` 그대로, `~` 는 `%7E`) | `url.QueryEscape` (`*` 는 `%2A`, `~` 그대로) | 풀면 같은 쿼리다. Prometheus·API 서버가 같은 값으로 읽는다 |
| AWS 서명 | Java SDK `AwsV4HttpSigner` | Go SDK `v4.Signer.PresignHTTP` | 둘 다 공식 SDK. 서명 헤더 `host;x-k8s-aws-id`, 60초, 빈 본문 해시가 같다 |
| 인증 코드 만들기 | `kotlin.random.Random` | `crypto/rand` | 둘 다 000000~999999, 6자리. Go 쪽이 예측하기 더 어렵다 |
| 템플릿 내려받기 쿼리 `gpuNodeControl` 이 불린 값이 아님 (`?gpuNodeControl=abc`) | Spring 바인딩 오류의 긴 문구 | "잘못된 요청입니다." | 화면은 true·false 만 보낸다. 빈 쿼리 값(`?accessLevel=`)도 Go 는 주지 않은 것으로 본다 |
| 호스팅 GitHub App 변수 이름 | `HOSTING_GITHUBAPP` (Spring 이 `hosting.github-app` 에 붙이는 이름). 오류 문구는 `HOSTING_GITHUB_APP` | 둘 다 받는다 | Kotlin 오류 문구대로 넣어도 뜨게 |
| GPU 감사 로그의 실패 이유 (Kotlin 예외가 아닌 오류) | 예외 클래스 이름 (`IllegalStateException`) | Go 오류 타입 (`*errors.errorString`) | 둘 다 메시지(토큰이 있을 수 있다)를 빼려는 것이다. 정해진 오류는 둘 다 `code` 다 |
| 숫자 칸에 글자·소수 (`storageGi`·`hours`·`desired`·`maxTokens` 에 `"40"`·`40.5`) | Jackson 기본값대로 40 으로 바꿔 받는다 | 400 BAD_REQUEST | 화면은 정수만 보낸다. `gpus` 는 Kotlin 도 정수 토큰만 받아(`WholeNumberDeserializer`) 같다 |
| 모델 대화의 스레드 | 대화마다 가상 스레드 둘(옮기기·심장 박동), 인터럽트로 끊기 | 고루틴 둘, context 취소로 끊기 | 브라우저에 보이는 바이트(`:keep-alive`, `event:`·`data:` 줄)와 끝나는 경우(aborted·timeout·failed)는 같다 |
| 서빙 카운터 연결 | Apache HttpClient 5 (연결 풀, 요청마다 끊음) | `net/http` (연결을 다시 쓸 수 있다, User-Agent 는 Go 기본값) | 카운터가 받는 헤더(`Authorization`, `Accept`, `Accept-Encoding: identity`, `Content-Type`)와 주소 검사·리다이렉트 안 따라감·압축 안 함·시간 상한은 같다 |
| 게이트웨이 본문 숫자 칸에 글자·소수 (`"durationMillis":"5"`, `5.0`), `Instant` 에 숫자 | Jackson 기본값대로 받는다 | 400 BAD_REQUEST | 게이트웨이는 정수와 ISO 시각만 보낸다 |
| 공백 지우기 | Kotlin `trim()` | `strings.TrimSpace` | U+001C~001F, U+0085 처리만 다르다 |

검증 오류 `message` 는 1회차 비교에서 달랐던 것을 고쳤다 (Kotlin 은 Hibernate Validator 기본 문구, 예: `must not be blank`). 새로 찾은 차이는 [compare.md 의 결과](compare.md#실행-기록)에 적고, 받아들이기로 한 것만 이 표로 옮긴다.
