# Kotlin ↔ Go 응답 비교

옮긴 API 가 Kotlin 서버와 **정말 같은 응답**을 내는지 직접 보는 장치다. Go 시험은 Kotlin 시험을 옮긴 것이라,
Kotlin 동작을 잘못 읽었으면 코드와 시험이 함께 틀릴 수 있다. 이 장치는 그런 경우를 잡는다.

- 코드: [`cmd/compare`](../cmd/compare/main.go)(두 서버 띄우기), [`internal/compare`](../internal/compare)(시나리오·정규화·비교·보고)
- 잡: [`.github/workflows/compare.yml`](../.github/workflows/compare.yml) — PR 마다, 그리고 Actions 화면에서 손으로(`kotlin_ref` 를 골라)
- 결과: 잡 요약(Summary)의 표. 두 서버 로그는 `compare-logs` artifact

## 어떻게 도나

```mermaid
flowchart LR
  subgraph GitHub Actions ubuntu-latest
    PG[("Postgres 18<br/>kukie_kotlin · kukie_go")]
    RD[("Redis 8<br/>DB 0 · DB 1")]
    KJ["Kotlin 서버<br/>kukie-server develop 을 bootJar"] --> PG
    KJ --> RD
    GO["Go 서버<br/>go build ./cmd/server"] --> PG
    GO --> RD
    FK1["가짜 GitHub (Kotlin 용)"]
    FK2["가짜 GitHub (Go 용)"]
    KJ --> FK1
    GO --> FK2
    FKB["가짜 Kubernetes API (TLS, 둘이 함께)"]
    KJ --> FKB
    GO --> FKB
    FL1["가짜 오픈소스 모델 (Kotlin 용)"]
    FL2["가짜 오픈소스 모델 (Go 용)"]
    KJ --> FL1
    GO --> FL2
    C["cmd/compare<br/>같은 시나리오를 차례로"] --> KJ
    C --> GO
  end
```

1. 빈 데이터베이스 둘(`kukie_kotlin`, `kukie_go`)을 만들고 Redis 번호 0·1 을 비운다. Kotlin 은 뜨면서 Flyway 로, Go 는 `migrate.Up`(goose)으로 같은 스키마를 만든다.
2. 서버마다 [가짜 GitHub](../internal/testsupport/github.go)를 하나씩 띄운다. 두 서버가 같은 GitHub 상태를 보게 하려고 따로 둔다.
   두 서버가 함께 읽는 [가짜 Kubernetes API](../internal/testsupport/kubernetes.go)(TLS)도 띄운다. Prometheus Operator 서비스 하나와 Prometheus 쿼리에 정해 둔 값을 준다. 시나리오가 이 서버를 CA·토큰이 든 kubeconfig 로 등록하고 주간 보고서를 만든다.
   서버마다 [가짜 OCI identity domain](../internal/testsupport/kubernetes.go)(UPST 토큰 교환)도 띄운다. 시나리오가 그 주소를 Oracle 계정 연결로 DB 에 넣고 OKE 클러스터를 만든다. 가짜 Kubernetes API 는 OKE 토큰 모양(서명한 `cluster_request` 주소)도 받는다.
   CI 는 **진짜 클러스터**도 띄운다: kind 에 kube-prometheus-stack(Grafana·Alertmanager 끔, 15초 수집)을 깔고, `services` list·`services/proxy` get 만 되는 ServiceAccount 토큰을 만든다. 시나리오 끝에서 두 서버가 이 클러스터를 등록하고 진짜 Prometheus 를 읽어 주간 보고서를 만든다(`-real-kube-*` 플래그가 있을 때만).
   보고서 AI 정리용 [가짜 오픈소스 모델](../internal/testsupport/llm.go)(`/v1/chat/completions`)도 서버마다 하나씩 띄우고 `OSS_LLM_BASE_URL` 로 붙인다. 늘 같은 답(`LLMAnswer`)을 주고, 받은 요청을 적어 둔다. Claude·OpenAI 키는 주지 않는다 (Kotlin 쪽 주소를 바꿀 수 없어서).
3. 두 서버를 같은 값으로 띄운다: `JWT_SECRET`, `KUKIE_CREDENTIAL_KEY`, `KUKIE_INTERNAL_TOKEN`, GitHub App id·키, 로컬 프로필(쿠키 `Secure` 끔, 로컬 클러스터 주소 허용, `kukie-gitops-dev`), 보고서 스케줄러 끔.
4. 회원 셋(`admin`, `bob`, `carol`)을 두 DB 에 **같은 id** 로 넣고, 같은 비밀값으로 access token 을 만든다 (Kotlin 은 access token 을 서명만 보므로 한 토큰이 두 서버에 통한다).
5. [시나리오](../internal/compare/scenarios.go)의 단계마다 Kotlin 에 보내고 이어서 Go 에 보낸다. 앞 단계 응답의 id 를 꺼내 다음 단계 주소에 쓴다(`{{team}}` 등). 두 서버의 상태는 같은 순서로 쌓인다.
6. 단계마다 **상태 코드, Content-Type, 주요 헤더(Location·Content-Disposition·Cache-Control), JSON 본문**을 비교한다.
   진짜 클러스터 지표는 두 서버가 읽는 몇 초 사이에도 값이 바뀌므로 `Digits` 단계로 숫자를 `#` 로 바꿔 모양만 비교한다. 대신 `Want` 단계가 "지표 표·노드·CPU·메모리 줄이 있고 '읽지 못함'이 아니다"를 **두 서버 각각에** 요구한다 — 둘이 똑같이 실패해서 "같음"으로 지나가는 것을 막는다.
   `Inspect` 단계는 요청을 보내지 않고 각 서버 쪽 값(가짜 모델이 받은 요청 목록)을 본문처럼 비교한다. 그래서 **AI 에 보낸 프롬프트·스키마·모델·토큰 한도**가 글자 단위로 같은지 본다.
