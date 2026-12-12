package compare

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/durokukie/kukie-api/internal/testsupport"
)

// 두 서버에 똑같이 넣는 회원. 이름은 응답에서 <user:admin> 처럼 보인다.
const (
	AdminID = "01900000-0000-7000-8000-0000000000a1"
	BobID   = "01900000-0000-7000-8000-0000000000b1"
	CarolID = "01900000-0000-7000-8000-0000000000c1"
)

// Users 는 회원 이름 → id 다.
var Users = map[string]string{"admin": AdminID, "bob": BobID, "carol": CarolID}

// Fixed 는 정규화에서 이름을 붙일 id 다.
func Fixed() map[string]string {
	out := map[string]string{}
	for name, id := range Users {
		out[id] = "user:" + name
	}
	return out
}

func sql(query string, args ...any) func(context.Context, *Target) error {
	return func(ctx context.Context, t *Target) error {
		_, err := t.DB.Exec(ctx, t.fill(query), args...)
		return err
	}
}

// promKubeconfig 는 가짜 Kubernetes API 를 CA 로 확인하고 토큰으로 붙는 kubeconfig 다 ({{kubeServer}} 등은 실행 때 채운다).
const promKubeconfig = `apiVersion: v1\nkind: Config\nclusters:\n- name: p\n  cluster:\n    server: {{kubeServer}}\n    certificate-authority-data: {{kubeCA}}\ncontexts:\n- name: prom\n  context:\n    cluster: p\n    user: u\n    namespace: web\ncurrent-context: prom\nusers:\n- name: u\n  user:\n    token: {{kubeToken}}\n`

const kubeconfig = `apiVersion: v1\nkind: Config\nclusters:\n- name: c\n  cluster:\n    server: https://127.0.0.1:6443\n    insecure-skip-tls-verify: true\ncontexts:\n- name: dev\n  context:\n    cluster: c\n    user: u\n    namespace: web\ncurrent-context: dev\nusers:\n- name: u\n  user:\n    token: abc\n`

// okeKubeconfig 는 OKE 한 줄 스크립트가 만드는 모양의 ServiceAccount 토큰 kubeconfig 다 (가짜 Kubernetes API).
const okeKubeconfig = `apiVersion: v1\nkind: Config\nclusters: [{name: target, cluster: {server: '{{kubeServer}}', certificate-authority-data: '{{kubeCA}}'}}]\nusers: [{name: kukie-agent, user: {token: '{{kubeToken}}'}}]\ncontexts: [{name: kukie, context: {cluster: target, user: kukie-agent, namespace: 'ignored'}}]\ncurrent-context: kukie\n`

const planPayload = `{"created_at":"2026-10-14T09:00:00.123456+00:00","args":{"kind":"deployment","name":"web","replicas":3},"skill":"실습","target":{"context":"prod","namespace":"web","resources":[{"kind":"deployment","name":"web"}]},"command":["kubectl","scale","deployment/web","--replicas=3","-n","web"],"intent":"web 디플로이먼트를 3개로 늘린다","expected_effects":["파드가 3개가 된다"],"side_effects":["잠깐 부하가 늘 수 있다"]}`

const planCall = `{"tool":"scale_resource","args":{"replicas":3.0,"name":"web","kind":"deployment"},"command":["kubectl","scale","deployment/web","--replicas=3","-n","web"],"risk":"caution","target":{"context":"prod","namespace":"web","resources":[{"kind":"deployment","name":"web"}]}}`

