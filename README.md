# kukie-api

Kukie API 서버([durokukie/kukie-server](https://github.com/durokukie/kukie-server), Kotlin·Spring Boot)를 **Go 로 다시 짜는** 저장소다.
배우려고 시작했고, 다 옮기면 지금 서버와 갈아 끼울 수 있게 만든다.

## 두 가지 약속

갈아 끼울 수 있으려면 바깥에서 보기에 똑같아야 한다.

1. **같은 HTTP API.** 기준은 [kukie-electron `docs/api-spec.md`](https://github.com/durokukie/kukie-electron/blob/develop/docs/api-spec.md)다.
   주소, JSON 모양(서버는 camelCase), 오류 `{"code","message"}`, 쿠키 이름(`__Host-` 접두사 쿠키 등)을 그대로 맞춘다.
   화면은 Caddy 를 거쳐 부르고 Caddy 가 `/api` 를 떼므로, 이 서버는 `/teams` 처럼 앞에 `/api` 가 없는 경로를 받는다.
2. **같은 Postgres 스키마.** kukie-server 의 Flyway 마이그레이션(지금 V1~V40)을 그대로 옮겨 왔다. 같은 DB 에 붙어도 된다.
   넘겨받는 방법은 [docs/db-migrations.md](docs/db-migrations.md).

환경변수 이름도 Kotlin 서버와 같다(`SPRING_DATASOURCE_URL`, `SPRING_DATA_REDIS_HOST`, `SERVER_PORT` …). 로그인은 `JWT_SECRET`(32바이트 이상, Kotlin 과 같은 값이면 서로의 토큰을 읽는다), `AUTH_COOKIE_SECURE`, `GITHUB_CLIENT_ID`·`GITHUB_CLIENT_SECRET` 을 쓴다. 클러스터는 `KUKIE_CREDENTIAL_KEY`(자격 정보 암호화, Kotlin 과 같은 값)와 `CLUSTER_ALLOW_LOCAL` 을 쓴다. Kotlin 은 dev·local 프로필 YAML 에서 `allow-local` 을 켜므로, dev 에 띄울 때는 `CLUSTER_ALLOW_LOCAL=true` 를 따로 줘야 한다. 같은 까닭으로 `WEB_APP_URL`(OIDC 발급자 주소의 기본값)도 dev·prod 에서는 따로 준다. 같은 시크릿을 붙여도 뜬다.

## 스택

| Spring 에서 | 여기서 |
| -- | -- |
| Spring MVC | [Echo v5](https://echo.labstack.com) (라우터) + [Huma v2](https://huma.rocks) (핸들러 입출력·검증) |
| springdoc (Swagger) | Huma 가 핸들러에서 OpenAPI 를 만든다 → `api/openapi.yaml` |
| Bean Validation | Huma 구조체 태그 (`minLength`, `format:"email"` …) |
| JPA | [sqlc](https://sqlc.dev) — SQL 을 쓰면 Go 코드가 생긴다 (`db/queries` → `internal/store`) |
| Flyway | [goose](https://github.com/pressly/goose) — Flyway 이력을 넘겨받는다 |
| HikariCP | pgx (`pgxpool`) |
| Spring Data Redis | go-redis |
| Spring Security · JWT | golang-jwt + Echo 미들웨어 (2단계) |
| 쿠버네티스 · 클라우드 | client-go, AWS SDK v2, OCI Go SDK (4·5단계) |
| Logback | `log/slog` (표준 라이브러리) |
| JUnit · Testcontainers | `testing` + testify, testcontainers-go |

## 폴더

```
cmd/server        서버 main
cmd/migrate       스키마 올리기 main (한 번 돌고 끝남)
internal/config   환경변수 → 설정
api/openapi.yaml   코드에서 뽑은 API 설명서 (make openapi)
internal/app       부품 조립 (서버와 통합 시험이 같이 씀)
internal/apperr    공통 오류 타입 {code, message}
internal/auth      로그인: JWT, 쿠키, 리프레시 세션(Redis), GitHub OAuth, 인증 미들웨어
internal/user      회원 (/users/me)
internal/team      팀·멤버·초대, 팀 역할 검사(Guard), 주간 보고서 일정
internal/inbox     받은 초대함·알림
internal/oidc      Kukie OIDC 발급자: 서명 키, discovery·JWKS, AWS 역할용 토큰
internal/cluster   클러스터 등록(kubeconfig)·읽기·바꾸기·삭제, 자격 정보 암호화, API 서버 주소 검사
internal/jsontime  Kotlin LocalDateTime·LocalTime 과 같은 JSON 시간
internal/activity  활성 사용자 기록 (Redis HyperLogLog)
internal/httpapi  Echo + Huma 조립: 미들웨어, 오류 모양, /actuator/health, 도메인별 경로 목록(routes.go)
internal/migrate  goose + Flyway 넘겨받기
internal/platform Postgres·Redis 연결
internal/store    sqlc 가 만든 코드 (손으로 고치지 않음)
db/migrations     스키마 (Flyway V1~V40 사본 + 앞으로의 goose 파일)
db/queries        sqlc 가 읽는 SQL
```

핸들러 쓰는 규칙(Kotlin 과 같은 응답을 내려고 지키는 것)은 [docs/handlers.md](docs/handlers.md).

무엇을 옮겼고 어디까지 확인했는지는 [docs/porting.md](docs/porting.md), Kotlin 서버와 응답을 직접 비교하는 잡은 [docs/compare.md](docs/compare.md).

`internal/` 아래 패키지는 이 모듈 밖에서 import 할 수 없다(Go 가 막아 준다). 도메인을 옮길 때마다 `internal/<도메인>` 을 만들고 `routes.go` 의 목록에 붙인다.

## 로컬에서 돌리기

필요한 것: Go 1.27+, Docker(맥은 colima 도 됨), `brew install sqlc golangci-lint`.

```bash
cp .env.example .env   # 로그를 읽기 쉬운 text 로
make up                # Postgres 18 · Redis 8 (kukie-server 컴포즈와 같은 계정·포트)
make migrate           # 빈 DB 에 스키마를 올린다
make run               # http://localhost:8080
curl localhost:8080/actuator/health   # {"status":"UP","groups":["liveness","readiness"]}
open http://localhost:8080/docs     # API 설명서 화면 (.env 의 API_DOCS_ENABLED=true)
```

| 명령 | 하는 일 |
| -- | -- |
| `make test` | 빠른 테스트 (컨테이너 시험 제외) |
| `make test-all` | Postgres 컨테이너 시험까지 |
| `make lint` / `make fmt` | golangci-lint |
| `make openapi` | 핸들러를 바꾼 뒤 `api/openapi.yaml` 다시 뽑기 |
| `make sqlc` | `db/queries` 를 고친 뒤 코드 다시 만들기 |
| `make image` | 지금 기계 아키텍처로 이미지 (amd64·arm64 는 CI 가 확인) |

## health

Spring Actuator 와 같은 주소·모양이다. 쿠버네티스 probe(kukie-manifest `base/member/deployment.yaml`)를 그대로 쓸 수 있다.

| 주소 | 보는 것 | 응답 |
| -- | -- | -- |
| `/actuator/health` | Postgres · Redis | `200 {"status":"UP","groups":["liveness","readiness"]}`, 하나라도 실패하면 `503 DOWN` |
| `/actuator/health/liveness` | 프로세스 | `200 {"status":"UP"}` |
| `/actuator/health/readiness` | 종료 중인지 | `200 UP`, 종료 신호 뒤 `503 OUT_OF_SERVICE` |

## 로드맵

1. **뼈대** — 끝. 설정, 로그, 정상 종료, health, Postgres·Redis, sqlc·goose, 멀티 아키텍처 이미지, CI, Huma
2. **GitHub 로그인** — GitHub 분 끝. JWT·쿠키·리프레시 세션을 Kotlin 과 같게. `POST /auth/oauth/github`, `POST /auth/refresh`, `DELETE /auth/logout`, `GET /users/me`. 이메일·Google·handoff 는 아직
3. **팀 · 멤버 · 초대 · 초대함** — 끝. `/teams` 15개, `/inbox` 2개. 초대 메일 발송은 아직 (로그만)
4. **클러스터 목록** — 끝.
5. **클러스터 연결** — kubeconfig 등록·바꾸기, Kukie OIDC 발급자(discovery·JWKS·토큰) 끝. 다음은 EKS(STS·access entry)·OKE·setup
6. **나머지 도메인** ← 지금. 대화 `/conversations` 만들기·목록·상세·이름 바꾸기·삭제, 작업 기록(JSON·Markdown), 에이전트 내부 API(`/internal/conversations`, `/internal/runs`, `X-Kukie-Internal-Token`) 끝. Action Plan(`/action-plans`, `/internal/plans`), GitOps(GitHub App 설치, `/clusters/{clusterId}/manifest-repos`, 에이전트 레포 토큰) 끝. 보고서(`/reports`, 주간 보고서 스케줄러, AI 정리, Prometheus 운영 지표)도 끝 — 서버가 고객 클러스터를 읽는 길은 kubeconfig 클러스터만, EKS·OKE 는 토큰 발급을 옮긴 뒤. 그 뒤 호스팅, 서빙, 모델 목록 …
7. dev 에서 Kotlin 서버와 나란히 띄워 비교
8. 갈아 끼우기

계획과 진행 기록은 Linear 「Kukie Server Go」 프로젝트의 문서에 적는다.