7. 끝나면 **경로 지도**를 만든다: Kotlin `/v3/api-docs` 와 Go `/openapi.json` 의 경로(메서드 + 경로, 변수 이름은 지움)를 묶음별로 맞대어 "옮김 / 아직(Go 는 404)"을 표로 적는다. 남은 일이 숫자로 보이고, 빠뜨린 경로를 잡는다. 실패로 세지는 않는다.

## 비교 전에 모양만 남기는 값 (정규화)

두 서버가 만드는 값 중 매번 달라지는 것만 바꾼다. 나머지 글자·숫자·칸은 모두 같아야 한다.

| 값 | 바꾼 모양 | 보는 것 |
| -- | -- | -- |
| 서버가 만든 UUID | `<id1>`, `<id2>` … (처음 나온 순서) | 같은 순서로 같은 대상을 가리키는지 |
| 미리 넣은 회원 id | `<user:admin>` 등 | |
| `2026-12-12T01:23:45.12Z` | `<instant>` | Jackson Instant 모양인지 |
| `2026-12-12T01:23:45.123456` | `<datetime>` | 시간대 없는 LocalDateTime 모양인지 |
| `…+00:00` | `<offset-datetime>` | |
| `2026-12-12 14:08:33` (Markdown) | `<local-time>` | |
| JWT (state 등) | `<jwt>` | |
| `ghs_…` 설치 토큰 | `<github-token>` | |
| 계획 code 의 분 `ap-261212-0524` | `ap-<minute>` | 뒤의 도구 이름은 그대로 비교 |
| 32자리 16진수 nonce | `<nonce>` | |
| 클라우드 셸 연결 코드 (`Save` 로 꺼낸 43자 base64url) | `<okeCode>` 처럼 그 변수 이름 | 그 뒤 응답·스크립트에 같은 코드가 같은 자리에 나오는지 |
| 가짜 GitHub·모델·Kubernetes 주소 | `<fake-github>`, `<fake-llm>`, `<fake-kubernetes>`, `<fake-oci>` | 서버마다 다른 포트 |
| 호스팅 에이전트 로그인 코드·pollToken·에이전트 배포 id (`Save` 로 꺼낸 값) | 그 변수 이름 (`<code1>`, `<poll1>` …) | |
| 호스팅 에이전트 키 `hk_…` | `<agent-key>` | |
| 서빙 API 키 `kk_…`, 그 앞 12자, 64자리 16진수(커넥터 자격·SHA-256) | `<serving-key>`, `<serving-key-prefix>`, `<sha256>` | |
| 팀 DB 내보내기 id `20261110T000000Z-0a1b2c3d` | `<export-id>` | |
| S3 미리 서명한 주소의 쿼리 | `?<presigned …>`: 서명·시각·자격 증명·`x-id`·체크섬 칸을 빼고 남은 칸(만료, 서명한 헤더, `response-content-disposition`)을 이름순으로 | 두 SDK 의 쿼리 순서·덧붙이는 칸이 다르다 |
| 가짜 S3·SQS 주소 | `<fake-s3>` | |
| `2026-12-12 14:08` (보고서 기간) | `<local-minute>` | |
| `12-12 14:08` (보고서 변경 표) | `<short-time>` | |
| `2026-12-12` (날짜) | `<date>` | |

`Content-Type` 은 공백만 지우고 비교한다 (`text/markdown;charset=UTF-8` 과 `text/markdown; charset=UTF-8` 를 같게).
JSON 객체의 키 순서는 보지 않는다.

## 시나리오에 담은 것

한 줄로 걷는 시나리오 하나다 (약 120 단계). 앞에서 만든 팀·클러스터·대화를 뒤에서 쓴다.