// Scenario 는 옮긴 도메인 전부를 한 줄로 걷는다. 앞 단계가 만든 것을 뒤 단계가 쓴다.
func Scenario() []Step {
	var s []Step
	add := func(steps ...Step) { s = append(s, steps...) }

	add(Step{Name: "회원 넣기", Hook: sql(`insert into tbl_user (id, name, email, created_at, updated_at) values
		('` + AdminID + `', '관리자', 'admin@example.com', now(), now()),
		('` + BobID + `', 'Bob', 'bob@example.com', now(), now()),
		('` + CarolID + `', 'Carol', 'carol@example.com', now(), now())`)})

	// 기본과 오류 모양
	add(
		Step{Name: "health", Method: "GET", Path: "/actuator/health"},
		Step{Name: "liveness", Method: "GET", Path: "/actuator/health/liveness"},
		Step{Name: "없는 경로 404", As: "admin", Method: "GET", Path: "/nope"},
		Step{Name: "잘못된 메서드 405", As: "admin", Method: "PATCH", Path: "/users/me"},
		Step{Name: "토큰 없이 401", Method: "GET", Path: "/users/me"},
		Step{Name: "망가진 토큰 401", As: "bad-token", Method: "GET", Path: "/users/me"},
		Step{Name: "내 정보", As: "admin", Method: "GET", Path: "/users/me"},
	)

	// 팀
	add(
		Step{Name: "팀 만들기", As: "admin", Method: "POST", Path: "/teams", Body: `{"name":"Kukie"}`, Save: map[string]string{"team": "id"}},
		Step{Name: "팀 이름 공백", As: "admin", Method: "POST", Path: "/teams", Body: `{"name":"   "}`},
		Step{Name: "팀 이름 51자", As: "admin", Method: "POST", Path: "/teams", Body: `{"name":"` + strings.Repeat("가", 51) + `"}`},
		Step{Name: "팀 이름 없음", As: "admin", Method: "POST", Path: "/teams", Body: `{}`},
		Step{Name: "JSON 이 아닌 본문", As: "admin", Method: "POST", Path: "/teams", Body: `{"name":`},
		Step{Name: "Carol 의 팀", As: "carol", Method: "POST", Path: "/teams", Body: `{"name":"Other"}`, Save: map[string]string{"otherTeam": "id"}},
		Step{Name: "팀 목록", As: "admin", Method: "GET", Path: "/teams"},
		Step{Name: "팀 없는 회원의 목록", As: "bob", Method: "GET", Path: "/teams"},
		Step{Name: "남의 팀 멤버 403", As: "bob", Method: "GET", Path: "/teams/{{team}}/members"},
		Step{Name: "팀 id 가 uuid 아님", As: "bob", Method: "GET", Path: "/teams/not-a-uuid/members"},
		Step{Name: "초대", As: "admin", Method: "POST", Path: "/teams/{{team}}/invitations", Body: `{"email":"Bob@Example.com"}`, Save: map[string]string{"invitation": "id"}},
		Step{Name: "같은 주소 다시 초대", As: "admin", Method: "POST", Path: "/teams/{{team}}/invitations", Body: `{"email":"bob@example.com"}`},
		Step{Name: "이메일 아님", As: "admin", Method: "POST", Path: "/teams/{{team}}/invitations", Body: `{"email":"not-an-email"}`},
		Step{Name: "이메일 공백", As: "admin", Method: "POST", Path: "/teams/{{team}}/invitations", Body: `{"email":"  "}`,
			Known: "@NotBlank 와 @Email 에 함께 걸린다. Kotlin(Hibernate)은 어느 문구를 줄지 실행마다 다르다 (3회차에서 확인). Go 는 늘 must not be blank — docs/porting.md"},
		Step{Name: "팀 이름 줄바꿈", As: "admin", Method: "POST", Path: "/teams", Body: `{"name":"a\nb"}`},
		Step{Name: "팀 이름 NBSP 만", As: "admin", Method: "POST", Path: "/teams", Body: `{"name":"\u00a0"}`, Save: map[string]string{"nbspTeam": "id"}},
		Step{Name: "보낸 초대", As: "admin", Method: "GET", Path: "/teams/{{team}}/invitations"},
		Step{Name: "Bob 의 초대함", As: "bob", Method: "GET", Path: "/inbox"},
		Step{Name: "초대 수락", As: "bob", Method: "POST", Path: "/teams/invitations/{{invitation}}/accept"},
		Step{Name: "멤버 목록", As: "bob", Method: "GET", Path: "/teams/{{team}}/members"},
		Step{Name: "팀원이 이름 바꾸기 403", As: "bob", Method: "PATCH", Path: "/teams/{{team}}", Body: `{"name":"x"}`},
		Step{Name: "팀 이름 바꾸기", As: "admin", Method: "PATCH", Path: "/teams/{{team}}", Body: `{"name":"  Kukie 2  "}`},
		Step{Name: "보고서 일정", As: "admin", Method: "PUT", Path: "/teams/{{team}}/report-schedule", Body: `{"enabled":true,"day":"FRIDAY","time":"18:30","timeZone":"Asia/Seoul"}`},
		Step{Name: "보고서 일정 시간대 틀림", As: "admin", Method: "PUT", Path: "/teams/{{team}}/report-schedule", Body: `{"enabled":true,"day":"FRIDAY","time":"18:30","timeZone":"Mars/Olympus"}`},
		Step{Name: "역할 바꾸기", As: "admin", Method: "PATCH", Path: "/teams/{{team}}/members/" + BobID, Body: `{"role":"ADMIN"}`},
		Step{Name: "역할 알림", As: "bob", Method: "GET", Path: "/inbox"},
		Step{Name: "역할 되돌리기", As: "admin", Method: "PATCH", Path: "/teams/{{team}}/members/" + BobID, Body: `{"role":"MEMBER"}`},
		Step{Name: "Carol 초대 후 거절", As: "admin", Method: "POST", Path: "/teams/{{team}}/invitations", Body: `{"email":"carol@example.com"}`, Save: map[string]string{"carolInv": "id"}},
		Step{Name: "초대 거절", As: "carol", Method: "POST", Path: "/teams/invitations/{{carolInv}}/decline"},
	)

	// 클러스터
	add(
		Step{Name: "kubeconfig 로 등록", As: "admin", Method: "POST", Path: "/clusters", Body: `{"teamId":"{{team}}","name":"dev","kubeconfig":"` + kubeconfig + `"}`, Save: map[string]string{"cluster": "id", "fp": "fingerprint"}},
		Step{Name: "같은 대상 다시 등록", As: "admin", Method: "POST", Path: "/clusters", Body: `{"teamId":"{{team}}","name":"dev2","kubeconfig":"` + kubeconfig + `"}`},
		Step{Name: "클러스터 이름 공백", As: "admin", Method: "POST", Path: "/clusters", Body: `{"teamId":"{{team}}","name":"  ","kubeconfig":"` + kubeconfig + `"}`},
		Step{Name: "클러스터 이름 101자", As: "admin", Method: "POST", Path: "/clusters", Body: `{"teamId":"{{team}}","name":"` + strings.Repeat("a", 101) + `","kubeconfig":"` + kubeconfig + `"}`},
		Step{Name: "kubeconfig 아님", As: "admin", Method: "POST", Path: "/clusters", Body: `{"teamId":"{{team}}","name":"x","kubeconfig":"hello"}`},
		Step{Name: "팀원은 등록 못 함", As: "bob", Method: "POST", Path: "/clusters", Body: `{"teamId":"{{team}}","name":"x","kubeconfig":"` + kubeconfig + `"}`},
		Step{Name: "다른 namespace 로 등록", As: "admin", Method: "POST", Path: "/clusters", Body: `{"teamId":"{{team}}","name":"stage","namespace":"stage","kubeconfig":"` + kubeconfig + `"}`, Save: map[string]string{"cluster2": "id"}},
		Step{Name: "클러스터 목록", As: "bob", Method: "GET", Path: "/clusters"},
		Step{Name: "Kukie 나가는 주소", As: "bob", Method: "GET", Path: "/clusters/egress"},
		Step{Name: "kubeconfig 클러스터 구성 (unsupported)", As: "bob", Method: "GET", Path: "/clusters/{{cluster}}/setup"},
		Step{Name: "남의 클러스터 구성 404", As: "carol", Method: "GET", Path: "/clusters/{{cluster}}/setup"},
		Step{Name: "에이전트: 클러스터 연결 정보", As: "agent:admin", Method: "GET", Path: "/internal/clusters/{{cluster}}/connection?expectedFingerprint={{fp}}"},
		Step{Name: "에이전트: 바뀐 클러스터", As: "agent:admin", Method: "GET", Path: "/internal/clusters/{{cluster}}/connection?expectedFingerprint=other"},
		Step{Name: "에이전트: 남의 클러스터", As: "agent:carol", Method: "GET", Path: "/internal/clusters/{{cluster}}/connection"},
		Step{Name: "에이전트: 연결 상태 적기", As: "agent", Method: "PATCH", Path: "/internal/clusters/{{cluster}}/status", Body: `{"status":"connected","checkedAt":"2026-10-14T09:00:00","fingerprint":"{{fp}}"}`},
		Step{Name: "에이전트: 연결 상태 옛 지문", As: "agent", Method: "PATCH", Path: "/internal/clusters/{{cluster}}/status", Body: `{"status":"connected","checkedAt":"2026-10-14T09:00:00","fingerprint":"old"}`},
		Step{Name: "에이전트: 연결 상태 지문 없음", As: "agent", Method: "PATCH", Path: "/internal/clusters/{{cluster}}/status", Body: `{"status":"connected","checkedAt":"2026-10-14T09:00:00"}`},
		Step{Name: "에이전트: GPU 여부 적기", As: "agent", Method: "PATCH", Path: "/internal/clusters/{{cluster}}/gpu", Body: `{"hasGpu":false,"fingerprint":"{{fp}}"}`},
		Step{Name: "에이전트: GPU 여부 비어 있음", As: "agent", Method: "PATCH", Path: "/internal/clusters/{{cluster}}/gpu", Body: `{"hasGpu":null,"fingerprint":"{{fp}}"}`},
		Step{Name: "GPU 여부가 실린 클러스터", As: "bob", Method: "GET", Path: "/clusters/{{cluster}}"},
		Step{Name: "클러스터 하나", As: "bob", Method: "GET", Path: "/clusters/{{cluster}}"},
		Step{Name: "남의 클러스터 404", As: "carol", Method: "GET", Path: "/clusters/{{cluster}}"},
		Step{Name: "대화 수 (관리자)", As: "admin", Method: "GET", Path: "/clusters/{{cluster}}/conversations/count"},
		Step{Name: "클러스터 이름 바꾸기", As: "admin", Method: "PATCH", Path: "/clusters/{{cluster2}}", Body: `{"name":"stage-2"}`},
		Step{Name: "바꿀 것 없음", As: "admin", Method: "PATCH", Path: "/clusters/{{cluster2}}", Body: `{}`},
		Step{Name: "이름 겹침", As: "admin", Method: "PATCH", Path: "/clusters/{{cluster2}}", Body: `{"name":"dev"}`},
		Step{Name: "클러스터 이름 비우기", As: "admin", Method: "PATCH", Path: "/clusters/{{cluster2}}", Body: `{"name":"   "}`},
		Step{Name: "namespace 64자", As: "admin", Method: "PATCH", Path: "/clusters/{{cluster2}}", Body: `{"namespace":"` + strings.Repeat("n", 64) + `"}`},
	)

	// 대화
	add(
		Step{Name: "대화 만들기", As: "bob", Method: "POST", Path: "/conversations", Body: `{"clusterId":"{{cluster}}"}`, Save: map[string]string{"conv": "conversation.id"}},
		Step{Name: "공유 대화 만들기", As: "admin", Method: "POST", Path: "/conversations", Body: `{"clusterId":"{{cluster}}","title":"  배포 점검 ","shared":true,"namespace":" team-a "}`, Save: map[string]string{"shared": "conversation.id"}},
		Step{Name: "클러스터 없이", As: "bob", Method: "POST", Path: "/conversations", Body: `{}`},
		Step{Name: "kube- namespace", As: "bob", Method: "POST", Path: "/conversations", Body: `{"clusterId":"{{cluster}}","namespace":"kube-system"}`},
		Step{Name: "팀 다름", As: "bob", Method: "POST", Path: "/conversations", Body: `{"clusterId":"{{cluster}}","teamId":"{{otherTeam}}"}`},
		Step{Name: "대화 목록", As: "bob", Method: "GET", Path: "/conversations"},
		Step{Name: "남의 private 대화 404", As: "admin", Method: "GET", Path: "/conversations/{{conv}}"},
		Step{Name: "대화 제목 201자", As: "bob", Method: "POST", Path: "/conversations", Body: `{"clusterId":"{{cluster}}","title":"` + strings.Repeat("가", 201) + `"}`},
		Step{Name: "대화 이름 공백", As: "bob", Method: "PATCH", Path: "/conversations/{{conv}}", Body: `{"title":"   "}`},
		Step{Name: "대화 이름 바꾸기", As: "bob", Method: "PATCH", Path: "/conversations/{{conv}}", Body: `{"title":"  새 이름 "}`},
		Step{Name: "공유 대화 이름은 팀원이 못 바꿈", As: "bob", Method: "PATCH", Path: "/conversations/{{shared}}", Body: `{"title":"x"}`},
	)

	// 에이전트 내부 API
	runs := "/internal/conversations/{{shared}}/runs"
	add(
		Step{Name: "내부 토큰 없음", As: "admin", Method: "POST", Path: runs, Body: `{"requestId":"r1","kind":"chat","mode":"ask"}`},
		Step{Name: "사용자 토큰 없음", As: "agent", Method: "POST", Path: runs, Body: `{"requestId":"r1","kind":"chat","mode":"ask"}`},
		Step{Name: "요청 시작", As: "agent:admin", Method: "POST", Path: runs, Body: `{"requestId":"r1","kind":"chat","mode":"ask","inputText":"  파드  상태\n알려줘 "}`, Save: map[string]string{"run": "run.id"}},
		Step{Name: "같은 요청 재시도", As: "agent:admin", Method: "POST", Path: runs, Body: `{"requestId":"r1","kind":"chat","mode":"ask","inputText":"  파드  상태\n알려줘 "}`},
		Step{Name: "같은 id 다른 내용", As: "agent:admin", Method: "POST", Path: runs, Body: `{"requestId":"r1","kind":"chat","mode":"ask","inputText":"다른 말"}`},
		Step{Name: "끝나기 전 새 요청", As: "agent:admin", Method: "POST", Path: runs, Body: `{"requestId":"r2","kind":"chat","mode":"ask"}`},
		Step{Name: "requestId 65자", As: "agent:admin", Method: "POST", Path: runs, Body: `{"requestId":"` + strings.Repeat("r", 65) + `","kind":"chat","mode":"ask"}`},
		Step{Name: "mode 공백", As: "agent:admin", Method: "POST", Path: runs, Body: `{"requestId":"r9","kind":"chat","mode":" "}`},
		Step{Name: "kind 틀림", As: "agent:admin", Method: "POST", Path: runs, Body: `{"requestId":"r3","kind":"talk","mode":"ask"}`},
		Step{Name: "requestId 로 찾기", As: "agent:admin", Method: "GET", Path: runs + "/by-request/r1"},
		Step{Name: "없는 requestId", As: "agent:admin", Method: "GET", Path: runs + "/by-request/nope"},
		Step{Name: "맥락", As: "agent:admin", Method: "GET", Path: "/internal/conversations/{{shared}}/context?purpose=chat"},
		Step{Name: "승인 맥락 (팀원)", As: "agent:bob", Method: "GET", Path: "/internal/conversations/{{shared}}/context?purpose=approve"},
		Step{Name: "진행 기록", As: "agent", Method: "PATCH", Path: "/internal/runs/{{run}}", Body: `{"appendAgentMessages":[{"role":"user"}],"titleFrom":"파드 상태 알려줘","responsePayload":{"kind":"answer","response":{"narration":"메모리가 부족해요","steps":[{"step_label":"로그 조회","access":"read-only","command":"kubectl logs deploy/api","output":"OOMKilled"}],"finding":{"cause":"OOMKilled"}}},"usageSummary":{"tokens":12345678901234567}}`},
	)

	// Action Plan
	add(
		Step{Name: "계획 만들기", As: "agent", Method: "POST", Path: "/internal/runs/{{run}}/plans", Body: `{"toolCallId":"call-1","toolName":"scale_resource","risk":"caution","requestHash":"` + strings.Repeat("h", 64) + `","payload":` + planPayload + `}`, Save: map[string]string{"plan": "id"}},
		Step{Name: "같은 호출로 다시", As: "agent", Method: "POST", Path: "/internal/runs/{{run}}/plans", Body: `{"toolCallId":"call-1","toolName":"scale_resource","risk":"caution","requestHash":"h","payload":{}}`},
		Step{Name: "toolName 51자", As: "agent", Method: "POST", Path: "/internal/runs/{{run}}/plans", Body: `{"toolCallId":"c9","toolName":"` + strings.Repeat("t", 51) + `","risk":"caution","requestHash":"h","payload":{}}`},
		Step{Name: "실행 전 start 는 409", As: "agent", Method: "POST", Path: "/internal/plans/{{plan}}/start"},
		Step{Name: "예행", As: "agent", Method: "POST", Path: "/internal/plans/{{plan}}/dry-run", Body: `{"status":"succeeded","stdout":"ok","stderr":""}`},
		Step{Name: "승인 요청", As: "agent", Method: "POST", Path: "/internal/plans/{{plan}}/offer", Body: `{"decisionGuidance":"  되돌리려면 1 로  "}`},
		Step{Name: "승인인데 호출 없음", As: "agent", Method: "POST", Path: "/internal/plans/{{plan}}/decision", Body: `{"approved":true,"userId":"` + AdminID + `"}`},
		Step{Name: "다른 호출 승인 409", As: "agent", Method: "POST", Path: "/internal/plans/{{plan}}/decision", Body: `{"approved":true,"userId":"` + AdminID + `","call":{"tool":"scale_resource","args":{"replicas":30},"command":[],"risk":"caution","target":{}}}`},
		Step{Name: "승인", As: "agent", Method: "POST", Path: "/internal/plans/{{plan}}/decision", Body: `{"approved":true,"userId":"` + AdminID + `","call":` + planCall + `}`},
		Step{Name: "실행 시작", As: "agent", Method: "POST", Path: "/internal/plans/{{plan}}/start"},
		Step{Name: "실행 결과", As: "agent", Method: "POST", Path: "/internal/plans/{{plan}}/result", Body: `{"success":true,"stdout":"scaled","stderr":"","exitCode":0}`},
		Step{Name: "run 의 계획", As: "agent", Method: "GET", Path: "/internal/runs/{{run}}/plans"},
		Step{Name: "계획 목록 (화면)", As: "admin", Method: "GET", Path: "/action-plans"},
		Step{Name: "계획 상세 (화면)", As: "admin", Method: "GET", Path: "/action-plans/{{plan}}",
			Known: "계획서 markdown 의 YAML 따옴표만 다르다 (SnakeYAML 작은따옴표, yaml.v3 큰따옴표). 칸·값은 같고 화면은 이 원문을 그리지 않는다 — docs/porting.md"},
		Step{Name: "없는 계획", As: "agent", Method: "GET", Path: "/internal/plans/01900000-0000-7000-8000-000000000999"},
		Step{Name: "run 끝내기", As: "agent", Method: "PATCH", Path: "/internal/runs/{{run}}", Body: `{"status":"completed"}`},
		Step{Name: "대화 상세", As: "admin", Method: "GET", Path: "/conversations/{{shared}}"},
		Step{Name: "작업 기록", As: "admin", Method: "GET", Path: "/conversations/{{shared}}/worklog?tz=Asia/Seoul"},
		Step{Name: "작업 기록 Markdown", As: "admin", Method: "GET", Path: "/conversations/{{shared}}/worklog/markdown?tz=Asia/Seoul"},
		Step{Name: "작업 기록 Markdown (시간대 모름)", As: "admin", Method: "GET", Path: "/conversations/{{shared}}/worklog/markdown?tz=Mars/Olympus"},
		Step{Name: "두 번째 요청", As: "agent:admin", Method: "POST", Path: runs, Body: `{"requestId":"r2","kind":"chat","mode":"ask","inputText":"다음"}`},
		Step{Name: "끊기 메시지 공백", As: "agent", Method: "POST", Path: "/internal/conversations/{{shared}}/interrupt", Body: `{"message":""}`},
		Step{Name: "대화 끊기", As: "agent", Method: "POST", Path: "/internal/conversations/{{shared}}/interrupt", Body: `{"message":"사용자가 멈췄습니다"}`},
		Step{Name: "고아 run 끊기", As: "agent", Method: "POST", Path: "/internal/runs/interrupt-orphaned", Body: `{"message":"재시작"}`},
		Step{Name: "레포 연결 상태 없음", As: "agent", Method: "GET", Path: "/internal/conversations/{{shared}}/repo-link-state"},
		Step{Name: "레포 연결 상태 저장", As: "agent", Method: "PUT", Path: "/internal/conversations/{{shared}}/repo-link-state", Body: `{"state":{"repo":"acme/manifests","linked":true}}`},
	)

	// 보고서 (본문은 두 서버 모두 뒤에서 만든다: 끝날 때까지 기다린 뒤 비교한다.
	// AI 정리는 서버마다 붙인 가짜 오픈소스 모델이 같은 답(LLMAnswer)을 준다. 모델이 받은 요청(프롬프트·스키마)도 비교한다. 지표는 "읽지 못함")
	add(
		Step{Name: "대화 보고서 만들기", As: "admin", Method: "POST", Path: "/conversations/{{shared}}/reports?tz=Asia/Seoul", Save: map[string]string{"report": "id"}},
		Step{Name: "대화 보고서 기다리기", Hook: waitReady("report", "admin")},
		Step{Name: "AI 가 받은 물음 (대화 보고서)", Inspect: llmRequests},
		Step{Name: "끝난 턴이 그대로면 앞의 것", As: "admin", Method: "POST", Path: "/conversations/{{shared}}/reports"},
		Step{Name: "보고서 하나 (본문)", As: "admin", Method: "GET", Path: "/reports/{{report}}"},
		Step{Name: "보고서 목록", As: "bob", Method: "GET", Path: "/reports"},
		Step{Name: "보고서 고치기", As: "bob", Method: "PUT", Path: "/reports/{{report}}", Body: `{"title":"고친 제목","content":"# 고친 본문","version":1}`},
		Step{Name: "낡은 version", As: "admin", Method: "PUT", Path: "/reports/{{report}}", Body: `{"title":"늦은","content":"x","version":1}`},
		Step{Name: "보고서 제목 공백", As: "admin", Method: "PUT", Path: "/reports/{{report}}", Body: `{"title":"  ","content":"x","version":2}`},
		Step{Name: "공유 보고서는 팀원이 못 지움", As: "bob", Method: "DELETE", Path: "/reports/{{report}}"},
		Step{Name: "남의 팀 보고서 404", As: "carol", Method: "GET", Path: "/reports/{{report}}"},
		Step{Name: "주간 보고서 만들기", As: "admin", Method: "POST", Path: "/clusters/{{cluster}}/weekly-reports?tz=Asia/Seoul", Save: map[string]string{"weekly": "id"}},
		Step{Name: "주간 보고서 기다리기", Hook: waitReady("weekly", "admin")},
		Step{Name: "AI 가 받은 물음 (주간 보고서)", Inspect: llmRequests},
		Step{Name: "주간 보고서 (본문)", As: "admin", Method: "GET", Path: "/reports/{{weekly}}"},
		Step{Name: "개인 대화 보고서", As: "bob", Method: "POST", Path: "/conversations/{{conv}}/reports", Save: map[string]string{"private": "id"}},
		Step{Name: "개인 대화 보고서 기다리기", Hook: waitReady("private", "bob")},
		Step{Name: "AI 가 받은 물음 (개인 보고서)", Inspect: llmRequests},
		Step{Name: "남의 개인 보고서 404", As: "admin", Method: "GET", Path: "/reports/{{private}}"},
		Step{Name: "개인 보고서 (본문)", As: "bob", Method: "GET", Path: "/reports/{{private}}"},
		Step{Name: "보고서 지우기", As: "admin", Method: "DELETE", Path: "/reports/{{weekly}}"},
		// Prometheus 가 있는 클러스터: 두 서버가 같은 가짜 Kubernetes API(TLS, CA 확인)를 서비스 프록시로 읽는다
		Step{Name: "Prometheus 클러스터 등록", As: "admin", Method: "POST", Path: "/clusters", Body: `{"teamId":"{{team}}","name":"prom","kubeconfig":"` + promKubeconfig + `"}`, Save: map[string]string{"prom": "id"}},
		Step{Name: "지표 주간 보고서 만들기", As: "admin", Method: "POST", Path: "/clusters/{{prom}}/weekly-reports?tz=Asia/Seoul", Save: map[string]string{"promWeekly": "id"}},
		Step{Name: "지표 주간 보고서 기다리기", Hook: waitReady("promWeekly", "admin")},
		Step{Name: "지표 주간 보고서 (본문)", As: "admin", Method: "GET", Path: "/reports/{{promWeekly}}"},
		// OKE 클러스터: 서버마다 가짜 OCI identity domain 에서 UPST 를 받고, 세션 키로 서명한 OKE 토큰으로 같은 가짜 Kubernetes API 를 읽는다
		Step{Name: "OCI 연결·OKE 클러스터 넣기", Hook: insertOKE},
		Step{Name: "OKE 주간 보고서 만들기", As: "admin", Method: "POST", Path: "/clusters/{{oke}}/weekly-reports?tz=Asia/Seoul", Save: map[string]string{"okeWeekly": "id"}},
		Step{Name: "OKE 주간 보고서 기다리기", Hook: waitReady("okeWeekly", "admin")},
		Step{Name: "OKE 주간 보고서 (본문)", As: "admin", Method: "GET", Path: "/reports/{{okeWeekly}}"},
		Step{Name: "OCI 토큰 교환 횟수", Inspect: func(t *Target) any { return t.OCI.Exchanges() }},
	)

	// OCI Cloud Shell 한 줄로 OKE 연결 (ServiceAccount 토큰 kubeconfig). 두 서버가 같은 가짜 Kubernetes API 에 닿아 본 뒤 등록한다
	okeIssue := func(body string) string { return `{"teamId":"{{team}}",` + body + `}` }
	add(
		Step{Name: "OKE 한 줄: 팀원은 못 만듦", As: "bob", Method: "POST", Path: "/clusters/oke/install-code", Body: okeIssue(`"accessLevel":"full"`)},
		Step{Name: "OKE 한 줄: 권한 레벨 틀림", As: "admin", Method: "POST", Path: "/clusters/oke/install-code", Body: okeIssue(`"accessLevel":"admin"`)},
		Step{Name: "OKE 한 줄: teamId 없음", As: "admin", Method: "POST", Path: "/clusters/oke/install-code", Body: `{"accessLevel":"full"}`},
		Step{Name: "OKE 한 줄: limited 에 namespace 없음", As: "admin", Method: "POST", Path: "/clusters/oke/install-code", Body: okeIssue(`"accessLevel":"limited"`)},
		Step{Name: "OKE 한 줄: 시스템 namespace", As: "admin", Method: "POST", Path: "/clusters/oke/install-code", Body: okeIssue(`"accessLevel":"limited","namespaces":["web","kukie-system"]`)},
		Step{Name: "OKE 한 줄: 같은 namespace 두 번", As: "admin", Method: "POST", Path: "/clusters/oke/install-code", Body: okeIssue(`"accessLevel":"limited","namespaces":["web"," web "]`)},
		Step{Name: "OKE 한 줄: 기본 namespace 가 고른 것 밖", As: "admin", Method: "POST", Path: "/clusters/oke/install-code", Body: okeIssue(`"accessLevel":"limited","namespaces":["web"],"defaultNamespace":"api"`)},
		Step{Name: "OKE 한 줄: full 에 kube-system", As: "admin", Method: "POST", Path: "/clusters/oke/install-code", Body: okeIssue(`"accessLevel":"full","defaultNamespace":"kube-system"`)},
		Step{Name: "OKE 한 줄: 기본 namespace 64자", As: "admin", Method: "POST", Path: "/clusters/oke/install-code", Body: okeIssue(`"accessLevel":"full","defaultNamespace":"` + strings.Repeat("a", 64) + `"`)},
		Step{Name: "OKE 한 줄: 이름 101자", As: "admin", Method: "POST", Path: "/clusters/oke/install-code", Body: okeIssue(`"accessLevel":"full","name":"` + strings.Repeat("x", 101) + `"`)},
		Step{Name: "OKE 한 줄 명령 만들기", As: "admin", Method: "POST", Path: "/clusters/oke/install-code",
			Body: okeIssue(`"accessLevel":"limited","namespaces":[" web ","api",""],"defaultNamespace":" api "`), Save: map[string]string{"okeCode": "code"}},
		Step{Name: "OKE 스크립트 (공개)", Method: "GET", Path: "/oke/install/{{okeCode}}/script"},
		Step{Name: "OKE 스크립트: 모양 틀린 코드", Method: "GET", Path: "/oke/install/short/script"},
		Step{Name: "OKE 스크립트: 없는 코드", Method: "GET", Path: "/oke/install/AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA/script"},
		Step{Name: "OKE 마치기: 본문 null", Method: "POST", Path: "/oke/install/{{okeCode}}/complete", Body: `null`},
		Step{Name: "OKE 마치기: 깨진 JSON", Method: "POST", Path: "/oke/install/{{okeCode}}/complete", Body: `{"kubeconfig":`},
		Step{Name: "OKE 마치기: kubeconfig 없음", Method: "POST", Path: "/oke/install/{{okeCode}}/complete", Body: `{"clusterName":"x"}`},
		Step{Name: "OKE 마치기: 클러스터 이름 256자", Method: "POST", Path: "/oke/install/{{okeCode}}/complete", Body: `{"kubeconfig":"x","clusterName":"` + strings.Repeat("x", 256) + `"}`},
		Step{Name: "OKE 마치기: 없는 코드", Method: "POST", Path: "/oke/install/short/complete", Body: `{"kubeconfig":"` + okeKubeconfig + `"}`},
		Step{Name: "OKE 마치기: kubeconfig 아님", Method: "POST", Path: "/oke/install/{{okeCode}}/complete", Body: `{"kubeconfig":"hello"}`},
		Step{Name: "OKE 마치기: 닿지 못함", Method: "POST", Path: "/oke/install/{{okeCode}}/complete",
			Body: `{"kubeconfig":"` + strings.ReplaceAll(okeKubeconfig, "{{kubeServer}}", "https://127.0.0.1:1") + `","clusterName":"x"}`},
		Step{Name: "OKE 마치기", Method: "POST", Path: "/oke/install/{{okeCode}}/complete", Body: `{"kubeconfig":"` + okeKubeconfig + `","clusterName":"  oke  "}`},
		Step{Name: "OKE 마치기: 쓴 코드", Method: "POST", Path: "/oke/install/{{okeCode}}/complete", Body: `{"kubeconfig":"` + okeKubeconfig + `"}`},
		Step{Name: "OKE 스크립트: 쓴 코드", Method: "GET", Path: "/oke/install/{{okeCode}}/script"},
		Step{Name: "OKE 한 줄로 등록한 클러스터", As: "admin", Method: "GET", Path: "/clusters?teamId={{team}}"},
	)

	// Oracle 계정 연결. 연결 마치기는 고객 identity domain 주소(idcs-….identity.oraclecloud.com)만 받아 가짜로 돌릴 수 없으니 검사까지만 보고,
	// 연결은 앞에서 DB 에 넣은 것(insertOKE)을 쓴다. 후보·등록은 서버마다 가짜 OCI(Container Engine·IAM·검색, 서명 확인)를 부른다
	ociBody := func(change string) string {
		b := map[string]string{"tenancyId": `"ocid1.tenancy.oc1..aaaaaaaatenancyaaaaaaaaaaaaaaaaaa"`, "homeRegion": `"ap-chuncheon-1"`,
			"regions": `["ap-chuncheon-1","ap-seoul-1"]`, "domainUrl": `"https://idcs-0123456789abcdef0123456789abcdef.identity.oraclecloud.com:443"`,
			"compartmentId": `"ocid1.tenancy.oc1..aaaaaaaatenancyaaaaaaaaaaaaaaaaaa"`, "serviceUserId": `"ocid1.user.oc1..aaaaaaaauseraaaaaaaaaaaaaaaaaaaa"`,
			"clientId": `"0123456789abcdef0123456789abcdef"`, "clientSecret": `"idcscs-test-secret-value"`, "trustId": `"fedcba9876543210fedcba9876543210"`}
		for _, kv := range strings.Split(change, ";") {
			if k, v, ok := strings.Cut(kv, "="); ok {
				if v == "" {
					delete(b, k)
				} else {
					b[k] = v
				}
			}
		}
		parts := []string{}
		for _, k := range []string{"tenancyId", "homeRegion", "regions", "domainUrl", "compartmentId", "serviceUserId", "clientId", "clientSecret", "trustId"} {
			if v, ok := b[k]; ok {
				parts = append(parts, `"`+k+`":`+v)
			}
		}
		return "{" + strings.Join(parts, ",") + "}"
	}
	manyRegions := make([]string, 61)
	for i := range manyRegions {
		manyRegions[i] = fmt.Sprintf(`"ap-r%c-1"`, 'a'+i%26) // 모양만 맞으면 된다 (중복은 거르기 전에 센다)
	}
	register := func(region, clusterID, namespace, name string) string {
		return `{"region":"` + region + `","clusterId":"` + clusterID + `","namespace":"` + namespace + `","name":"` + name + `"}`
	}
	add(
		Step{Name: "OCI 연결 명령: 팀원은 못 만듦", As: "bob", Method: "POST", Path: "/clusters/oci/install-code", Body: `{"teamId":"{{team}}"}`},
		Step{Name: "OCI 연결 명령: teamId 없음", As: "admin", Method: "POST", Path: "/clusters/oci/install-code", Body: `{}`},
		Step{Name: "OCI 연결 이름 가리기", Hook: maskOCIResourceName},
		Step{Name: "OCI 연결 명령 만들기", As: "admin", Method: "POST", Path: "/clusters/oci/install-code", Body: `{"teamId":"{{team}}"}`, Save: map[string]string{"ociCode": "code"}},
		Step{Name: "OCI 스크립트 (공개)", Method: "GET", Path: "/oci/install/{{ociCode}}/script"},
		Step{Name: "OCI 스크립트: 없는 코드", Method: "GET", Path: "/oci/install/AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA/script"},
		Step{Name: "OCI 마치기: 본문 null", Method: "POST", Path: "/oci/install/{{ociCode}}/complete", Body: `null`},
		Step{Name: "OCI 마치기: trustId 없음", Method: "POST", Path: "/oci/install/{{ociCode}}/complete", Body: ociBody("trustId=")},
		Step{Name: "OCI 마치기: identity domain 주소 아님", Method: "POST", Path: "/oci/install/{{ociCode}}/complete", Body: ociBody(`domainUrl="https://evil.example.com"`)},
		Step{Name: "OCI 마치기: http identity domain", Method: "POST", Path: "/oci/install/{{ociCode}}/complete",
			Body: ociBody(`domainUrl="http://idcs-0123456789abcdef0123456789abcdef.identity.oraclecloud.com"`)},
		Step{Name: "OCI 마치기: 테넌시 OCID 아님", Method: "POST", Path: "/oci/install/{{ociCode}}/complete", Body: ociBody(`tenancyId="ocid1.compartment.oc1..aaaaaaaaaaaaaaaaaaaaaaaaaaaa"`)},
		Step{Name: "OCI 마치기: regions 비었음", Method: "POST", Path: "/oci/install/{{ociCode}}/complete", Body: ociBody(`regions=[]`)},
		Step{Name: "OCI 마치기: regions 61개", Method: "POST", Path: "/oci/install/{{ociCode}}/complete", Body: ociBody(`regions=[` + strings.Join(manyRegions, ",") + `]`)},
		Step{Name: "OCI 마치기: clientSecret 공백", Method: "POST", Path: "/oci/install/{{ociCode}}/complete", Body: ociBody(`clientSecret="has space in it"`)},
		Step{Name: "OCI 마치기: 없는 코드", Method: "POST", Path: "/oci/install/short/complete", Body: ociBody("")},
		Step{Name: "OCI 마치기: 리전 꼴 틀림", Method: "POST", Path: "/oci/install/{{ociCode}}/complete", Body: ociBody(`regions=["ap-chuncheon-1","evil.com/x"]`)},
		Step{Name: "OCI 마치기: 홈 리전이 목록 밖", Method: "POST", Path: "/oci/install/{{ociCode}}/complete", Body: ociBody(`regions=["ap-seoul-1"]`)},
		Step{Name: "OCI 지우기 스크립트 (공개)", Method: "GET", Path: "/oci/uninstall/kukie-0123456789ab/script"},
		Step{Name: "OCI 지우기 스크립트: 이름 틀림", Method: "GET", Path: "/oci/uninstall/other-name/script"},
		Step{Name: "OCI 연결 목록", As: "admin", Method: "GET", Path: "/clusters/oci/connections?teamId={{team}}", Save: map[string]string{"ociConn": "0.id"}},
		Step{Name: "OCI 연결 목록: 팀원", As: "bob", Method: "GET", Path: "/clusters/oci/connections?teamId={{team}}"},
		Step{Name: "OCI 연결 목록: teamId 없음", As: "admin", Method: "GET", Path: "/clusters/oci/connections"},
		Step{Name: "OKE 후보", As: "admin", Method: "GET", Path: "/clusters/oci/connections/{{ociConn}}/candidates"},
		Step{Name: "OKE 후보: 팀원", As: "bob", Method: "GET", Path: "/clusters/oci/connections/{{ociConn}}/candidates"},
		Step{Name: "OKE 후보: 남의 연결", As: "carol", Method: "GET", Path: "/clusters/oci/connections/{{ociConn}}/candidates"},
		Step{Name: "OKE 후보: uuid 아님", As: "admin", Method: "GET", Path: "/clusters/oci/connections/abc/candidates"},
		Step{Name: "OKE 등록: 구독 안 한 리전", As: "admin", Method: "POST", Path: "/clusters/oci/connections/{{ociConn}}/clusters", Body: register("us-ashburn-1", compareOKEID, "default", "oke2")},
		Step{Name: "OKE 등록: kube-system", As: "admin", Method: "POST", Path: "/clusters/oci/connections/{{ociConn}}/clusters", Body: register("ap-chuncheon-1", compareOKEID, "kube-system", "oke2")},
		Step{Name: "OKE 등록: OCID 아님", As: "admin", Method: "POST", Path: "/clusters/oci/connections/{{ociConn}}/clusters", Body: register("ap-chuncheon-1", "ocid1.cluster.oc1.ap-chuncheon-1.compare", "default", "oke2")},
		Step{Name: "OKE 등록: 이름 공백", As: "admin", Method: "POST", Path: "/clusters/oci/connections/{{ociConn}}/clusters", Body: register("ap-chuncheon-1", compareOKEID, "default", "  ")},
		Step{Name: "OKE 등록: region 없음", As: "admin", Method: "POST", Path: "/clusters/oci/connections/{{ociConn}}/clusters", Body: `{"clusterId":"` + compareOKEID + `","namespace":"default","name":"oke2"}`},
		Step{Name: "OKE 등록: 이름 겹침", As: "admin", Method: "POST", Path: "/clusters/oci/connections/{{ociConn}}/clusters", Body: register("ap-chuncheon-1", compareOKEID, "default", " oke ")},
		Step{Name: "OKE 등록: 없는 클러스터", As: "admin", Method: "POST", Path: "/clusters/oci/connections/{{ociConn}}/clusters", Body: register("ap-chuncheon-1", "ocid1.cluster.oc1.ap-chuncheon-1.aaaaaaaamissingaaaaaaaaaaa", "default", "oke2")},
		Step{Name: "OKE 등록: 아직 만드는 중", As: "admin", Method: "POST", Path: "/clusters/oci/connections/{{ociConn}}/clusters", Body: register("ap-chuncheon-1", compareCreatingID, "default", "oke2")},
		Step{Name: "OKE 등록: 팀원", As: "bob", Method: "POST", Path: "/clusters/oci/connections/{{ociConn}}/clusters", Body: register("ap-chuncheon-1", compareOKEID, "default", "oke2")},
		Step{Name: "OKE 등록", As: "admin", Method: "POST", Path: "/clusters/oci/connections/{{ociConn}}/clusters", Body: register(" ap-chuncheon-1 ", compareOKEID, " default ", " oke2 "), Save: map[string]string{"oke2": "id"}},
		Step{Name: "OKE 등록: 같은 대상", As: "admin", Method: "POST", Path: "/clusters/oci/connections/{{ociConn}}/clusters", Body: register("ap-chuncheon-1", compareOKEID, "default", "oke3")},
		Step{Name: "OKE 후보 (등록 뒤)", As: "admin", Method: "GET", Path: "/clusters/oci/connections/{{ociConn}}/candidates"},
		Step{Name: "OCI 토큰 교환 횟수 (등록 뒤)", Inspect: func(t *Target) any { return t.OCI.Exchanges() }},
		Step{Name: "OCI 서명 틀린 호출", Inspect: func(t *Target) any { return t.OCI.BadSignatures() }},
		Step{Name: "OCI 연결 해제: 팀원", As: "bob", Method: "DELETE", Path: "/clusters/oci/connections/{{ociConn}}"},
		Step{Name: "OCI 연결 해제", As: "admin", Method: "DELETE", Path: "/clusters/oci/connections/{{ociConn}}"},
		Step{Name: "OCI 연결 해제 뒤 OKE 연결 정보", As: "agent:admin", Method: "GET", Path: "/internal/clusters/{{oke2}}/connection"},
		Step{Name: "OCI 연결 해제 뒤 목록", As: "admin", Method: "GET", Path: "/clusters/oci/connections?teamId={{team}}"},
		Step{Name: "OCI 연결 해제 뒤 후보", As: "admin", Method: "GET", Path: "/clusters/oci/connections/{{ociConn}}/candidates"},
		Step{Name: "OCI 연결 해제 두 번", As: "admin", Method: "DELETE", Path: "/clusters/oci/connections/{{ociConn}}"},
	)

	// AWS 계정 연결 (Kotlin AwsClusterController·AwsInstallController). 서버마다 가짜 STS·EKS 를 두고, EKS prod 의 API 서버는 같은 가짜 Kubernetes API 다.
	// ExternalId 와 연결 코드는 서버마다 다른 난수라 Save 한 이름으로 바꿔 비교한다
	conn := func(path string) string { return "/clusters/aws/connections/{{awsConn}}" + path }
	role := func(body string) string {
		return `{"roleArn":"arn:aws:iam::123456789012:role/KukieAccess-{{awsExt}}","gpuNodeControl":false,` + body + `}`
	}
	eksBody := func(fields string) string { return `{"connectionId":"{{awsConn}}",` + fields + `}` }
	const eksOK = `"accountId":"123456789012","region":"ap-northeast-2","clusterName":"prod"`
	add(
		Step{Name: "AWS 연결: 팀원은 시작 못 함", As: "bob", Method: "POST", Path: "/clusters/aws/connections", Body: `{"teamId":"{{team}}"}`},
		Step{Name: "AWS 연결: teamId 없음", As: "admin", Method: "POST", Path: "/clusters/aws/connections", Body: `{}`},
		Step{Name: "AWS 연결 시작", As: "admin", Method: "POST", Path: "/clusters/aws/connections", Body: `{"teamId":"{{team}}"}`,
			Save: map[string]string{"awsConn": "id", "awsExt": "externalId"}},
		Step{Name: "AWS 연결 다시 시작 (같은 연결)", As: "admin", Method: "POST", Path: "/clusters/aws/connections", Body: `{"teamId":"{{team}}"}`},
		Step{Name: "AWS 연결 목록", As: "admin", Method: "GET", Path: "/clusters/aws/connections?teamId={{team}}"},
		Step{Name: "AWS 연결 목록: teamId 없음", As: "admin", Method: "GET", Path: "/clusters/aws/connections"},
		Step{Name: "AWS 연결 목록: 팀원", As: "bob", Method: "GET", Path: "/clusters/aws/connections?teamId={{team}}"},
		Step{Name: "AWS 템플릿", As: "admin", Method: "GET", Path: conn("/template")},
		Step{Name: "AWS 템플릿: 고른 값", As: "admin", Method: "GET", Path: conn("/template?accessLevel=limited&allowedNamespaces=team-*&gpuNodeControl=true&gpuClusterPattern=gpu-%3F")},
		Step{Name: "AWS 템플릿: 권한 레벨 틀림", As: "admin", Method: "GET", Path: conn("/template?accessLevel=admin")},
		Step{Name: "AWS 템플릿: GPU 패턴 없음", As: "admin", Method: "GET", Path: conn("/template?accessLevel=full&gpuNodeControl=true")},
		Step{Name: "AWS 템플릿: namespace 패턴 틀림", As: "admin", Method: "GET", Path: conn("/template?accessLevel=limited&allowedNamespaces=Kukie")},
		Step{Name: "AWS 템플릿: GPU 패턴 틀림", As: "admin", Method: "GET", Path: conn("/template?accessLevel=full&gpuClusterPattern=a%2Fb")},
		Step{Name: "AWS 템플릿: 팀원", As: "bob", Method: "GET", Path: conn("/template")},
		Step{Name: "AWS 템플릿: 없는 연결", As: "admin", Method: "GET", Path: "/clusters/aws/connections/01900000-0000-7000-8000-000000000999/template"},
		Step{Name: "AWS 템플릿: 모양 틀린 id", As: "admin", Method: "GET", Path: "/clusters/aws/connections/nope/template"},
		Step{Name: "AWS 한 줄: 팀원은 못 만듦", As: "bob", Method: "POST", Path: conn("/install-code"), Body: `{"accessLevel":"full"}`},
		Step{Name: "AWS 한 줄: 권한 레벨 틀림", As: "admin", Method: "POST", Path: conn("/install-code"), Body: `{"accessLevel":"admin"}`},
		Step{Name: "AWS 한 줄: 권한 레벨 없음", As: "admin", Method: "POST", Path: conn("/install-code"), Body: `{}`},
		Step{Name: "AWS 한 줄: GPU 패턴 없음", As: "admin", Method: "POST", Path: conn("/install-code"), Body: `{"accessLevel":"full","gpuNodeControl":true}`},
		Step{Name: "AWS 한 줄: namespace 패턴 틀림", As: "admin", Method: "POST", Path: conn("/install-code"), Body: `{"accessLevel":"limited","allowedNamespaces":"Kukie"}`},
		Step{Name: "AWS 한 줄: GPU 패턴 틀림", As: "admin", Method: "POST", Path: conn("/install-code"), Body: `{"accessLevel":"full","gpuClusterPattern":"a/b"}`},
		Step{Name: "AWS 한 줄: 없는 연결", As: "admin", Method: "POST", Path: "/clusters/aws/connections/01900000-0000-7000-8000-000000000999/install-code", Body: `{"accessLevel":"full"}`},
		Step{Name: "AWS 한 줄 명령 만들기", As: "admin", Method: "POST", Path: conn("/install-code"),
			Body: `{"accessLevel":"limited","gpuNodeControl":false,"gpuClusterPattern":""}`, Save: map[string]string{"awsCode": "code"}},
		Step{Name: "AWS 템플릿 (공개)", Method: "GET", Path: "/aws/install/{{awsCode}}/template"},
		Step{Name: "AWS 템플릿 (공개): 모양 틀린 코드", Method: "GET", Path: "/aws/install/short/template"},
		Step{Name: "AWS 템플릿 (공개): 없는 코드", Method: "GET", Path: "/aws/install/AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA/template"},
		Step{Name: "AWS 마치기: 본문 null", Method: "POST", Path: "/aws/install/{{awsCode}}/complete", Body: `null`},
		Step{Name: "AWS 마치기: 깨진 JSON", Method: "POST", Path: "/aws/install/{{awsCode}}/complete", Body: `{"accountId":`},
		Step{Name: "AWS 마치기: accountId 없음", Method: "POST", Path: "/aws/install/{{awsCode}}/complete", Body: `{}`},
		Step{Name: "AWS 마치기: 12자리 아님", Method: "POST", Path: "/aws/install/{{awsCode}}/complete", Body: `{"accountId":"12345678901a"}`},
		Step{Name: "AWS 마치기: 없는 코드", Method: "POST", Path: "/aws/install/short/complete", Body: `{"accountId":"123456789012"}`},
		Step{Name: "AWS 역할: 팀원", As: "bob", Method: "POST", Path: conn("/role"), Body: role(`"accessLevel":"full"`)},
		Step{Name: "AWS 역할: 빈 ARN", As: "admin", Method: "POST", Path: conn("/role"), Body: `{"roleArn":" ","accessLevel":"full","gpuNodeControl":false}`},
		Step{Name: "AWS 역할: 201자 ARN", As: "admin", Method: "POST", Path: conn("/role"), Body: `{"roleArn":"` + strings.Repeat("a", 201) + `","accessLevel":"full","gpuNodeControl":false}`},
		Step{Name: "AWS 역할: gpuNodeControl 없음", As: "admin", Method: "POST", Path: conn("/role"), Body: `{"roleArn":"x","accessLevel":"full"}`},
		Step{Name: "AWS 역할: 권한 레벨 틀림", As: "admin", Method: "POST", Path: conn("/role"), Body: role(`"accessLevel":"admin"`)},
		Step{Name: "AWS 역할: GPU 패턴 틀림", As: "admin", Method: "POST", Path: conn("/role"), Body: role(`"accessLevel":"full","gpuClusterPattern":"a/b"`)},
		Step{Name: "AWS 역할: 다른 연결의 역할", As: "admin", Method: "POST", Path: conn("/role"),
			Body: `{"roleArn":"arn:aws:iam::123456789012:role/KukieAccess-kukie-0000000000000000","accessLevel":"full","gpuNodeControl":false}`},
		Step{Name: "EKS 후보: 12자리 아님", As: "admin", Method: "POST", Path: "/clusters/aws/candidates", Body: `{"connectionId":"{{awsConn}}","accountId":"12345"}`},
		Step{Name: "EKS 후보: 없는 연결", As: "admin", Method: "POST", Path: "/clusters/aws/candidates", Body: `{"connectionId":"01900000-0000-7000-8000-000000000999","accountId":"123456789012"}`},
		Step{Name: "EKS 후보: 팀원", As: "bob", Method: "POST", Path: "/clusters/aws/candidates", Body: `{"connectionId":"{{awsConn}}","accountId":"123456789012"}`},
		Step{Name: "EKS 등록: 계정 모양", As: "admin", Method: "POST", Path: "/clusters/aws", Body: eksBody(`"accountId":"1","region":"r","clusterName":"c","namespace":"n","name":"x"`)},
		Step{Name: "EKS 등록: 리전 빔", As: "admin", Method: "POST", Path: "/clusters/aws", Body: eksBody(`"accountId":"123456789012","region":" ","clusterName":"c","namespace":"n","name":"x"`)},
		Step{Name: "EKS 등록: 클러스터 이름 모양", As: "admin", Method: "POST", Path: "/clusters/aws", Body: eksBody(`"accountId":"123456789012","region":"r","clusterName":"-c","namespace":"n","name":"x"`)},
		Step{Name: "EKS 등록: 이름 101자", As: "admin", Method: "POST", Path: "/clusters/aws", Body: eksBody(eksOK + `,"namespace":"web","name":"` + strings.Repeat("x", 101) + `"`)},
		Step{Name: "EKS 등록: 설정 안 한 리전", As: "admin", Method: "POST", Path: "/clusters/aws", Body: eksBody(`"accountId":"123456789012","region":"us-east-1","clusterName":"prod","namespace":"web","name":"x"`)},
		Step{Name: "EKS 등록: 시스템 namespace", As: "admin", Method: "POST", Path: "/clusters/aws", Body: eksBody(eksOK + `,"namespace":"kube-system","name":"x"`)},
		Step{Name: "EKS 등록: 같은 이름", As: "admin", Method: "POST", Path: "/clusters/aws", Body: eksBody(eksOK + `,"namespace":"web","name":"dev"`)},
		Step{Name: "EKS 등록: 팀원", As: "bob", Method: "POST", Path: "/clusters/aws", Body: eksBody(eksOK + `,"namespace":"web","name":"x"`)},
		// 여기부터 가짜 STS·EKS 를 부른다
		Step{Name: "EKS 후보", As: "admin", Method: "POST", Path: "/clusters/aws/candidates", Body: `{"connectionId":"{{awsConn}}","accountId":"123456789012"}`},
		Step{Name: "EKS 등록", As: "admin", Method: "POST", Path: "/clusters/aws", Body: eksBody(eksOK + `,"namespace":" kukie-demo ","name":" 운영 EKS "`), Save: map[string]string{"eks": "id"}},
		Step{Name: "EKS 등록: 같은 주소와 namespace", As: "admin", Method: "POST", Path: "/clusters/aws", Body: eksBody(eksOK + `,"namespace":"kukie-demo","name":"다른 이름"`)},
		Step{Name: "EKS 등록: 같은 EKS 의 다른 namespace", As: "admin", Method: "POST", Path: "/clusters/aws", Body: eksBody(eksOK + `,"namespace":"kukie-two","name":"API"`)},
		Step{Name: "EKS 쓰기 호출 (가짜 AWS)", Inspect: awsCalls, Want: []string{"CreateAccessEntry prod",
			"AssociateAccessPolicy prod AmazonEKSEditPolicy [kukie-demo]", "AssociateAccessPolicy prod AmazonEKSEditPolicy [kukie-demo kukie-two]"}},
		Step{Name: "AWS 마치기", Method: "POST", Path: "/aws/install/{{awsCode}}/complete", Body: `{"accountId":"123456789012"}`},
		Step{Name: "AWS 마치기: 쓴 코드", Method: "POST", Path: "/aws/install/{{awsCode}}/complete", Body: `{"accountId":"123456789012"}`},
		Step{Name: "AWS 마치기 뒤 EKS 쓰기 호출", Inspect: awsCalls, Want: []string{"DeleteAccessEntry prod", "CreateAccessEntry prod",
			"AssociateAccessPolicy prod AmazonEKSEditPolicy [kukie-demo]", "AssociateAccessPolicy prod AmazonEKSEditPolicy [kukie-demo kukie-two]"}},
		Step{Name: "AWS 연결 목록: 연결됨", As: "admin", Method: "GET", Path: "/clusters/aws/connections?teamId={{team}}"},
		Step{Name: "AWS 역할: 다른 계정", As: "admin", Method: "POST", Path: conn("/role"), Body: `{"roleArn":"arn:aws:iam::210987654321:role/KukieAccess-{{awsExt}}","accessLevel":"full","gpuNodeControl":false}`},
		Step{Name: "AWS 역할: full 로 바꾸기", As: "admin", Method: "POST", Path: conn("/role"), Body: `{"roleArn":"arn:aws:iam::123456789012:role/KukieAccess-{{awsExt}}","accessLevel":"full","gpuNodeControl":true,"gpuClusterPattern":"prod"}`},
		Step{Name: "full 로 바꾼 뒤 EKS 쓰기 호출", Inspect: awsCalls,
			Want: []string{"AssociateAccessPolicy prod AmazonEKSClusterAdminPolicy", "DisassociateAccessPolicy prod AmazonEKSEditPolicy"}},
		Step{Name: "EKS 클러스터 목록", As: "admin", Method: "GET", Path: "/clusters?teamId={{team}}"},
	)

	// GPU 노드 그룹·사전 검사 (Kotlin GpuClusterController). 위에서 연결을 full + GpuNodeControl + 패턴 prod 로 바꿨다.
	// 노드 그룹은 서버마다 가짜 EKS 에, 사전 검사 Job·Pod 는 같은 가짜 Kubernetes API 에 있다.
	gpu := func(path string) string { return "/clusters/{{eks}}/gpu" + path }
	add(
		Step{Name: "GPU 노드 그룹 (팀원)", As: "bob", Method: "GET", Path: gpu("/node-groups")},
		Step{Name: "GPU 노드 그룹: kubeconfig 클러스터", As: "admin", Method: "GET", Path: "/clusters/{{cluster}}/gpu/node-groups"},
		Step{Name: "GPU 노드 그룹: 남의 클러스터", As: "carol", Method: "GET", Path: gpu("/node-groups")},
		Step{Name: "GPU 노드 그룹: 모양 틀린 id", As: "admin", Method: "GET", Path: "/clusters/nope/gpu/node-groups"},
		Step{Name: "GPU 노드 수: 팀원", As: "bob", Method: "PUT", Path: gpu("/node-groups/gpu"), Body: `{"desired":1}`},
		Step{Name: "GPU 노드 수: desired 없음", As: "admin", Method: "PUT", Path: gpu("/node-groups/gpu"), Body: `{}`},
		Step{Name: "GPU 노드 수: desired null", As: "admin", Method: "PUT", Path: gpu("/node-groups/gpu"), Body: `{"desired":null}`},
		Step{Name: "GPU 노드 수: max 넘음", As: "admin", Method: "PUT", Path: gpu("/node-groups/gpu"), Body: `{"desired":5}`},
		Step{Name: "GPU 노드 수: GPU 아닌 그룹", As: "admin", Method: "PUT", Path: gpu("/node-groups/general"), Body: `{"desired":1}`},
		Step{Name: "GPU 노드 수: 없는 그룹", As: "admin", Method: "PUT", Path: gpu("/node-groups/missing"), Body: `{"desired":1}`},
		Step{Name: "GPU 노드 수: 이름 모양", As: "admin", Method: "PUT", Path: gpu("/node-groups/bad.name"), Body: `{"desired":1}`},
		Step{Name: "GPU 노드 수: 같은 값", As: "admin", Method: "PUT", Path: gpu("/node-groups/gpu"), Body: `{"desired":0}`},
		Step{Name: "GPU 노드 수 바꾸기", As: "admin", Method: "PUT", Path: gpu("/node-groups/gpu"), Body: `{"desired":1}`},
		Step{Name: "GPU 노드 수 바꾼 EKS 호출", Inspect: awsCalls, Want: []string{"UpdateNodegroupConfig prod gpu desired=1 min=0 max=2"}},
		Step{Name: "GPU 노드 그룹: 바뀐 뒤", As: "admin", Method: "GET", Path: gpu("/node-groups")},
		Step{Name: "GPU 노드 수: kubeconfig 클러스터", As: "admin", Method: "PUT", Path: "/clusters/{{cluster}}/gpu/node-groups/gpu", Body: `{"desired":1}`},
		Step{Name: "사전 검사: 팀원", As: "bob", Method: "POST", Path: gpu("/precheck")},
		Step{Name: "사전 검사: kubeconfig 클러스터", As: "admin", Method: "POST", Path: "/clusters/{{cluster}}/gpu/precheck"},
		Step{Name: "사전 검사 시작", As: "admin", Method: "POST", Path: gpu("/precheck"), Save: map[string]string{"precheck": "name"}},
		Step{Name: "사전 검사 Job (가짜 Kubernetes)", Inspect: func(t *Target) any { return t.Kube.Jobs()[t.Vars["precheck"]] }},
		Step{Name: "사전 검사: Pod 아직 없음", As: "admin", Method: "GET", Path: gpu("/precheck/{{precheck}}")},
		Step{Name: "사전 검사 Pod: 이미지 못 받음", Hook: precheckPod(map[string]any{"phase": "Pending",
			"containerStatuses": []any{map[string]any{"state": map[string]any{"waiting": map[string]any{"reason": "ImagePullBackOff"}}}}})},
		Step{Name: "사전 검사: 이미지 못 받음", As: "admin", Method: "GET", Path: gpu("/precheck/{{precheck}}")},
		Step{Name: "사전 검사 Pod: 끝남", Hook: precheckPod(map[string]any{"phase": "Succeeded", "containerStatuses": []any{map[string]any{"state": map[string]any{
			"terminated": map[string]any{"message": `{"gateway":0,"huggingface":6,"registry":60}`}}}}})},
		Step{Name: "사전 검사: 끝남", As: "admin", Method: "GET", Path: gpu("/precheck/{{precheck}}")},
		Step{Name: "사전 검사 Pod: 약속과 다른 결과", Hook: precheckPod(map[string]any{"phase": "Succeeded", "containerStatuses": []any{map[string]any{"state": map[string]any{
			"terminated": map[string]any{"message": `{"gateway":"<script>"}`}}}}})},
		Step{Name: "사전 검사: 약속과 다른 결과", As: "admin", Method: "GET", Path: gpu("/precheck/{{precheck}}")},
		Step{Name: "사전 검사: 이름 모양", As: "admin", Method: "GET", Path: gpu("/precheck/other-job")},
		Step{Name: "사전 검사: 지워진 Job", As: "admin", Method: "GET", Path: gpu("/precheck/kukie-gpu-precheck-1")},
		Step{Name: "사전 검사 결과: 팀원", As: "bob", Method: "GET", Path: gpu("/precheck/{{precheck}}")},
	)

	// 모델 띄우기·연장·측정·대화·중지 (Kotlin GpuClusterController). ServedModel CRD 와 대화 프록시는 서버마다의 가짜 Kubernetes 에 있다.
	served := func(path string) string { return gpu("/served-models" + path) }
	model := func(fields string) string { return `{"model":"openai/gpt-oss-20b","storageGi":40` + fields + `}` }
	add(
		Step{Name: "모델 시작: 팀원", As: "bob", Method: "POST", Path: served(""), Body: model("")},
		Step{Name: "모델 시작: kubeconfig 클러스터", As: "admin", Method: "POST", Path: "/clusters/{{cluster}}/gpu/served-models", Body: model("")},
		Step{Name: "모델 시작: 모양 틀린 모델", As: "admin", Method: "POST", Path: served(""), Body: `{"model":"no-slash","storageGi":40}`},
		Step{Name: "모델 시작: 저장 공간 19", As: "admin", Method: "POST", Path: served(""), Body: `{"model":"openai/gpt-oss-20b","storageGi":19}`},
		Step{Name: "모델 시작: 저장 공간 501", As: "admin", Method: "POST", Path: served(""), Body: `{"model":"openai/gpt-oss-20b","storageGi":501}`},
		Step{Name: "모델 시작: storageGi 없음", As: "admin", Method: "POST", Path: served(""), Body: `{"model":"openai/gpt-oss-20b"}`},
		Step{Name: "모델 시작: gpus 3", As: "admin", Method: "POST", Path: served(""), Body: model(`,"gpus":3`)},
		Step{Name: "모델 시작: gpus 2.0", As: "admin", Method: "POST", Path: served(""), Body: model(`,"gpus":2.0`)},
		Step{Name: "모델 시작: gpus 글자", As: "admin", Method: "POST", Path: served(""), Body: model(`,"gpus":"2"`)},
		Step{Name: "모델 시작", As: "admin", Method: "POST", Path: served(""), Body: model(`,"gpus":null`)},
		Step{Name: "모델 시작: 이미 있음", As: "admin", Method: "POST", Path: served(""), Body: `{"model":"openai/gpt-oss-120b","storageGi":100,"gpus":4}`},
		Step{Name: "만든 ServedModel (가짜 Kubernetes)", Inspect: servedWrites},
		Step{Name: "시작한 모델은 즐겨찾기에", As: "bob", Method: "GET", Path: gpu("/model-favorites")},
		Step{Name: "대화: 아직 뜨는 중", As: "admin", Method: "POST", Path: served("/gpt-oss-20b/chat"), Body: `{"messages":[{"role":"user","content":"안녕"}]}`},
		Step{Name: "연장: 뜨는 중이어도 됨", As: "admin", Method: "POST", Path: served("/gpt-oss-20b/extend"), Body: `{"hours":2}`},
		Step{Name: "측정: 뜨는 중", As: "admin", Method: "POST", Path: served("/gpt-oss-20b/measure")},
		Step{Name: "ServedModel 을 Ready 로", Hook: func(_ context.Context, t *Target) error {
			t.Kube.SetServedModel("gpt-oss-20b", testsupport.ServedModel("gpt-oss-20b", "openai/gpt-oss-20b", "Ready"))
			t.Kube.SetChat(compareChat)
			return nil
		}},
		Step{Name: "연장: 0시간", As: "admin", Method: "POST", Path: served("/gpt-oss-20b/extend"), Body: `{"hours":0}`},
		Step{Name: "연장: 5시간", As: "admin", Method: "POST", Path: served("/gpt-oss-20b/extend"), Body: `{"hours":5}`},
		Step{Name: "연장: 팀원", As: "bob", Method: "POST", Path: served("/gpt-oss-20b/extend"), Body: `{"hours":1}`},
		Step{Name: "연장: 이름 모양", As: "admin", Method: "POST", Path: served("/Bad_Name/extend"), Body: `{"hours":1}`},
		Step{Name: "연장: 없는 모델", As: "admin", Method: "POST", Path: served("/gpt-oss-120b/extend"), Body: `{"hours":1}`},
		Step{Name: "연장", As: "admin", Method: "POST", Path: served("/gpt-oss-20b/extend"), Body: `{"hours":1}`},
		Step{Name: "측정", As: "admin", Method: "POST", Path: served("/gpt-oss-20b/measure"), Save: map[string]string{"measure": "request"}},
		Step{Name: "측정: 팀원", As: "bob", Method: "POST", Path: served("/gpt-oss-20b/measure")},
		Step{Name: "측정: 이름 모양", As: "admin", Method: "POST", Path: served("/a..b/measure")},
		Step{Name: "연장·측정이 쓴 annotation (가짜 Kubernetes)", Inspect: servedWrites},
		Step{Name: "대화: 팀원", As: "bob", Method: "POST", Path: served("/gpt-oss-20b/chat"), Body: `{"messages":[{"role":"user","content":"안녕"}]}`},
		Step{Name: "대화: 메시지 없음", As: "admin", Method: "POST", Path: served("/gpt-oss-20b/chat"), Body: `{"messages":[]}`},
		Step{Name: "대화: role 틀림", As: "admin", Method: "POST", Path: served("/gpt-oss-20b/chat"), Body: `{"messages":[{"role":"tool","content":"x"}]}`},
		Step{Name: "대화: content 없음", As: "admin", Method: "POST", Path: served("/gpt-oss-20b/chat"), Body: `{"messages":[{"role":"user"}]}`},
		Step{Name: "대화: 최대 토큰 2049", As: "admin", Method: "POST", Path: served("/gpt-oss-20b/chat"), Body: `{"messages":[{"role":"user","content":"x"}],"maxTokens":2049}`},
		Step{Name: "대화: 온도 2.1", As: "admin", Method: "POST", Path: served("/gpt-oss-20b/chat"), Body: `{"messages":[{"role":"user","content":"x"}],"temperature":2.1}`},
		Step{Name: "대화: 1MiB 넘음", As: "admin", Method: "POST", Path: served("/gpt-oss-20b/chat"),
			Body: `{"messages":[{"role":"user","content":"` + strings.Repeat("가", 1024*1024/3+1) + `"}]}`},
		Step{Name: "대화: 이름 모양", As: "admin", Method: "POST", Path: served("/Bad_Name/chat"), Body: `{"messages":[{"role":"user","content":"안녕"}]}`},
		Step{Name: "대화 (SSE, 숫자 빼고)", As: "admin", Method: "POST", Path: served("/gpt-oss-20b/chat"),
			Body: `{"messages":[{"role":"system","content":"짧게 <답>"},{"role":"user","content":"안녕 & 반가워"}],"maxTokens":64,"temperature":0.5}`, Digits: true},
		Step{Name: "모델이 받은 대화 요청 (가짜 Kubernetes)", Inspect: func(t *Target) any {
			calls := t.Kube.ChatCalls()
			out := []any{}
			for _, c := range calls {
				var body any
				_ = json.Unmarshal(c.Body, &body)
				out = append(out, map[string]any{"path": c.Path, "body": body, "eksToken": strings.HasPrefix(c.Authorization, "Bearer k8s-aws-v1.")})
			}
			return out
		}},
		Step{Name: "모델 중지: 팀원", As: "bob", Method: "DELETE", Path: served("/gpt-oss-20b")},
		Step{Name: "모델 중지: 이름 모양", As: "admin", Method: "DELETE", Path: served("/Upper")},
		Step{Name: "모델 중지", As: "admin", Method: "DELETE", Path: served("/gpt-oss-20b")},
		Step{Name: "모델 중지: 이미 없음", As: "admin", Method: "DELETE", Path: served("/gpt-oss-20b")},
		Step{Name: "모델 중지: kubeconfig 클러스터", As: "admin", Method: "DELETE", Path: "/clusters/{{cluster}}/gpu/served-models/gpt-oss-20b"},
		Step{Name: "중지한 ServedModel (가짜 Kubernetes)", Inspect: servedWrites},
	)

	// 모델 즐겨찾기·후보 (Kotlin ModelFavoriteController·ModelCandidateController). 두 서버가 같은 가짜 허깅페이스를 부른다.
	favorites := gpu("/model-favorites")
	add(
		Step{Name: "즐겨찾기: 처음", As: "bob", Method: "GET", Path: favorites},
		Step{Name: "즐겨찾기 넣기", As: "admin", Method: "PUT", Path: favorites, Body: `{"model":"openai/gpt-oss-20b"}`},
		Step{Name: "즐겨찾기 넣기: 순위 밖 모델", As: "admin", Method: "PUT", Path: favorites, Body: `{"model":"Qwen/Qwen3-32B"}`},
		Step{Name: "즐겨찾기 넣기: 사라진 모델", As: "admin", Method: "PUT", Path: favorites, Body: `{"model":"gone/model-70B"}`},
		Step{Name: "즐겨찾기 넣기: 같은 모델", As: "admin", Method: "PUT", Path: favorites, Body: `{"model":"openai/gpt-oss-20b"}`},
		Step{Name: "즐겨찾기 넣기: 모양 틀림", As: "admin", Method: "PUT", Path: favorites, Body: `{"model":"no-slash"}`},
		Step{Name: "즐겨찾기 넣기: 201자", As: "admin", Method: "PUT", Path: favorites, Body: `{"model":"a/` + strings.Repeat("x", 199) + `"}`},
		Step{Name: "즐겨찾기 넣기: model 없음", As: "admin", Method: "PUT", Path: favorites, Body: `{}`},
		Step{Name: "즐겨찾기 넣기: 팀원", As: "bob", Method: "PUT", Path: favorites, Body: `{"model":"openai/gpt-oss-20b"}`},
		Step{Name: "즐겨찾기 빼기: 팀원", As: "bob", Method: "DELETE", Path: favorites, Body: `{"model":"openai/gpt-oss-20b"}`},
		Step{Name: "즐겨찾기: 남의 클러스터", As: "carol", Method: "GET", Path: favorites},
		Step{Name: "즐겨찾기 빼기: 없는 모델", As: "admin", Method: "DELETE", Path: favorites, Body: `{"model":"openai/none"}`},
		Step{Name: "즐겨찾기 (팀원)", As: "bob", Method: "GET", Path: favorites},
		Step{Name: "모델 후보: 갱신 전", As: "bob", Method: "GET", Path: "/gpu/model-candidates"},
		Step{Name: "모델 후보: 로그인 안 함", Method: "GET", Path: "/gpu/model-candidates"},
		Step{Name: "모델 후보 갱신: 관리자 아님", As: "bob", Method: "POST", Path: "/gpu/model-candidates/refresh"},
		Step{Name: "모델 후보 갱신", As: "admin", Method: "POST", Path: "/gpu/model-candidates/refresh"},
		Step{Name: "모델 후보 갱신: 방금 함", As: "admin", Method: "POST", Path: "/gpu/model-candidates/refresh"},
		Step{Name: "모델 후보", As: "bob", Method: "GET", Path: "/gpu/model-candidates"},
		Step{Name: "저장된 후보 행", Inspect: dbRows(`select model_id, params_b, size_gb, weight_gb, architecture, license, license_note, vllm_support,
			gated, fits_gpus::text, likes, registered_on::text, display_order, previous_collected_at is null from tbl_model_candidate order by display_order`)},
		Step{Name: "즐겨찾기 빼기", As: "admin", Method: "DELETE", Path: favorites, Body: `{"model":"Qwen/Qwen3-32B"}`},
	)
	add(
		Step{Name: "EKS 후보: 다른 계정", As: "admin", Method: "POST", Path: "/clusters/aws/candidates", Body: `{"connectionId":"{{awsConn}}","accountId":"210987654321"}`},
		Step{Name: "AWS 연결 해제", As: "admin", Method: "DELETE", Path: conn("")},
		Step{Name: "해제 뒤 EKS 쓰기 호출", Inspect: awsCalls, Want: []string{"DeleteAccessEntry prod"}},
		Step{Name: "AWS 연결 목록: 해제됨", As: "admin", Method: "GET", Path: "/clusters/aws/connections?teamId={{team}}"},
		Step{Name: "AWS 연결: 해제한 뒤 새 연결", As: "admin", Method: "POST", Path: "/clusters/aws/connections", Body: `{"teamId":"{{team}}"}`, Save: map[string]string{"awsExt2": "externalId"}},
		Step{Name: "맡으려 한 역할 수 (가짜 STS)", Inspect: func(t *Target) any { return len(t.AWS.TakeAssumed()) > 0 }},
	)

	// GitOps
	add(
		Step{Name: "GitHub App 상태 없음", As: "bob", Method: "GET", Path: "/teams/{{team}}/github-app"},
		Step{Name: "팀원은 설치 시작 못 함", As: "bob", Method: "POST", Path: "/teams/{{team}}/github-app/installations"},
		Step{Name: "설치 시작", As: "admin", Method: "POST", Path: "/teams/{{team}}/github-app/installations", Save: map[string]string{"installUrl": "installUrl"}},
		Step{Name: "가짜 GitHub 에 설치 만들기", Hook: func(_ context.Context, t *Target) error {
			t.GitHub.Install(7, time.Time{}, "Acme/Manifests", "acme/apps")
			t.Vars["state"] = t.Vars["installUrl"][strings.Index(t.Vars["installUrl"], "state=")+6:]
			return nil
		}},
		Step{Name: "state 없이 설치 콜백", Method: "GET", Path: "/github-app/setup?installation_id=7&setup_action=install"},
		Step{Name: "설치 콜백", Method: "GET", Path: "/github-app/setup?installation_id=7&setup_action=install&state={{state}}"},
		Step{Name: "같은 state 다시", Method: "GET", Path: "/github-app/setup?installation_id=7&setup_action=install&state={{state}}"},
		Step{Name: "state 없는 설정 변경", Method: "GET", Path: "/github-app/setup?installation_id=7&setup_action=update"},
		Step{Name: "GitHub App 상태", As: "bob", Method: "GET", Path: "/teams/{{team}}/github-app"},
		Step{Name: "다시 읽기", As: "admin", Method: "POST", Path: "/teams/{{team}}/github-app/refresh"},
		Step{Name: "레포 잇기", As: "admin", Method: "POST", Path: "/clusters/{{cluster}}/manifest-repos", Body: `{"url":"git@github.com:Acme/Manifests.git"}`, Save: map[string]string{"repo": "id"}},
		Step{Name: "모양만 다른 같은 레포", As: "admin", Method: "POST", Path: "/clusters/{{cluster}}/manifest-repos", Body: `{"url":"https://github.com/acme/manifests"}`},
		Step{Name: "레포 주소 공백", As: "admin", Method: "POST", Path: "/clusters/{{cluster}}/manifest-repos", Body: `{"url":" "}`},
		Step{Name: "GitHub 아님", As: "admin", Method: "POST", Path: "/clusters/{{cluster}}/manifest-repos", Body: `{"url":"https://gitlab.com/a/b"}`},
		Step{Name: "앱 없는 레포", As: "admin", Method: "POST", Path: "/clusters/{{cluster}}/manifest-repos", Body: `{"url":"acme/elsewhere"}`},
		Step{Name: "팀원은 못 이음", As: "bob", Method: "POST", Path: "/clusters/{{cluster}}/manifest-repos", Body: `{"url":"acme/apps"}`},
		Step{Name: "레포 목록", As: "bob", Method: "GET", Path: "/clusters/{{cluster}}/manifest-repos"},
		Step{Name: "에이전트 레포 목록", As: "agent", Method: "GET", Path: "/internal/clusters/{{cluster}}/manifest-repos"},
		Step{Name: "에이전트 레포 토큰", As: "agent", Method: "POST", Path: "/internal/clusters/{{cluster}}/manifest-repos/token", Body: `{"repository":"https://github.com/Acme/Manifests.git"}`},
		Step{Name: "이어지지 않은 레포 토큰", As: "agent", Method: "POST", Path: "/internal/clusters/{{cluster}}/manifest-repos/token", Body: `{"repository":"acme/apps"}`},
		Step{Name: "레포 끊기", As: "admin", Method: "DELETE", Path: "/clusters/{{cluster}}/manifest-repos/{{repo}}"},
	)

	// OIDC 발급자
	add(
		Step{Name: "OIDC discovery", Method: "GET", Path: "/oidc/{{team}}/.well-known/openid-configuration"},
		Step{Name: "OIDC 없는 팀", Method: "GET", Path: "/oidc/01900000-0000-7000-8000-000000000999/.well-known/openid-configuration"},
	)

	// 지우기
	add(
		Step{Name: "공유 대화는 팀원이 못 지움", As: "bob", Method: "DELETE", Path: "/conversations/{{shared}}"},
		Step{Name: "대화 지우기", As: "bob", Method: "DELETE", Path: "/conversations/{{conv}}"},
		Step{Name: "대화가 남은 클러스터 지우기 409", As: "admin", Method: "DELETE", Path: "/clusters/{{cluster}}"},
		Step{Name: "대화와 함께 지우기", As: "admin", Method: "DELETE", Path: "/clusters/{{cluster}}?deleteConversations=true"},
		Step{Name: "팀원 내보내기", As: "admin", Method: "DELETE", Path: "/teams/{{team}}/members/" + BobID},
		Step{Name: "팀 지우기", As: "admin", Method: "DELETE", Path: "/teams/{{team}}"},
		Step{Name: "지운 팀", As: "admin", Method: "GET", Path: "/teams/{{team}}/members"},
	)
	// 이메일 계정 (메일을 실제로 보내는 경우는 빼고: 두 서버 모두 SES 자격 증명이 없다)
	add(
		Step{Name: "가입한 이메일 인증 코드 409", Method: "POST", Path: "/users/verification-code", Body: `{"email":" ADMIN@example.com "}`},
		Step{Name: "인증 코드 이메일 모양 아님", Method: "POST", Path: "/users/verification-code", Body: `{"email":"not-an-email"}`},
		Step{Name: "가입: 틀린 인증 코드", Method: "POST", Path: "/users", Body: `{"name":"새사람","email":"new@example.com","password":"pa55word!","verificationCode":"000000"}`},
		Step{Name: "가입: 비밀번호 공백", Method: "POST", Path: "/users", Body: `{"name":"새사람","email":"new@example.com","password":"has space1","verificationCode":"123456"}`},
		Step{Name: "가입: 비밀번호 짧음", Method: "POST", Path: "/users", Body: `{"name":"새사람","email":"new@example.com","password":"short1!","verificationCode":"123456"}`},
		Step{Name: "가입: 코드 5자리", Method: "POST", Path: "/users", Body: `{"name":"새사람","email":"new@example.com","password":"pa55word!","verificationCode":"12345"}`},
		Step{Name: "로그인: 없는 이메일", Method: "POST", Path: "/auth/login", Body: `{"email":"nobody@example.com","password":"pa55word!"}`},
		Step{Name: "로그인: 비밀번호 없는 회원", Method: "POST", Path: "/auth/login", Body: `{"email":"admin@example.com","password":"pa55word!"}`},
		Step{Name: "재설정 코드: 없는 이메일 204", Method: "POST", Path: "/auth/password-reset/code", Body: `{"email":"nobody@example.com"}`},
		Step{Name: "재설정: 틀린 코드", Method: "POST", Path: "/auth/password-reset", Body: `{"email":"admin@example.com","verificationCode":"000000","newPassword":"reset123!"}`},
		Step{Name: "비밀번호 바꾸기: 비밀번호 없는 회원", As: "bob", Method: "PUT", Path: "/users/me/password", Body: `{"currentPassword":"x","newPassword":"newpa55!"}`},
		Step{Name: "이름 바꾸기", As: "bob", Method: "PUT", Path: "/users/me", Body: `{"name":"밥"}`},
		Step{Name: "이름 바꾸기: 51자", As: "bob", Method: "PUT", Path: "/users/me", Body: `{"name":"` + strings.Repeat("가", 51) + `"}`},
		// 두 DB 에 같은 bcrypt 해시(비밀번호 pa55word!)를 넣고 로그인·비밀번호 바꾸기를 본다
		Step{Name: "carol 비밀번호 넣기", Hook: sql(`update tbl_user set password = '$2a$10$eP26QWbR0KfaeS6QJ2j7uOGyw9IHm/EFVdSkiKm9cB79ujPFy3P/q' where id = '` + CarolID + `'`)},
		Step{Name: "로그인 (이메일)", Method: "POST", Path: "/auth/login", Body: `{"email":" Carol@example.com","password":"pa55word!"}`},
		Step{Name: "로그인: 틀린 비밀번호", Method: "POST", Path: "/auth/login", Body: `{"email":"carol@example.com","password":"wrong-pass"}`},
		Step{Name: "비밀번호 바꾸기: 현재 틀림", As: "carol", Method: "PUT", Path: "/users/me/password", Body: `{"currentPassword":"wrong","newPassword":"newpa55!"}`},
		Step{Name: "비밀번호 바꾸기: 같음", As: "carol", Method: "PUT", Path: "/users/me/password", Body: `{"currentPassword":"pa55word!","newPassword":"pa55word!"}`},
		Step{Name: "비밀번호 바꾸기", As: "carol", Method: "PUT", Path: "/users/me/password", Body: `{"currentPassword":"pa55word!","newPassword":"newpa55!"}`},
		Step{Name: "새 비밀번호로 로그인", Method: "POST", Path: "/auth/login", Body: `{"email":"carol@example.com","password":"newpa55!"}`},
	)

	// GitHub 연결·앱 넘겨주기 (GitHub·Google 을 실제로 부르는 경우는 뺀다)
	add(
		Step{Name: "GitHub 연결: codeVerifier 없음", As: "bob", Method: "POST", Path: "/auth/oauth/github/link", Body: `{"code":"c","redirectUri":"x"}`},
		Step{Name: "GitHub 연결 끊기 (없어도 204)", As: "bob", Method: "DELETE", Path: "/auth/oauth/github/link"},
		Step{Name: "GitHub 연결 끊기: 로그인 안 함", Method: "DELETE", Path: "/auth/oauth/github/link"},
		Step{Name: "소셜 로그인: 모르는 제공자", Method: "POST", Path: "/auth/oauth/kakao", Body: `{"code":"c","redirectUri":"x"}`},
		Step{Name: "넘겨주기 코드: 검증값 빔", As: "bob", Method: "POST", Path: "/auth/handoff", Body: `{"codeChallenge":" "}`},
		Step{Name: "넘겨주기 코드: 로그인 안 함", Method: "POST", Path: "/auth/handoff", Body: `{"codeChallenge":"x"}`},
		Step{Name: "넘겨주기 코드", As: "bob", Method: "POST", Path: "/auth/handoff",
			Body: `{"codeChallenge":"` + handoffChallenge + `"}`, Save: map[string]string{"handoff": "code"}},
		Step{Name: "넘겨받기: 틀린 검증값", Method: "POST", Path: "/auth/exchange", Body: `{"code":"{{handoff}}","codeVerifier":"wrong"}`},
		Step{Name: "넘겨받기: 이미 꺼낸 코드", Method: "POST", Path: "/auth/exchange", Body: `{"code":"{{handoff}}","codeVerifier":"` + handoffVerifier + `"}`},
		Step{Name: "넘겨주기 코드 다시", As: "bob", Method: "POST", Path: "/auth/handoff",
			Body: `{"codeChallenge":"` + handoffChallenge + `"}`, Save: map[string]string{"handoff2": "code"}},
		Step{Name: "넘겨받기", Method: "POST", Path: "/auth/exchange", Body: `{"code":"{{handoff2}}","codeVerifier":"` + handoffVerifier + `"}`},
		Step{Name: "넘겨받기: 필드 빔", Method: "POST", Path: "/auth/exchange", Body: `{"code":"","codeVerifier":"v"}`},
	)

	// Kukie LLM 설정 (Redis llm:model). 보고서가 이 값을 읽으므로 마지막에 두고 되돌려 끝낸다
	add(
		Step{Name: "LLM 설정 보기", As: "agent", Method: "GET", Path: "/internal/llm-model"},
		Step{Name: "LLM 설정 http 거절", As: "agent", Method: "PUT", Path: "/internal/llm-model", Body: `{"provider":"OSS","baseUrl":"http://pod/v1","model":"qwen"}`},
		Step{Name: "LLM 설정 모르는 provider", As: "agent", Method: "PUT", Path: "/internal/llm-model", Body: `{"provider":"GEMINI"}`},
		Step{Name: "LLM 설정 바꾸기 (OSS)", As: "agent", Method: "PUT", Path: "/internal/llm-model", Body: `{"provider":"OSS","baseUrl":" https://pod-8000.proxy.runpod.net/v1 ","model":"qwen"}`},
		Step{Name: "LLM 설정 바꾸기 (OPENAI)", As: "agent", Method: "PUT", Path: "/internal/llm-model", Body: `{"provider":"OPENAI"}`},
		Step{Name: "LLM 설정 되돌리기", As: "agent", Method: "DELETE", Path: "/internal/llm-model"},
		Step{Name: "LLM 설정 토큰 없음", Method: "GET", Path: "/internal/llm-model"},
	)

	// 호스팅 (hosting.go)
	add(HostingScenario()...)
	add(HostingDeployScenario()...)

	// 서빙 (serving.go). carol 이 탈퇴하기 전에 둔다
	add(ServingScenario()...)

	// 탈퇴. 뒤 단계(진짜 Prometheus)는 admin 만 쓰므로 carol 을 탈퇴시킨다
	add(
		Step{Name: "탈퇴: 로그인 안 함", Method: "DELETE", Path: "/users/me"},
		Step{Name: "탈퇴: 다른 팀원이 있는 팀의 유일한 관리자", As: "admin", Method: "DELETE", Path: "/users/me"},
		Step{Name: "탈퇴 (혼자인 팀은 같이 지운다)", As: "carol", Method: "DELETE", Path: "/users/me"},
		Step{Name: "탈퇴한 회원 행", Inspect: dbRow(`select name, email = 'deleted+' || id || '@deleted.invalid', password is null,
			avatar_url is null, github_id is null, deleted_at is not null, (select count(*) from tbl_team where name = 'Other')
			from tbl_user where id = '` + CarolID + `'`),
			Want: []any{"탈퇴한 사용자", true, true, true, true, true, int64(0)}},
		Step{Name: "탈퇴한 회원 /users/me", As: "carol", Method: "GET", Path: "/users/me"},
	)
	add(HostingWithdrawalSteps()...)
	return s
}