| 묶음 | 단계 |
| -- | -- |
| 기본·오류 모양 | health, 없는 경로 404, 잘못된 메서드 405, 토큰 없음·망가진 토큰 401, `/users/me` |
| 팀 | 만들기(정상·공백·51자·빈 본문·깨진 JSON), 목록, 남의 팀 403, uuid 아닌 경로, 초대(정상·중복·이메일 아님), 보낸 초대, 초대함, 수락·거절, 멤버, 이름·일정·역할 바꾸기, 역할 알림 |
| 클러스터 | kubeconfig 등록(정상·같은 대상·kubeconfig 아님·팀원), 목록, 하나, 남의 것 404, 대화 수, 이름 바꾸기·바꿀 것 없음·이름 겹침 |
| 대화 | 만들기(정상·공유·클러스터 없음·kube- namespace·팀 다름), 목록, 남의 private 404, 이름 바꾸기, 공유 대화 권한 |
| 에이전트 | 내부 토큰 없음, 사용자 토큰 없음, 요청 시작·재시도·다른 내용·진행 중 새 요청·kind 틀림, requestId 찾기, 맥락(chat·approve), 진행 기록(메시지·응답·큰 숫자·첫 메시지 제목), 끊기 두 가지, 레포 연결 상태 |
| Action Plan | 만들기·같은 호출, DRAFT 에서 start 409, 예행, 승인 요청, 다른 호출 승인 409, 승인(표기만 다른 같은 호출), 실행, 결과, run 의 계획, 화면 목록·상세, 없는 계획 |
| 작업 기록 | JSON(Asia/Seoul), Markdown(Asia/Seoul, 모르는 시간대) |
| 보고서 | OKE 클러스터의 지표 든 주간 보고서와 서버마다 OCI 토큰 교환 횟수, Prometheus 가 있는 클러스터 등록·지표 든 주간 보고서 본문(노드·가용률·CPU·메모리·재시작 많은 파드), AI 가 받은 물음(보고서마다 프롬프트·스키마), AI 정리가 들어간 본문, 대화 보고서 만들기·기다리기·앞의 것 다시 주기, 본문(Markdown) 비교, 목록, 고치기·낡은 version·제목 공백, 권한(팀원 삭제·남의 팀·남의 개인 보고서), 주간 보고서 만들기·본문, 지우기. 본문은 두 서버 모두 뒤에서 만들어 READY 가 될 때까지 기다린 뒤 비교한다 |
| OCI Cloud Shell 한 줄 OKE | 명령 만들기(정상·팀원·권한 레벨 틀림·teamId 없음·namespace 검사 5가지·64자·101자), 스크립트(정상·모양 틀린 코드·없는 코드), 마치기(본문 null·깨진 JSON·kubeconfig 없음·이름 256자·없는 코드·kubeconfig 아님·닿지 못함·정상·쓴 코드), 쓴 코드의 스크립트, 등록된 목록 |
| Oracle 계정 연결 | 명령 만들기(정상·팀원·teamId 없음), 스크립트(정상·없는 코드), 마치기 검사 11가지(본문 null·칸 없음·주소 꼴·http·OCID·regions 0·61개·secret 꼴·없는 코드·리전 꼴·홈 리전), 지우기 스크립트(정상·이름 틀림), 연결 목록(정상·팀원·teamId 없음), OKE 후보(정상·팀원·남의 연결·uuid 아님·등록 뒤), OKE 등록(리전·kube-system·OCID·이름 공백·region 없음·이름 겹침·없는 클러스터·만드는 중·팀원·정상·같은 대상), 서버마다 OCI 토큰 교환 횟수·틀린 서명 수, 연결 해제(팀원·정상·두 번), 해제 뒤 OKE 연결 정보 409·목록·후보. 고객 테넌시 이름(`kukie-<팀 id 끝 12자리>`)은 `kukie-<team>` 으로 바꿔 비교한다 |
| AWS 계정 연결 | 시작(정상·같은 연결·팀원·teamId 없음), 목록(연결 전·연결됨·해제됨, 팀원·teamId 없음), 템플릿 내려받기(기본·고른 값·검사 4가지·팀원·없는 연결·모양 틀린 id), 한 줄 명령(정상·검사·팀원·없는 연결), 공개 템플릿(정상·모양 틀린 코드·없는 코드), 마치기(본문 null·깨진 JSON·accountId 없음·12자리 아님·없는 코드·정상·쓴 코드), 역할 붙여 넣기(검사·gpuNodeControl 없음·다른 연결의 역할·다른 계정·레벨 바꾸기), EKS 후보(검사·없는 연결·팀원·다른 계정·정상), EKS 등록(검사 4가지·리전·시스템 namespace·같은 이름·팀원·정상·같은 대상·같은 EKS 의 다른 namespace), 해제, 해제 뒤 새 연결. 서버마다 [가짜 STS·EKS](../internal/testsupport/aws.go)를 `AWS_ENDPOINT_URL_STS`·`_EKS` 로 붙이고, 가짜 EKS 가 받은 쓰기 호출을 기대값(`Want`)과 비교한다 |
| GPU 노드 그룹·사전 검사 | 노드 그룹(팀원·kubeconfig 클러스터·남의 것·모양 틀린 id·바뀐 뒤), 노드 수(팀원·desired 없음·null·max 넘음·GPU 아닌 그룹·없는 그룹·이름 모양·같은 값·정상·kubeconfig 클러스터), 가짜 EKS 가 받은 `UpdateNodegroupConfig`, 사전 검사 시작(팀원·kubeconfig 클러스터·정상)과 만든 Job 본문, 결과(Pod 없음·이미지 못 받음·끝남·약속과 다른 결과·이름 모양·지워진 Job·팀원). 노드 그룹은 서버마다 가짜 EKS 에, Job·Pod 는 서버마다의 [가짜 Kubernetes](../internal/testsupport/kubernetes.go)에 있고 Job 이름(epoch 초)은 `<precheck>` 로 바꿔 비교한다 |
| 모델 띄우기·대화 | 시작(팀원·kubeconfig 클러스터·모양 틀린 모델·저장 공간 19·501·storageGi 없음·gpus 3·2.0·글자·정상·이미 있음)과 만든 ServedModel 본문, 시작한 모델 즐겨찾기, 뜨는 중의 대화·연장·측정, 연장(0·5시간·팀원·이름 모양·없는 모델·정상), 측정(정상·팀원·이름 모양), 쓴 annotation 패치, 대화 검사 7가지·1MiB 넘음·이름 모양, 대화 SSE 본문(숫자 빼고)과 모델이 받은 요청, 중지(팀원·이름 모양·정상·이미 없음·kubeconfig 클러스터). EKS prod 의 API 서버는 서버마다 따로 둔 가짜 Kubernetes 다. 측정 요청 값(`m-<epoch 초>`)은 `<measure>` 로 바꿔 비교한다 |
| 모델 후보·즐겨찾기 | 즐겨찾기(처음·넣기·순위 밖·사라진 모델·같은 모델·모양 틀림·201자·model 없음·팀원·남의 클러스터·없는 모델 빼기·빼기), 후보(갱신 전·로그인 안 함), 갱신(관리자 아님·정상·방금 함), 저장된 후보 행. 두 서버가 같은 [가짜 허깅페이스](../internal/testsupport/huggingface.go)를 `HUGGINGFACE_APIURL` 로 부른다 |
| GitOps | 상태 없음, 팀원 403, 설치 시작, state 없는 콜백, 설치 콜백, 같은 state 다시, state 없는 설정 변경, 상태, 다시 읽기, 레포 잇기(정상·같은 레포·GitHub 아님·앱 없음·팀원), 목록, 에이전트 목록·토큰, 이어지지 않은 레포 토큰, 끊기 |
| 호스팅 | 앱 목록(GitHub 계정·가입한 Kukie 계정·가입 안 함·로그인 안 함; 남의 앱·모르는 버전·깨진 파일은 빠짐, 정지 사유, 건너뛴 push, 설치 레포), 배포 시작(대소문자 다른 레포·곧바로 다시·허용 안 한 레포·공백·빈 본문·App 설치 안 함), 삭제(남의 앱·이름 모양 아님·정지·정상·곧바로 다시), 재배포(레포 앱·업로드 앱·업로드가 지워진 앱), 레포 연결(쓰는 레포·레포 앱·공백·정상), 빌드 로그(정상·없음·id 모양 아님·남의 앱), 실행 로그(기간·다시 읽은 줄·거꾸로·31일·시각 모양 아님·기본 1시간), 앱 기록, 지운 앱 기록·빌드 로그, 팀 DB 내보내기(목록·멈춘 것·내려받기 주소·요청·곧바로 다시·가입 안 함), 사용 신청(동의 안 함·칸 없음·정상·곧바로 다시), 에이전트 로그인(시작·요청 보기·토큰 기다림·pollToken 없음·모르는 값·허용 못 하는 계정·처리한 요청·허용·키 받기·한 번만·거부), 에이전트 키(목록·키로 다른 API 401·남의 키 끊기·끊기), 앱 상세(정지·남의 앱), AI 원인 분석(정상·AI 가 받은 물음·저장한 답·분석할 수 없는 실패·성공한 배포·없는 배포·남의 앱), 에이전트 배포(만들기 검사 6가지·가입 안 함·로그인 안 함·정상·올리기 전 시작·시작 전 기다리기·시작·다시 시작·명령·진행 중·대기·timeout 모양·남의 배포·빌드 중·끝남·접근 토큰), 탈퇴한 회원의 앱 삭제 명령. 기다리기의 `elapsed`(서버마다 따로 잰 초)는 빼고 비교한다(`Ignore`). 서버마다 [가짜 S3·SQS](../internal/testsupport/hosting.go)를 `AWS_ENDPOINT_URL_S3`·`_SQS` 로 붙여 같은 상태 파일을 넣고, 큐에 들어온 명령을 `Inspect` 로 비교한다 |
| 서빙 | 새 팀·클러스터에서: 서빙 상태(설정 전·로그인 안 함·팀원·팀 밖·모양 틀린 id), 카운터 주소(없음 빈 본문·검사 11가지·팀원·저장·보기·지우기 두 번), 커넥터 자격(모델 없음·이름 틀림·정상), 게이트웨이(토큰 없음·에이전트 토큰·커넥터 목록·모델 상태 검사 3가지·새 모델 보고·자격 갱신 검사·갱신·바로 또·직전 자격 포함 목록·키 목록), 모델 공개(목록·검사·끄기·켜기), 초대(공백·이메일 아님·팀원·대문자·이미 초대·받기·남의 초대·없는 초대·또·거절·또), 권한 목록(쪽·size 0·page 글자), 내 클러스터·초대·서빙 상태, 키(검사·남의 권한·5개·6개째·목록·지우기·또·없는 키·관리자 목록·관리자 지우기·다른 클러스터), OpenAI 모양 입구(키 없음·모양 아님·카운터 없음·쿼리·JSON 아님·같은 키·stream 글자·model 숫자·허용 안 한 모델·카운터에 못 붙음 502)와 DB 의 중계 기록, 게이트웨이 사용량(검사·정상·같은 id 다시)과 DB 행, 내 사용량·클러스터 사용량·요약(기간 검사·사용자 하나·모델 하나), 거두기 뒤(서빙 상태·키·입구 401·다시 초대), 자격 폐기 뒤. 커넥터 자격·키 원문은 `<sha256>`·`<serving-key>` 로, 앞 12자는 `<serving-key-prefix>` 로 바꾼다. 중계는 허용하지 않은 호스트를 DB 에 넣어 두 서버 모두 붙기 전에 502 가 된다(Kotlin 은 가짜 카운터로 돌릴 수 없다). 걸린 시간은 비교 전에 같은 값으로 맞춘다. 객체 키(게이트웨이 키 목록의 클러스터 id)도 정규화한다 |
| OIDC | discovery, 없는 팀 |
| 지우기 | 공유 대화 권한, 대화 지우기, 대화가 남은 클러스터 409, 대화와 함께 지우기, 팀원 내보내기, 팀 지우기, 지운 팀 |

단계를 더하려면 `internal/compare/scenarios.go` 의 `Scenario()` 에 `Step` 을 넣는다. DB 에 바로 넣거나 가짜 GitHub 을 설정해야 하면 `Hook` 단계를 쓴다.

## 결과 읽기

- ✅ 같음, ❌ 다름(잡 실패), ⚠️ 알고 받아들인 차이(`Step.Known` 에 까닭)
- 다른 단계는 표 아래에 경로별로 나온다. 예: `$.body.message: Kotlin "…", Go "…"`, `$.body.x: Kotlin 에만 있음`

## 로컬에서 돌리기

Postgres 와 Redis 가 떠 있어야 한다 (`docker compose up -d postgres redis`). JDK 25 가 필요하다.

```bash
(cd ../kukie-server && ./gradlew bootJar -x test)
go build -o bin/server ./cmd/server
go run ./cmd/compare -kotlin-jar ../kukie-server/build/libs/app.jar -go-bin bin/server
```

## 한계

- 이 비교도 시나리오에 넣은 요청만 본다. 넣지 않은 경로·입력은 여전히 시험으로만 확인한 것이다.
- 외부 서비스(GitHub·AWS·OCI·AI)는 가짜이거나 부르지 않는다. 실제 서비스와 붙는 것은 7단계(dev)에서 본다.
- 동시에 여러 요청이 올 때(잠금·경합)는 비교하지 않는다.