// waitReady 는 보고서가 READY 가 될 때까지 (최대 60초) 기다린다.
func waitReady(variable, as string) func(context.Context, *Target) error {
	return func(ctx context.Context, t *Target) error {
		deadline := time.Now().Add(60 * time.Second)
		for time.Now().Before(deadline) {
			res, err := t.Do(ctx, Step{As: as, Method: "GET", Path: "/reports/{{" + variable + "}}"})
			if err != nil {
				return err
			}
			if body, ok := res.Body.(map[string]any); ok && body["status"] == "READY" {
				return nil
			}
			time.Sleep(500 * time.Millisecond)
		}
		return fmt.Errorf("%s 보고서가 60초 안에 READY 가 되지 않았습니다", variable)
	}
}

// LLMAnswer 는 가짜 오픈소스 모델이 늘 주는 답이다. 없는 대화 번호(9)는 두 서버 모두 버려야 한다.
const LLMAnswer = `{"summary": "비교용 요약. 변경과 조사를 묶음.", "tasks": [` +
	`{"title": "비교용 작업", "summary": "턴 1과 2를 묶음.", "turns": [{"conversation": 1, "seq": 1}, {"conversation": 1, "seq": 2}, {"conversation": 9, "seq": 1}], "followUps": ["비교용 후속 일", " "]},` +
	`{"title": " ", "summary": "제목 없는 작업은 버림", "turns": [], "followUps": []}]}`

// llmRequests 는 앞 단계 뒤로 가짜 모델이 받은 요청들이다. 서버마다 보고서 하나에 한 번씩 물어야 한다.
func llmRequests(t *Target) any { return t.LLM.Take() }

// 가짜 OCI 에 둔 OKE (cmd/compare 가 두 서버의 가짜에 똑같이 넣는다). 등록 요청은 OCID 모양을 보므로 끝이 20자 이상이다
const (
	compareOKEID      = "ocid1.cluster.oc1.ap-chuncheon-1.aaaaaaaacompareaaaaaaaaaaa"
	compareCreatingID = "ocid1.cluster.oc1.ap-chuncheon-1.aaaaaaaacreatingaaaaaaaaaa"
)

// SetUpFakeOCI 는 비교 잡의 가짜 OCI 에 컴파트먼트·OKE 를 둔다. insertOKE 의 연결(범위 ocid1.compartment.oc1..compare)이 이것을 본다.
func SetUpFakeOCI(f *testsupport.FakeOCIDomain, kubeServer, kubeCA string) {
	f.SetKubernetes(kubeServer, kubeCA)
	f.AddCompartment("ocid1.compartment.oc1..compare", "compare", "")
	f.AddCompartment("ocid1.compartment.oc1..comparechild", "compare-child", "ocid1.compartment.oc1..compare")
	f.SetSearch("ap-chuncheon-1", "ocid1.compartment.oc1..compare")
	for _, c := range []testsupport.FakeOKECluster{
		{ID: "ocid1.cluster.oc1.ap-chuncheon-1.compare", Name: "compare-oke", Public: true},
		{ID: compareOKEID, Name: "compare-oke-2", Public: true},
		{ID: compareCreatingID, Name: "compare-new", State: "CREATING"},
		{ID: "ocid1.cluster.oc1.ap-chuncheon-1.aaaaaaaaprivateaaaaaaaaaaa", Name: "compare-private", Compartment: "ocid1.compartment.oc1..comparechild"},
	} {
		c.Region = "ap-chuncheon-1"
		if c.Compartment == "" {
			c.Compartment = "ocid1.compartment.oc1..compare"
		}
		f.AddCluster(c)
	}
}