## 실행 기록

새로 돌릴 때마다 위에 덧붙인다: 날짜, Kotlin 커밋, 결과 수, 찾은 차이와 처리.

### 19~21회차 — 2026-12-12, PR #43 (서빙)

[실행 로그](https://github.com/durokukie/kukie-api/actions/runs/48979831197) (Kotlin `develop` 77e6094). **같음 679, 알고 받아들인 차이 2(이중 위반 이메일 문구, 계획서 YAML 따옴표), 다름 0. 경로 지도 185 개 중 185 개 옮김.**

- 19회차(다름 84): 서빙 단계가 앞 시나리오에서 지운 팀에 클러스터를 등록하려다 403 을 받아 뒤 단계가 모두 비었다. 서빙 팀·클러스터를 새로 만들게 고쳤다. 같은 실행의 Go 시험에서 서빙 경로 변수가 비어 있던 것도 찾았다 (Huma 는 내보내지 않은 타입을 묻어 두면 경로 값을 채우지 않는다).
- 20회차(다름 32): 커넥터 자격 갱신이 401·429 일 때 Kotlin 만 `Cache-Control: no-store` 를 줬다. Kotlin 은 본문 검사 뒤 서비스를 부르기 전에 헤더를 둔다. Go 도 서비스 오류에 붙인다. 앞뒤 공백 있는 초대 이메일은 둘 다 `@Email` 에 걸려(400) 다음 단계가 비었다 — 단계를 나눴다.
- 21회차: 같았던 것: 카운터 주소 검사(공백·모델 없음·칸 빠짐·모델 이름·토큰 공백·http·경로·포트·빈 쿼리·허용 안 한 호스트)와 없을 때 빈 본문, 커넥터 자격·갱신·직전 자격, 게이트웨이 토큰 구분, 모델 상태 보고로 새 모델이 꺼진 채 오르는 것, 서빙 상태(커넥터 연결됨·만료), 초대·받기·거절·거두기와 409·410, 키 5개 상한과 폐기, 게이트웨이 키 목록, OpenAI 모양 입구의 오류(401·503·400·403·502)와 DB 에 남은 중계 기록, 게이트웨이 사용량과 사용량·요약 응답.

### 18회차 — 2026-12-12, PR #42 (모델 띄우기·대화)

[실행 로그](https://github.com/durokukie/kukie-api/actions/runs/48973186984) (Kotlin `develop` 7ad9171). **같음 443, 알고 받아들인 차이 1(계획서 YAML 따옴표), 다름 0.**

- EKS `prod` 의 API 서버를 서버마다 따로 둔 가짜 Kubernetes 로 바꿨다. 두 서버가 같은 ServedModel·Job 을 보면 한쪽이 "이미 있음" 을 받는다. 그래서 EKS 클러스터의 주소·CA·지문은 `<fake-eks-kubernetes>`·`<fake-eks-ca>`·`<eks-fingerprint>` 로 바꿔 비교한다.
- 같았던 것: 모델 시작 검사(gpus `2.0`·`"2"` 거절 포함)와 만든 ServedModel 본문, 시작한 모델 즐겨찾기, 연장·측정의 annotation 패치(resourceVersion 포함), 대화 검사·1MiB 413, 대화 SSE 본문(`:keep-alive`, `event:delta`·`event:done`, 숫자 빼고)과 모델이 받은 vLLM 요청, 중지.

### 17회차 — 2026-12-12, PR #39 (GPU 노드 그룹·사전 검사·모델 후보)

[실행 로그](https://github.com/durokukie/kukie-api/actions/runs/48972417705) (Kotlin `develop` 7ad9171). **같음 401, 알고 받아들인 차이 1(계획서 YAML 따옴표), 다름 0.**

- 첫 실행에서 `PUT …/node-groups/bad.name` 만 달랐다: Kotlin(Spring MVC)은 경로 끝에 안전하지 않은 확장자(`.name`)가 있으면 RFD 막기로 `Content-Disposition: inline;filename=f.txt` 를 붙인다. Go 에 같은 미들웨어(`internal/httpapi/rfd.go`)를 넣어 모든 경로에 같게 붙인다.
- 같았던 것: 노드 그룹 조회·수 바꾸기 검사와 가짜 EKS 가 받은 `UpdateNodegroupConfig`, 사전 검사 Job 본문과 Pod 상태별 결과, 즐겨찾기, 같은 가짜 허깅페이스로 한 후보 갱신 응답과 저장 행.

### 16회차 — 2026-12-12, PR #41 (호스팅: 앱 상세·AI 분석·에이전트 배포)

- 실행: [48972994136](https://github.com/durokukie/kukie-api/actions/runs/48972994136). 같음 461 · 알고 받아들인 차이 1 · **다름 0** (첫 실행). 옮긴 경로 140 / 185, 호스팅 25 개 모두.
- AI 분석은 가짜 오픈소스 모델의 답을 바꿔 두고 비교한 뒤 보고서 답으로 되돌린다. 모델이 받은 물음(가린 비밀, 스키마)도 같았다. 에이전트 배포 기다리기의 `elapsed` 는 서버마다 따로 재서 뺀다. 시작 명령 재시도는 뒤에서 돌아 비교하지 않는다.

### 15회차 — 2026-12-12, PR #40 (호스팅: 앱·로그·DB 내보내기·에이전트 로그인)

- 실행: [48972483150](https://github.com/durokukie/kukie-api/actions/runs/48972483150). 같음 427 · 알고 받아들인 차이 1 · **다름 0**. 옮긴 경로 135 / 185.
- 서버마다 가짜 S3·SQS 를 `AWS_ENDPOINT_URL_S3`·`_SQS` 로 붙였다. Kotlin(Java SDK)도 주소가 IP 이고 버킷 이름에 밑줄이 있으면 경로 방식으로 부른다. 큐에 들어온 명령은 `Inspect` 로 비교한다.
- 첫 실행에서 고친 것: ① 명령의 `@JsonInclude(NON_NULL)` 은 명령 자체의 칸에만 걸려 `owner.type`·`repo.id` 의 null 은 쓴다 — Go 도 쓰게. ② 신청 본문의 `agreed` 가 빠지면 Kotlin 은 false 가 아니라 400 `BAD_REQUEST` 다. ③ 에이전트 키 응답은 `text/plain` (charset 없음). ④ 타입 이름을 바꾸다 오류 문구의 "GitHub App" 이 바뀐 것.

### 9~14회차 — 2026-12-12, PR #31~#37 (계정, Oracle·AWS 연결)

PR 마다 마지막 실행만 적는다. 모두 **다름 0** 이다.

| 회차 | PR | 실행 로그 | 같음 · 알고 받아들인 차이 | 옮긴 경로 |
| -- | -- | -- | -- | -- |
| 9 | #31 이메일 계정·SES | [48957810115](https://github.com/durokukie/kukie-api/actions/runs/48957810115) | 196 · 2 | 89 / 185 |
| 10 | #32 Google·GitHub 연결·앱 넘겨주기 | [48960501195](https://github.com/durokukie/kukie-api/actions/runs/48960501195) | 208 · 2 | 93 |
| 11 | #33 탈퇴 | [48961088634](https://github.com/durokukie/kukie-api/actions/runs/48961088634) | 213 · 2 | 94 |
| 12 | #34 OKE 한 줄 설치 | [48963204269](https://github.com/durokukie/kukie-api/actions/runs/48963204269) | 239 · 1 | — |
| 13 | #35 Oracle 계정 연결·OKE 등록 | [48964322773](https://github.com/durokukie/kukie-api/actions/runs/48964322773) | 283 · 2 | 105 |
| 14 | #37 AWS 연결·EKS 등록 | [48965057345](https://github.com/durokukie/kukie-api/actions/runs/48965057345) | 353 · 1 | 115 |

- 메일을 실제로 보내는 경로는 뺐다(두 서버 모두 SES 자격 증명이 없다). 로그인·비밀번호 바꾸기는 두 DB 에 같은 bcrypt 해시를 넣어 비교했다.
- 앱 넘겨주기 코드(32바이트 base64url)는 `<handoff-code>` 로 정규화한다. 탈퇴한 회원 행은 두 DB 에서 읽어 기대값(`Want`)과 맞춘다.
- Oracle: 서버마다 가짜 OCI 를 붙였다. 연결 코드와 고객 테넌시 이름(`kukie-<팀 id 끝 12자리>`)은 정규화한다. 연결 마치기의 성공 경로는 진짜 identity domain 주소(`idcs-….identity.oraclecloud.com`)만 받아서 비교하지 못하고 입력 검사까지만 본다. 성공 경로는 Go 시험에서 확인했다.
- AWS: 7회차에 "Kotlin 의 STS 주소를 바꿀 수 없다"고 적었지만, Kotlin 도 `AWS_ENDPOINT_URL_STS`·`_EKS` 를 따른다. 그래서 서버마다 가짜 AWS 를 붙여 후보·등록·한 줄 마치기·레벨 바꾸기·해제까지 비교했고, 가짜 EKS 가 받은 쓰기 호출도 `Want` 로 맞췄다. 이때 찾은 Kotlin 동작: 역할 붙여 넣기에서 `gpuNodeControl` 이 빠지면 기본값이 있어도 400 이다. Go 도 같게 고쳤다.

### 8회차 — 2026-12-12, PR #27 (경로 지도, 진짜 Prometheus)

[실행 로그](https://github.com/durokukie/kukie-api/actions/runs/48947853169). **163 단계 중 158 같음, 알고 받아들인 차이 2, 다름 0.**

- **진짜 Prometheus**: kind + kube-prometheus-stack 을 두 서버가 ServiceAccount 토큰으로 등록하고, 진짜 Prometheus 를 서비스 프록시로 읽어 주간 보고서를 만들었다. 숫자를 뺀 본문이 같았고, 두 서버 모두 지표 표·노드·CPU·메모리 줄이 실렸다(`Want`).
- **경로 지도**: Kotlin 경로 185 개 중 74 개 옮김, 111 개 아직. 많이 남은 묶음: 호스팅 25, 클러스터 서빙 15, GPU 12, 사용자 서빙 11, AWS 연결 10, 로그인 7, OCI·OKE 연결 13, 회원 5.
- 고친 것 (첫 시도): ① 기대값(`Want`) 차이를 두 서버 비교가 덮어써서 둘 다 똑같이 실패해도 통과하던 것 — 이어 붙이게 고치고 시험을 더함. ② 진짜 클러스터 단계가 시나리오 끝이라 admin 이 등록하지 못함(둘 다 403) — 가짜 클러스터 단계 바로 뒤로 옮김.

### 7회차 — 2026-12-12, PR #26 (EKS·OKE 토큰)

[실행 로그](https://github.com/durokukie/kukie-api/actions/runs/48946708958). **158 단계 중 154 같음, 알고 받아들인 차이 2, 다름 0.**

- 서버마다 가짜 OCI identity domain 을 붙이고 Oracle 계정 연결·OKE 클러스터를 DB 에 넣었다. 두 서버 모두 세션 키로 UPST 를 받아 OKE 토큰을 만들고, 가짜 Kubernetes API 를 그 토큰으로 읽어 지표 든 주간 보고서를 만들었다. 가짜 API 가 OKE 토큰으로 받은 요청은 22 개(서버마다 서비스 찾기 1 + 쿼리 10), 토큰 교환 횟수도 같았다.
- 첫 시도는 비교 장치 실수였다: OKE 클러스터를 Prometheus 클러스터와 같은 주소·namespace 로 넣어 `uk_cluster_team_api_server_namespace` 에 걸렸다. namespace 를 바꿔 다시 돌렸다.
- EKS 는 Kotlin 의 STS 주소를 바꿀 수 없어 비교하지 못했다 (Go 단위 시험만).

### 6회차 — 2026-12-12, PR #25 (고객 클러스터 API·Prometheus 지표)

[실행 로그](https://github.com/durokukie/kukie-api/actions/runs/48944414568). **153 단계 중 152 같음, 알고 받아들인 차이 1, 다름 0.** (첫 시도는 Kotlin 빌드가 Maven Central 429 로 멈춰 다시 돌렸다.)

- 두 서버가 가짜 Kubernetes API(TLS)를 CA·토큰이 든 kubeconfig 로 등록하고, 서비스 프록시로 Prometheus 를 읽어 지표가 든 주간 보고서를 만들었다. 본문(노드 수, 노드 Ready·API 서버·워크로드 가용률, CPU·메모리 평균·최고, 재시작 많은 파드)이 같았다.
- 두 서버 로그의 "운영 지표를 읽지 못했습니다" 경고는 각각 하나뿐이고, TLS 검증을 끈 `dev` 클러스터의 주간 보고서 것이다 (Kotlin 과 같은 까닭으로 거절). Prometheus 클러스터는 둘 다 읽었다.

### 5회차 — 2026-12-12, PR #24 (보고서 AI 정리)

[실행 로그](https://github.com/durokukie/kukie-api/actions/runs/48943009974). **150 단계 중 149 같음, 알고 받아들인 차이 1, 다름 0.**

- 두 서버를 각자 가짜 오픈소스 모델에 붙였다. 두 서버 로그 모두 `보고서 정리 served_by=oss` 가 두 번(대화 보고서, 주간 보고서) 찍혔다. 개인 보고서는 chat 턴이 없어 둘 다 부르지 않았다.
- "AI 가 받은 물음" 3 단계가 같았다: 시스템 지시, 자료(프롬프트), 답 스키마, 모델, `max_tokens`, `reasoning_effort` 까지 글자 단위로 같다.
- AI 정리가 들어간 대화·주간 보고서 본문도 같았다. 가짜 답에 넣은 없는 대화 번호(9)와 빈 제목 작업은 두 서버 모두 버렸다.
- 이번에는 이중 위반 이메일 문구가 같게 나왔다 (Kotlin 쪽이 실행마다 바뀌는 경우라 알고 있는 차이로 둔다).

### 4회차 — 2026-12-12, PR #23 (보고서)

[실행 로그](https://github.com/durokukie/kukie-api/actions/runs/48941326143). **147 단계 중 145 같음, 알고 받아들인 차이 2, 다름 0.**

- 보고서 18 단계(만들기 15 + 기다리기 3)가 **첫 실행부터 모두 같았다.** 두 서버가 뒤에서 만든 대화 보고서·주간 보고서·개인 보고서의 Markdown 본문을 글자 단위로 비교했다 (시각은 모양만). AI 키가 없어 둘 다 기본형이고, 운영 지표는 둘 다 "Prometheus 를 읽지 못함"이다.
- ⚠️ 2개는 앞 회차와 같은 알고 있는 차이다 (이중 위반 이메일 문구, 계획서 YAML 따옴표).

### 3회차 — 2026-12-12, 같은 Kotlin 커밋, PR #22 셋째 커밋 (문서만 바꾼 커밋)

[실행 로그](https://github.com/durokukie/kukie-api/actions/runs/48939613344). **다름 1 — 코드를 바꾸지 않았는데 2회차와 결과가 달랐다.**

| 단계 | 다른 곳 | 원인 | 처리 |
| -- | -- | -- | -- |
| 이메일 공백 (`{"email":"  "}`) | `message`: Kotlin `must be a well-formed email address`, Go `must not be blank` (2회차에는 Kotlin 도 `must not be blank`) | 이 값은 `@NotBlank` 와 `@Email` 에 **함께** 걸린다. Kotlin 은 `bindingResult.fieldErrors.firstOrNull()` 을 주는데, Hibernate 가 위반을 Set 으로 모아 **순서가 정해져 있지 않다**. 그래서 Kotlin 의 답이 실행마다 바뀐다 | Go 는 Kotlin 주석 순서(NotBlank → Email → Size)로 늘 같은 문구를 준다. ⚠️ 알고 받아들인 차이로 표시하고 [porting.md](porting.md#kotlin-과-다르게-둔-것-알고-있는-차이)에 적음 |

이 때문에 시나리오는 한 값이 검사 하나에만 걸리게 짠다. 둘 이상에 걸리는 단계는 ⚠️ 로 둔다.

### 2회차 — 2026-12-12, 같은 Kotlin 커밋, PR #22 둘째 커밋

[실행 로그](https://github.com/durokukie/kukie-api/actions/runs/48939174197). **132 단계 중 131 같음, 알고 받아들인 차이 1, 다름 0.**

- 1회차에서 고친 것(검증 문구, Actuator 미디어 타입, 가짜 GitHub 주소)이 모두 같아졌다.
- 새로 더한 검증 단계 13개도 모두 같다: 공백만 있는 값(`must not be blank`), 길이 초과(`size must be between 0 and N`), 줄바꿈 든 팀 이름(Kotlin 의 한국어 @Pattern 문구), NBSP 만 있는 팀 이름(둘 다 통과 — Java `trim()` 은 NBSP 를 지우지 않는다), 비우려는 클러스터 이름, 호출 없는 승인(`must be true`).
- ⚠️ 1개: 계획 상세 `markdown` 의 YAML 따옴표 (알고 있는 차이).

### 1회차 — 2026-12-12, kukie-server `develop` (7ad9171), PR #22 첫 커밋

[실행 로그](https://github.com/durokukie/kukie-api/actions/runs/48938426334). **119 단계 중 110 같음, 7 다름.**

| 단계 | 다른 곳 | 원인 | 처리 |
| -- | -- | -- | -- |
| health, liveness | Content-Type: Kotlin `application/vnd.spring-boot.actuator.v3+json`, Go `application/json` | Spring Actuator 는 Accept 가 없으면 자기 미디어 타입을 쓴다. Go 시험도 잘못된 값을 기대하고 있었다 | Go 를 Actuator 타입으로 고침 (`internal/httpapi/health.go`) |
| 팀 이름 공백, 팀 이름 51자, 이메일 아님 | `message`: Kotlin `must not be blank` / `size must be between 0 and 50` / `must be a well-formed email address`, Go `잘못된 요청입니다.` | **처음 알게 된 차이.** Kotlin `GlobalExceptionHandler` 는 Bean Validation 에 걸리면 첫 칸의 Hibernate Validator 기본 문구(영어)를 준다. 본문을 못 읽은 경우만 기본 메시지다. Go 시험은 `code` 만 보고 있어 못 잡았다 | `internal/validate` 를 새로 만들어 Kotlin DTO 의 주석(@NotBlank·@Size·@Email·@Pattern·@Positive·@AssertTrue)을 같은 문구로 본다. 옮긴 모든 요청(로그인·팀·클러스터·대화·에이전트·계획·GitOps)에 적용. 이메일 규칙은 Hibernate Validator 9.1.0 jar 로 27개 값을 직접 돌려 맞춤(`validate_test.go`) |
| 계획 상세 (화면) | 계획서 `markdown` 의 YAML 따옴표 | 이미 알던 차이 ([porting.md](porting.md#kotlin-과-다르게-둔-것-알고-있는-차이)) | ⚠️ 알고 받아들인 차이로 표시 |
| 설치 시작 | `installUrl` 의 호스트 포트 | 비교 장치 문제: 두 서버가 각자 다른 가짜 GitHub 를 본다 | 가짜 GitHub 주소를 `<fake-github>` 로 정규화 |

같았던 110 단계에는 다음이 들어 있다: 오류 모양(404·405·401), 팀·초대·초대함 전부, 역할 알림, 보고서 일정, kubeconfig 등록과 그 오류,
대화·공개 범위·권한, 에이전트 요청 흐름 전부(재시도·충돌·맥락·진행 기록·끊기), Action Plan 상태 흐름(만들기→예행→제안→승인→실행→결과)과 409,
작업 기록 JSON·Markdown(시간대 있음·없음), GitHub App 설치 콜백 6가지, 레포 연결·토큰, OIDC discovery, 지우기 흐름.

이번에 검증 문구 시나리오를 더했다 (공백·길이·줄바꿈·NBSP·호출 없는 승인 등 13 단계).