// maskOCIResourceName 은 팀 id 로 만든 고객 테넌시 이름(kukie-<끝 12자리>)을 두 서버에서 같은 글자로 바꾼다.
func maskOCIResourceName(_ context.Context, t *Target) error {
	team, err := uuid.Parse(t.Vars["team"])
	if err != nil {
		return err
	}
	hex := strings.ReplaceAll(team.String(), "-", "")
	t.Replace["kukie-"+hex[len(hex)-12:]] = "kukie-<team>"
	return nil
}

// awsCalls 는 가짜 EKS 가 받은 쓰기 호출(access entry 만들기·정책 붙이기·지우기)이다.
func awsCalls(t *Target) any { return t.AWS.TakeCalls() }

// insertOKE 는 이 서버의 DB 에 Oracle 계정 연결과 OKE 클러스터를 바로 넣는다 (OKE 등록 흐름은 아직 옮기지 않았다).
// 클러스터의 API 서버·CA 는 앞에서 등록한 Prometheus 클러스터의 것(가짜 Kubernetes API)을 쓴다. 팀·주소·namespace 는 하나만이라 namespace 를 바꾼다.
func insertOKE(ctx context.Context, t *Target) error {
	secret, err := t.Cipher.Encrypt(map[string]string{"clientSecret": "compare-oci-secret"})
	if err != nil {
		return err
	}
	credential, err := t.Cipher.Encrypt(map[string]string{"type": "oke", "tenancyId": "ocid1.tenancy.oc1..compare", "region": "ap-chuncheon-1",
		"clusterId": "ocid1.cluster.oc1.ap-chuncheon-1.compare"})
	if err != nil {
		return err
	}
	team, prom := t.Vars["team"], t.Vars["prom"]
	if _, err := t.DB.Exec(ctx, `insert into tbl_oci_connection (id, team_id, created_by, tenancy_id, home_region, regions, domain_url, compartment_id,
		service_user_id, client_id, client_secret, trust_id, connected_at, created_at, updated_at)
		values (gen_random_uuid(), $1, $2, 'ocid1.tenancy.oc1..compare', 'ap-chuncheon-1', 'ap-chuncheon-1', $3, 'ocid1.compartment.oc1..compare',
		'ocid1.user.oc1..compare', 'compare-client', $4, 'ocid1.trust.oc1..compare', now(), now(), now())`, team, AdminID, t.OCI.URL, secret); err != nil {
		return err
	}
	id := uuid.Must(uuid.NewV7())
	if _, err := t.DB.Exec(ctx, `insert into tbl_cluster (id, team_id, registered_by, name, provider, api_server, ca_data, insecure, credential,
		context_name, default_namespace, fingerprint, status, created_at, updated_at)
		select $1, team_id, registered_by, 'oke', 'OKE', api_server, ca_data, false, $2, 'oke', 'oke-web', 'oke-compare', status, now(), now()
		from tbl_cluster where id = $3`, id, credential, prom); err != nil {
		return err
	}
	t.Vars["oke"] = id.String()
	return nil
}

// realKubeconfig 는 CI 가 kind 에 띄운 진짜 클러스터를 ServiceAccount 토큰으로 읽는 kubeconfig 다.
const realKubeconfig = `apiVersion: v1\nkind: Config\nclusters:\n- name: kind\n  cluster:\n    server: {{realServer}}\n    certificate-authority-data: {{realCA}}\ncontexts:\n- name: kind\n  context:\n    cluster: kind\n    user: u\n    namespace: default\ncurrent-context: kind\nusers:\n- name: u\n  user:\n    token: {{realToken}}\n`

// WithRealPrometheus 는 진짜 클러스터 단계들을 가짜 클러스터 단계 바로 뒤에 넣는다.
// 시나리오 끝에서는 앞 단계들 때문에 admin 이 그 팀에 클러스터를 등록하지 못하므로(403), 등록이 되는 자리에 넣는다.
func WithRealPrometheus(steps []Step) []Step {
	for i, s := range steps {
		if s.Name == "OCI 토큰 교환 횟수" {
			out := append(append(append([]Step{}, steps[:i+1]...), RealPrometheus()...), steps[i+1:]...)
			return out
		}
	}
	return append(steps, RealPrometheus()...)
}

// RealPrometheus 는 진짜 kube-prometheus-stack 을 읽는 단계들이다 (CI 의 kind 클러스터가 있을 때만 붙인다).
// 지표 값은 두 서버가 읽은 몇 초 사이에도 바뀌므로 숫자는 # 로 바꿔 모양만 비교하고, 지표 표가 실렸는지는 Want 로 따로 본다.
func RealPrometheus() []Step {
	return []Step{
		{Name: "진짜 클러스터 등록 (kind + kube-prometheus-stack)", As: "admin", Method: "POST", Path: "/clusters",
			Body: `{"teamId":"{{team}}","name":"kind","kubeconfig":"` + realKubeconfig + `"}`, Save: map[string]string{"real": "id"}},
		{Name: "진짜 지표 주간 보고서 만들기", As: "admin", Method: "POST", Path: "/clusters/{{real}}/weekly-reports?tz=Asia/Seoul", Save: map[string]string{"realWeekly": "id"}},
		{Name: "진짜 지표 주간 보고서 기다리기", Hook: waitReady("realWeekly", "admin")},
		{Name: "진짜 지표 주간 보고서 (본문, 숫자 빼고)", As: "admin", Method: "GET", Path: "/reports/{{realWeekly}}", Digits: true},
		{Name: "진짜 Prometheus 지표가 실렸나", Inspect: realMetricsShape, Want: map[string]any{
			"표": true, "노드": true, "읽지 못함": false, "Prometheus 없음": false,
		}},
	}
}

// realMetricsShape 는 진짜 지표 보고서 본문에 무엇이 실렸는지다.
func realMetricsShape(t *Target) any {
	res, err := t.Do(context.Background(), Step{As: "admin", Method: "GET", Path: "/reports/{{realWeekly}}"})
	if err != nil {
		return map[string]any{"오류": err.Error()}
	}
	body, _ := res.Body.(map[string]any)
	content, _ := body["content"].(string)
	return map[string]any{
		// CPU·메모리 줄은 클러스터가 뜬 지 5분 단위 계산에 모자라면 빠진다(그때는 두 서버 모두 빠지고, 본문 비교가 본다)
		"표": strings.Contains(content, "| 항목 | 기간 중 값 |"), "노드": strings.Contains(content, "| 노드 | "),
		"읽지 못함": strings.Contains(content, "Prometheus 를 읽지 못함"), "Prometheus 없음": strings.Contains(content, "Prometheus 를 찾지 못해"),
	}
}

// handoffVerifier 와 그 S256 challenge (base64url(sha256(verifier))).
const (
	handoffVerifier  = "compare-desktop-app-verifier-0123456789abcdef"
	handoffChallenge = "5p9Tbd60yOCDXSHXscOpvEMmtcOptZxaXO_ayp8FTpY"
)

// dbRow 는 그 서버 DB 에서 한 줄을 읽어 칸 값 목록으로 준다 (Inspect 용).
func dbRow(query string) func(t *Target) any {
	return func(t *Target) any {
		rows, err := t.DB.Query(context.Background(), query)
		if err != nil {
			return err.Error()
		}
		defer rows.Close()
		if !rows.Next() {
			return "행 없음"
		}
		v, err := rows.Values()
		if err != nil {
			return err.Error()
		}
		return v
	}
}

// precheckPod 는 이 서버가 띄운 사전 검사 Job 의 Pod 상태를 가짜 Kubernetes 에 둔다.
func precheckPod(status map[string]any) func(context.Context, *Target) error {
	return func(_ context.Context, t *Target) error {
		t.Kube.SetPrecheckPod(t.Vars["precheck"], map[string]any{"metadata": map[string]any{"name": t.Vars["precheck"] + "-pod"}, "status": status})
		return nil
	}
}

// SetUpFakeHuggingFace 는 두 서버가 함께 부르는 가짜 허깅페이스의 목록이다. 회사별 상위·검증 모델·순위 밖 즐겨찾기·규칙에 걸리는 모델을 섞는다.
func SetUpFakeHuggingFace(f *testsupport.FakeHuggingFace) {
	with := func(m testsupport.FakeHFModel, edit func(*testsupport.FakeHFModel)) testsupport.FakeHFModel {
		edit(&m)
		return m
	}
	num := func(v float64) *float64 { return &v }
	text := func(v string) *string { return &v }
	f.Do(func(f *testsupport.FakeHuggingFace) {
		f.Popular = []testsupport.FakeHFModel{
			with(testsupport.HFModel("Qwen/q-1"), func(m *testsupport.FakeHFModel) { m.Downloads, m.WeightGB, m.UsedStorageGB = 99, num(30), num(31.24) }),
			with(testsupport.HFModel("Qwen/q-2"), func(m *testsupport.FakeHFModel) { m.Downloads, m.WeightGB = 98, num(50) }),
			with(testsupport.HFModel("Qwen/q-3"), func(m *testsupport.FakeHFModel) { m.Downloads = 97 }),
			with(testsupport.HFModel("Qwen/q-4"), func(m *testsupport.FakeHFModel) { m.Downloads = 96 }),
			with(testsupport.HFModel("Qwen/Qwen3-8B"), func(m *testsupport.FakeHFModel) { m.ParamsB = num(8.2) }),
			with(testsupport.HFModel("Qwen/Qwen3-32B-GGUF"), func(m *testsupport.FakeHFModel) {}),
			with(testsupport.HFModel("KRAFTON/Raon-1-mini-preview"), func(m *testsupport.FakeHFModel) {
				m.ParamsB, m.Architecture, m.Gated, m.Downloads = num(28.8), text("Raon1MiniForCausalLM"), "auto", 10
			}),
			with(testsupport.HFModel("google/g-30B-base"), func(m *testsupport.FakeHFModel) { m.ParamsB = num(30) }),
			with(testsupport.HFModel("upstage/solar"), func(m *testsupport.FakeHFModel) { m.Downloads, m.License = 50, text("other") }),
			with(testsupport.HFModel("LGAI-EXAONE/EXAONE-4.0-32B"), func(m *testsupport.FakeHFModel) { m.License = text("exaone") }),
			with(testsupport.HFModel("meta-llama/Llama-3.3-70B"), func(m *testsupport.FakeHFModel) {
				m.ParamsB, m.License, m.Gated, m.WeightGB, m.Downloads = num(70.6), text("llama3.3"), "manual", num(141.1), 300
			}),
			with(testsupport.HFModel("nvidia/new-arch"), func(m *testsupport.FakeHFModel) { m.Architecture = text("Glm5NextForConditionalGeneration") }),
			with(testsupport.GptOss20b(), func(m *testsupport.FakeHFModel) { m.Downloads = 800 }),
		}
		f.Models["openai/gpt-oss-120b"] = testsupport.GptOss120b()
		f.Models["Qwen/Qwen3-32B"] = with(testsupport.HFModel("Qwen/Qwen3-32B"), func(m *testsupport.FakeHFModel) {
			m.ParamsB, m.UsedStorageGB, m.WeightGB, m.License = num(32.8), num(66), num(66), text("apache-2.0")
		})
	})
}

// dbRows 는 쿼리의 모든 행을 글자로 준다 (두 DB 를 비교한다).
func dbRows(query string) func(t *Target) any {
	return func(t *Target) any {
		rows, err := t.DB.Query(context.Background(), query)
		if err != nil {
			return err.Error()
		}
		defer rows.Close()
		out := []any{}
		for rows.Next() {
			values, err := rows.Values()
			if err != nil {
				return err.Error()
			}
			row := []any{}
			for _, v := range values {
				row = append(row, fmt.Sprint(v))
			}
			out = append(out, row)
		}
		return out
	}
}

// servedWrites 는 이 서버의 가짜 Kubernetes 가 받은 ServedModel 쓰기다 (본문은 JSON 으로 풀어 칸 순서와 상관없이 비교한다).
func servedWrites(t *Target) any {
	out := []any{}
	for _, w := range t.Kube.TakeServedModelWrites() {
		verb, rest, _ := strings.Cut(w, " ")
		if i := strings.Index(rest, "{"); i >= 0 {
			var body any
			_ = json.Unmarshal([]byte(rest[i:]), &body)
			out = append(out, []any{verb, strings.TrimSpace(rest[:i]), body})
		} else {
			out = append(out, []any{verb, rest})
		}
	}
	return out
}

// compareChat 은 가짜 모델의 답이다: 끝난 이유가 붙은 답 한 조각, 사용량, [DONE]. 조각이 하나라 tokensPerSecond 는 null 이다.
func compareChat(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	for _, data := range []string{
		`{"choices":[{"delta":{"content":"안녕하세요 <b>&</b>"},"finish_reason":"stop"}]}`,
		`{"choices":[],"usage":{"prompt_tokens":12,"completion_tokens":5,"total_tokens":17}}`,
		"[DONE]",
	} {
		_, _ = io.WriteString(w, "data: "+data+"\n\n")
	}
}
