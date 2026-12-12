package compare

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"time"
)

// GatewayToken 은 두 서버에 똑같이 준 서빙 게이트웨이 토큰이다 (KUKIE_GATEWAY_INTERNAL_TOKEN, 에이전트 토큰과 다르다).
var GatewayToken = "compare-gateway-token"

// ServingAllowedHosts 는 두 서버의 SERVING_RELAY_ALLOWEDHOSTS 다. 1.1.1.1 은 주소 검사만 하고 붙지 않는다
// (중계를 시험할 때는 DB 에 허용하지 않은 호스트를 넣어 둘 다 붙기 전에 502 가 된다).
const ServingAllowedHosts = "1.1.1.1"

// ServingScenario 는 서빙이다: 카운터 주소, 커넥터 자격과 게이트웨이 내부 API, 초대·키, OpenAI 모양 입구(붙기 전까지), 사용량.
// carol 은 팀 밖 사람이라 초대받은 사람으로 쓴다. 마지막에 carol 이 탈퇴하면 ACTIVE 권한이 거둬진다.
func ServingScenario() []Step {
	c := func(path string) string { return "/clusters/{{sv}}/serving" + path }
	return []Step{
		// 앞 시나리오의 팀은 지워졌다. 서빙 팀을 새로 만들고 bob 을 팀원으로 둔다
		{Name: "서빙 팀 만들기", As: "admin", Method: "POST", Path: "/teams", Body: `{"name":"Serving"}`, Save: map[string]string{"svTeam": "id"}},
		{Name: "서빙 팀 초대", As: "admin", Method: "POST", Path: "/teams/{{svTeam}}/invitations", Body: `{"email":"bob@example.com"}`, Save: map[string]string{"svInv": "id"}},
		{Name: "서빙 팀 초대 수락", As: "bob", Method: "POST", Path: "/teams/invitations/{{svInv}}/accept"},
		{Name: "서빙 클러스터 등록", As: "admin", Method: "POST", Path: "/clusters",
			Body: `{"teamId":"{{svTeam}}","name":"serving","namespace":"serving","kubeconfig":"` + kubeconfig + `"}`, Save: map[string]string{"sv": "id"}},
		{Name: "서빙 클러스터 2 등록", As: "admin", Method: "POST", Path: "/clusters",
			Body: `{"teamId":"{{svTeam}}","name":"serving-2","namespace":"serving-2","kubeconfig":"` + kubeconfig + `"}`, Save: map[string]string{"sv2": "id"}},
		{Name: "서빙 상태: 설정 전", As: "admin", Method: "GET", Path: c("/info")},
		{Name: "서빙 상태: 로그인 안 함", Method: "GET", Path: c("/info")},
		{Name: "서빙 상태: 팀원은 403", As: "bob", Method: "GET", Path: c("/info")},
		{Name: "서빙 상태: 팀 밖 404", As: "carol", Method: "GET", Path: c("/info")},
		{Name: "서빙 상태: 클러스터 id 가 uuid 아님", As: "admin", Method: "GET", Path: "/clusters/nope/serving/info"},
		{Name: "카운터 주소: 없음 (빈 본문)", As: "admin", Method: "GET", Path: c("/endpoint")},
		{Name: "카운터 주소: 주소 빔", As: "admin", Method: "PUT", Path: c("/endpoint"), Body: `{"baseUrl":" ","serviceToken":"t","models":["m"]}`},
		{Name: "카운터 주소: 모델 없음", As: "admin", Method: "PUT", Path: c("/endpoint"), Body: `{"baseUrl":"https://1.1.1.1/v1","serviceToken":"t","models":[]}`},
		{Name: "카운터 주소: 칸 빠짐", As: "admin", Method: "PUT", Path: c("/endpoint"), Body: `{"baseUrl":"https://1.1.1.1/v1","models":["m"]}`},
		{Name: "카운터 주소: 모델 이름 틀림", As: "admin", Method: "PUT", Path: c("/endpoint"), Body: `{"baseUrl":"https://1.1.1.1/v1","serviceToken":"t","models":["-m"]}`},
		{Name: "카운터 주소: 토큰에 공백", As: "admin", Method: "PUT", Path: c("/endpoint"), Body: `{"baseUrl":"https://1.1.1.1/v1","serviceToken":"a b","models":["m"]}`},
		{Name: "카운터 주소: http", As: "admin", Method: "PUT", Path: c("/endpoint"), Body: `{"baseUrl":"http://1.1.1.1/v1","serviceToken":"t","models":["m"]}`},
		{Name: "카운터 주소: 다른 경로", As: "admin", Method: "PUT", Path: c("/endpoint"), Body: `{"baseUrl":"https://1.1.1.1/api","serviceToken":"t","models":["m"]}`},
		{Name: "카운터 주소: 포트", As: "admin", Method: "PUT", Path: c("/endpoint"), Body: `{"baseUrl":"https://1.1.1.1:8443/v1","serviceToken":"t","models":["m"]}`},
		{Name: "카운터 주소: 쿼리", As: "admin", Method: "PUT", Path: c("/endpoint"), Body: `{"baseUrl":"https://1.1.1.1/v1?","serviceToken":"t","models":["m"]}`},
		{Name: "카운터 주소: 허용하지 않은 호스트", As: "admin", Method: "PUT", Path: c("/endpoint"), Body: `{"baseUrl":"https://counter.compare.invalid/v1","serviceToken":"t","models":["m"]}`},
		{Name: "카운터 주소: 팀원은 403", As: "bob", Method: "PUT", Path: c("/endpoint"), Body: `{"baseUrl":"https://1.1.1.1/v1","serviceToken":"t","models":["m"]}`},
		{Name: "카운터 주소 저장", As: "admin", Method: "PUT", Path: c("/endpoint"), Body: `{"baseUrl":"https://1.1.1.1/","serviceToken":"secret-1","models":["org/m1","org/m1","org/m2"]}`},
		{Name: "카운터 주소 보기", As: "admin", Method: "GET", Path: c("/endpoint")},
		{Name: "서빙 상태: 카운터", As: "admin", Method: "GET", Path: c("/info")},
		{Name: "카운터 주소 지우기", As: "admin", Method: "DELETE", Path: c("/endpoint")},
		{Name: "카운터 주소 지우기 (없어도 204)", As: "admin", Method: "DELETE", Path: c("/endpoint")},

		// 커넥터 자격과 게이트웨이
		{Name: "커넥터 자격: 모델 없음", As: "admin", Method: "POST", Path: c("/connector-credential"), Body: `{"models":[]}`},
		{Name: "커넥터 자격: 모델 이름 틀림", As: "admin", Method: "POST", Path: c("/connector-credential"), Body: `{"models":["ok",null]}`},
		{Name: "커넥터 자격", As: "admin", Method: "POST", Path: c("/connector-credential"), Body: `{"models":["org/m1","org/m1","org/m2"]}`,
			Save: map[string]string{"conn": "token"}},
		{Name: "커넥터 자격 해시", Hook: sha256Var("conn", "connHash")},
		{Name: "게이트웨이: 토큰 없음", Method: "POST", Path: "/internal/serving-gateway/connector-bindings"},
		{Name: "게이트웨이: 에이전트 토큰은 401", As: "agent", Method: "POST", Path: "/internal/serving-gateway/connector-bindings"},
		{Name: "게이트웨이: 커넥터 목록", As: "gateway", Method: "POST", Path: "/internal/serving-gateway/connector-bindings"},
		{Name: "모델 상태 시각", Hook: nowVar("now")},
		{Name: "모델 상태: 해시 틀림", As: "gateway", Method: "POST", Path: "/internal/serving-gateway/model-status",
			Body: `{"statuses":[{"clusterId":"{{sv}}","tokenSha256":"XYZ","connected":true,"checkedAt":"{{now}}","readyModels":[]}]}`},
		{Name: "모델 상태: 빈 항목", As: "gateway", Method: "POST", Path: "/internal/serving-gateway/model-status", Body: `{"statuses":[null]}`},
		{Name: "모델 상태: clusterId 빠짐", As: "gateway", Method: "POST", Path: "/internal/serving-gateway/model-status",
			Body: `{"statuses":[{"tokenSha256":"{{connHash}}","connected":true,"readyModels":[]}]}`},
		{Name: "모델 상태 보고 (새 모델)", As: "gateway", Method: "POST", Path: "/internal/serving-gateway/model-status",
			Body: `{"statuses":[{"clusterId":"{{sv}}","tokenSha256":"{{connHash}}","connected":true,"checkedAt":"{{now}}","readyModels":["org/m1","org/new","org/new"]}]}`},
		{Name: "서빙 상태: 커넥터 연결됨", As: "admin", Method: "GET", Path: c("/info"), Ignore: []string{"modelStatusValidForSeconds"}},
		{Name: "모델 공개 목록", As: "admin", Method: "GET", Path: c("/model-access")},
		{Name: "모델 공개: enabled 없음", As: "admin", Method: "PATCH", Path: c("/model-access"), Body: `{"model":"org/new"}`},
		{Name: "모델 공개: 이름 틀림", As: "admin", Method: "PATCH", Path: c("/model-access"), Body: `{"model":"-x","enabled":true}`},
		{Name: "모델 공개: 등록 안 된 모델", As: "admin", Method: "PATCH", Path: c("/model-access"), Body: `{"model":"org/none","enabled":true}`},
		{Name: "모델 공개: org/m2 끄기", As: "admin", Method: "PATCH", Path: c("/model-access"), Body: `{"model":"org/m2","enabled":false}`},
		{Name: "모델 공개: org/new 켜기", As: "admin", Method: "PATCH", Path: c("/model-access"), Body: `{"model":"org/new","enabled":true}`},
		{Name: "모델 공개 목록 (바뀜)", As: "admin", Method: "GET", Path: c("/model-access")},
		{Name: "자격 갱신: 해시 틀림", As: "gateway", Method: "POST", Path: "/internal/serving-gateway/connector-credential/renew",
			Body: `{"clusterId":"{{sv}}","tokenSha256":"` + fmt.Sprintf("%064d", 0) + `"}`},
		{Name: "자격 갱신: clusterId 없음", As: "gateway", Method: "POST", Path: "/internal/serving-gateway/connector-credential/renew", Body: `{"tokenSha256":"{{connHash}}"}`},
		{Name: "자격 갱신", As: "gateway", Method: "POST", Path: "/internal/serving-gateway/connector-credential/renew",
			Body: `{"clusterId":"{{sv}}","tokenSha256":"{{connHash}}"}`, Save: map[string]string{"conn2": "token"}},
		{Name: "자격 갱신 해시", Hook: sha256Var("conn2", "connHash2")},
		{Name: "자격 갱신: 바로 또 (429)", As: "gateway", Method: "POST", Path: "/internal/serving-gateway/connector-credential/renew",
			Body: `{"clusterId":"{{sv}}","tokenSha256":"{{connHash2}}"}`},
		{Name: "게이트웨이: 커넥터 목록 (직전 자격 포함)", As: "gateway", Method: "POST", Path: "/internal/serving-gateway/connector-bindings"},

		// 초대
		{Name: "초대: 앞뒤 공백 (@Email 에 걸린다)", As: "admin", Method: "POST", Path: c("/invitations"), Body: `{"email":" carol@example.com "}`},
		{Name: "초대: 이메일 아님", As: "admin", Method: "POST", Path: c("/invitations"), Body: `{"email":"carol"}`},
		{Name: "초대: 팀원은 403", As: "bob", Method: "POST", Path: c("/invitations"), Body: `{"email":"carol@example.com"}`},
		{Name: "초대 (대문자는 맞춘다)", As: "admin", Method: "POST", Path: c("/invitations"), Body: `{"email":"Carol@Example.COM"}`, Save: map[string]string{"acc": "id"}},
		{Name: "초대: 이미 초대함", As: "admin", Method: "POST", Path: c("/invitations"), Body: `{"email":"carol@example.com"}`},
		{Name: "초대 bob", As: "admin", Method: "POST", Path: c("/invitations"), Body: `{"email":"bob@example.com"}`, Save: map[string]string{"accBob": "id"}},
		{Name: "내 초대 (carol)", As: "carol", Method: "GET", Path: "/serving/invitations"},
		{Name: "초대 받기: 남의 초대", As: "bob", Method: "POST", Path: "/serving/invitations/{{acc}}/accept"},
		{Name: "초대 받기: 없는 초대", As: "carol", Method: "POST", Path: "/serving/invitations/01900000-0000-7000-8000-00000000ffff/accept"},
		{Name: "초대 받기", As: "carol", Method: "POST", Path: "/serving/invitations/{{acc}}/accept"},
		{Name: "초대 받기: 또 (409)", As: "carol", Method: "POST", Path: "/serving/invitations/{{acc}}/accept"},
		{Name: "초대 거절 (bob)", As: "bob", Method: "POST", Path: "/serving/invitations/{{accBob}}/decline"},
		{Name: "초대 거절: 또 (409)", As: "bob", Method: "POST", Path: "/serving/invitations/{{accBob}}/decline"},
		{Name: "권한 목록", As: "admin", Method: "GET", Path: c("/accesses")},
		{Name: "권한 목록: 둘째 쪽 1개씩", As: "admin", Method: "GET", Path: c("/accesses?page=1&size=1")},
		{Name: "권한 목록: size 0", As: "admin", Method: "GET", Path: c("/accesses?size=0")},
		{Name: "권한 목록: page 글자", As: "admin", Method: "GET", Path: c("/accesses?page=x")},
		{Name: "내 클러스터 (carol)", As: "carol", Method: "GET", Path: "/serving/clusters"},
		{Name: "내 클러스터 (bob, 없음)", As: "bob", Method: "GET", Path: "/serving/clusters"},
		{Name: "내 서빙 상태 (커넥터, 켠 모델만)", As: "carol", Method: "GET", Path: "/serving/accesses/{{acc}}/info", Ignore: []string{"modelStatusValidForSeconds"}},
		{Name: "내 서빙 상태: 거절한 권한", As: "bob", Method: "GET", Path: "/serving/accesses/{{accBob}}/info"},
		{Name: "거두기: 거절한 권한 (409)", As: "admin", Method: "DELETE", Path: c("/accesses/{{accBob}}")},

		// 키
		{Name: "키: 이름 빔", As: "carol", Method: "POST", Path: "/serving/accesses/{{acc}}/keys", Body: `{"name":" "}`},
		{Name: "키: 이름 81자", As: "carol", Method: "POST", Path: "/serving/accesses/{{acc}}/keys", Body: `{"name":"` + fmt.Sprintf("%081d", 0) + `"}`},
		{Name: "키: 기간 0", As: "carol", Method: "POST", Path: "/serving/accesses/{{acc}}/keys", Body: `{"name":"k","expiresInDays":0}`},
		{Name: "키: 남의 권한", As: "bob", Method: "POST", Path: "/serving/accesses/{{acc}}/keys", Body: `{"name":"k"}`},
		{Name: "키 만들기", As: "carol", Method: "POST", Path: "/serving/accesses/{{acc}}/keys", Body: `{"name":"  laptop  ","expiresInDays":30}`,
			Save: map[string]string{"skey": "token", "skeyID": "key.id"}},
		{Name: "키 만들기 2", As: "carol", Method: "POST", Path: "/serving/accesses/{{acc}}/keys", Body: `{"name":"k2"}`, Save: map[string]string{"skey2ID": "key.id"}},
		{Name: "키 만들기 3", As: "carol", Method: "POST", Path: "/serving/accesses/{{acc}}/keys", Body: `{"name":"k3","expiresInDays":null}`},
		{Name: "키 만들기 4", As: "carol", Method: "POST", Path: "/serving/accesses/{{acc}}/keys", Body: `{"name":"k4"}`},
		{Name: "키 만들기 5", As: "carol", Method: "POST", Path: "/serving/accesses/{{acc}}/keys", Body: `{"name":"k5"}`, Save: map[string]string{"skey5ID": "key.id"}},
		{Name: "키 만들기: 6개째 (409)", As: "carol", Method: "POST", Path: "/serving/accesses/{{acc}}/keys", Body: `{"name":"k6"}`},
		{Name: "내 키 목록", As: "carol", Method: "GET", Path: "/serving/accesses/{{acc}}/keys?size=2"},
		{Name: "내 키 지우기", As: "carol", Method: "DELETE", Path: "/serving/accesses/{{acc}}/keys/{{skey5ID}}"},
		{Name: "내 키 지우기: 또 (204)", As: "carol", Method: "DELETE", Path: "/serving/accesses/{{acc}}/keys/{{skey5ID}}"},
		{Name: "내 키 지우기: 없는 키", As: "carol", Method: "DELETE", Path: "/serving/accesses/{{acc}}/keys/01900000-0000-7000-8000-00000000ffff"},
		{Name: "관리자 키 목록", As: "admin", Method: "GET", Path: c("/accesses/{{acc}}/keys")},
		{Name: "관리자 키 지우기", As: "admin", Method: "DELETE", Path: c("/accesses/{{acc}}/keys/{{skey2ID}}")},
		{Name: "관리자 키 목록: 다른 클러스터의 권한", As: "admin", Method: "GET", Path: "/clusters/{{sv2}}/serving/accesses/{{acc}}/keys"},
		{Name: "게이트웨이: 키 목록", As: "gateway", Method: "POST", Path: "/internal/serving-gateway/key-snapshot"},

		// OpenAI 모양 입구. 카운터는 허용하지 않은 호스트라 붙기 전에 실패한다
		{Name: "입구: 키 없음", Method: "GET", Path: "/serving/v1/models"},
		{Name: "입구: 키 모양 아님", As: "bad-token", Method: "GET", Path: "/serving/v1/models"},
		{Name: "입구: 카운터 없음 (503)", As: "key:skey", Method: "GET", Path: "/serving/v1/models"},
		{Name: "카운터 주소 넣기 (허용하지 않은 호스트)", Hook: insertServingEndpoint},
		{Name: "입구: 쿼리", As: "key:skey", Method: "GET", Path: "/serving/v1/models?x=1"},
		{Name: "입구: JSON 아님", As: "key:skey", Method: "POST", Path: "/serving/v1/chat/completions", Body: `{"model":`},
		{Name: "입구: 같은 키 두 번", As: "key:skey", Method: "POST", Path: "/serving/v1/chat/completions", Body: `{"model":"org/m1","model":"org/m1"}`},
		{Name: "입구: stream 이 글자", As: "key:skey", Method: "POST", Path: "/serving/v1/chat/completions", Body: `{"model":"org/m1","stream":"yes"}`},
		{Name: "입구: model 이 숫자", As: "key:skey", Method: "POST", Path: "/serving/v1/chat/completions", Body: `{"model":1}`},
		{Name: "입구: 허용하지 않은 모델", As: "key:skey", Method: "POST", Path: "/serving/v1/chat/completions", Body: `{"model":"org/other"}`},
		{Name: "입구: 모델 목록 (카운터 못 붙음)", As: "key:skey", Method: "GET", Path: "/serving/v1/models"},
		{Name: "입구: 대화 (카운터 못 붙음)", As: "key:skey", Method: "POST", Path: "/serving/v1/chat/completions", Body: `{"model":"org/m1","stream":true,"messages":[]}`},
		{Name: "중계 기록의 걸린 시간 맞추기", Hook: sql(`update tbl_serving_usage set duration_millis = 7 where outcome = 'FAILED'`)},
		{Name: "중계 기록", Inspect: dbRows(`select model, http_status, wire_status, outcome, usage_missing, input_tokens is null, finished_at is not null
			from tbl_serving_usage order by started_at`)},

		// 게이트웨이 사용량
		{Name: "사용량 시각", Hook: nowVar("now")},
		{Name: "사용량: 둘 다 빔", As: "gateway", Method: "POST", Path: "/internal/serving-gateway/usage", Body: `{"records":[]}`},
		{Name: "사용량: 완료인데 500", As: "gateway", Method: "POST", Path: "/internal/serving-gateway/usage",
			Body: `{"records":[{"requestId":"01900000-0000-7000-8000-0000000000e1","keyId":"{{skeyID}}","model":"org/m1","startedAt":"{{now}}","durationMillis":10,"outcome":"COMPLETED","status":500,"tokensKnown":false}]}`},
		{Name: "사용량: 거절 사유 틀림", As: "gateway", Method: "POST", Path: "/internal/serving-gateway/usage",
			Body: `{"records":[],"rejections":[{"id":"01900000-0000-7000-8000-0000000000f1","keyId":"{{skeyID}}","reason":"nope","minute":"{{now}}","count":1}]}`},
		{Name: "사용량 보내기", As: "gateway", Method: "POST", Path: "/internal/serving-gateway/usage",
			Body: `{"records":[
			{"requestId":"01900000-0000-7000-8000-0000000000e1","keyId":"{{skeyID}}","model":"org/m1","startedAt":"{{now}}","durationMillis":1200,"outcome":"COMPLETED","status":200,"tokensKnown":true,"inputTokens":11,"outputTokens":22,"ttfbMillis":300},
			{"requestId":"01900000-0000-7000-8000-0000000000e2","keyId":"{{skeyID}}","model":"org/m1","startedAt":"{{now}}","durationMillis":50,"outcome":"FAILED","status":0,"tokensKnown":false,"ttfbMillis":100},
			{"requestId":"01900000-0000-7000-8000-0000000000e3","keyId":"01900000-0000-7000-8000-00000000ffff","model":"org/m1","startedAt":"{{now}}","durationMillis":1,"outcome":"FAILED","status":502,"tokensKnown":false},
			{"requestId":"01900000-0000-7000-8000-0000000000e4","keyId":"{{skeyID}}","startedAt":"2020-01-01T00:00:00Z","durationMillis":1,"outcome":"FAILED","status":502,"tokensKnown":false}],
			"rejections":[{"id":"01900000-0000-7000-8000-0000000000f1","keyId":"{{skeyID}}","model":"org/m1","reason":"concurrency_limit","minute":"{{now}}","count":3},
			{"id":"01900000-0000-7000-8000-0000000000f2","keyId":"{{skeyID}}","reason":"invalid_request","minute":"{{now}}","count":1}]}`},
		{Name: "사용량 보내기: 같은 id 다시 (건너뜀)", As: "gateway", Method: "POST", Path: "/internal/serving-gateway/usage",
			Body: `{"records":[{"requestId":"01900000-0000-7000-8000-0000000000e1","keyId":"{{skeyID}}","model":"org/m1","startedAt":"{{now}}","durationMillis":1,"outcome":"FAILED","status":502,"tokensKnown":false}]}`},
		{Name: "게이트웨이 기록", Inspect: dbRows(`select id::text, model, duration_millis, http_status, wire_status, outcome, input_tokens, output_tokens, usage_missing, ttfb_millis,
			(extract(epoch from finished_at - started_at) * 1000)::bigint, extract(epoch from deadline_at - started_at)::bigint from tbl_serving_usage where id::text like '01900000-%' order by id`)},
		{Name: "내 사용량", As: "carol", Method: "GET", Path: "/serving/accesses/{{acc}}/usage"},
		{Name: "내 사용량: from 이 to 뒤", As: "carol", Method: "GET", Path: "/serving/accesses/{{acc}}/usage?from=2026-12-10&to=2026-12-01"},
		{Name: "내 사용량: 날짜 모양 틀림", As: "carol", Method: "GET", Path: "/serving/accesses/{{acc}}/usage?from=2026-1-1"},
		{Name: "내 사용량: 90일보다 오래", As: "carol", Method: "GET", Path: "/serving/accesses/{{acc}}/usage?from=2020-01-01"},
		{Name: "내 사용량: 남의 권한", As: "bob", Method: "GET", Path: "/serving/accesses/{{acc}}/usage"},
		{Name: "클러스터 사용량", As: "admin", Method: "GET", Path: c("/usage")},
		{Name: "클러스터 사용량: 사용자 하나", As: "admin", Method: "GET", Path: c("/usage?user=" + CarolID)},
		{Name: "클러스터 사용량: user 가 uuid 아님", As: "admin", Method: "GET", Path: c("/usage?user=x")},
		{Name: "사용량 요약", As: "admin", Method: "GET", Path: c("/usage/overview")},
		{Name: "사용량 요약: 모델 하나", As: "admin", Method: "GET", Path: c("/usage/overview?model=org/m1")},
		{Name: "사용량 요약: 팀원은 403", As: "bob", Method: "GET", Path: c("/usage/overview")},

		// 거두기·폐기
		{Name: "권한 거두기", As: "admin", Method: "DELETE", Path: c("/accesses/{{acc}}")},
		{Name: "내 서빙 상태: 거둔 권한 404", As: "carol", Method: "GET", Path: "/serving/accesses/{{acc}}/info"},
		{Name: "내 키 목록: 거둔 권한도 본다", As: "carol", Method: "GET", Path: "/serving/accesses/{{acc}}/keys"},
		{Name: "키 만들기: 거둔 권한 404", As: "carol", Method: "POST", Path: "/serving/accesses/{{acc}}/keys", Body: `{"name":"k"}`},
		{Name: "입구: 거둔 권한의 키 401", As: "key:skey", Method: "GET", Path: "/serving/v1/models"},
		{Name: "게이트웨이: 키 목록 (빔)", As: "gateway", Method: "POST", Path: "/internal/serving-gateway/key-snapshot"},
		{Name: "다시 초대 (거둔 뒤)", As: "admin", Method: "POST", Path: c("/invitations"), Body: `{"email":"carol@example.com"}`},
		{Name: "커넥터 자격 폐기", As: "admin", Method: "DELETE", Path: c("/connector-credential")},
		{Name: "게이트웨이: 커넥터 목록 (빔)", As: "gateway", Method: "POST", Path: "/internal/serving-gateway/connector-bindings"},
		{Name: "서빙 상태: 커넥터 만료", As: "admin", Method: "GET", Path: c("/info")},
	}
}

// nowVar 는 지금 시각(UTC, 밀리초)을 변수에 둔다. 게이트웨이가 보내는 시각은 서버 시계 근처여야 받는다.
func nowVar(name string) func(context.Context, *Target) error {
	return func(_ context.Context, t *Target) error {
		t.Vars[name] = time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
		return nil
	}
}

// sha256Var 는 앞 단계에서 받은 커넥터 자격의 SHA-256 을 둔다 (게이트웨이는 해시로만 말한다).
func sha256Var(from, to string) func(context.Context, *Target) error {
	return func(_ context.Context, t *Target) error {
		sum := sha256.Sum256([]byte(t.Vars[from]))
		t.Vars[to] = hex.EncodeToString(sum[:])
		return nil
	}
}

// insertServingEndpoint 는 허용하지 않은 호스트의 카운터 주소를 DB 에 바로 넣는다 (화면으로는 넣을 수 없다). 중계는 붙기 전에 502 가 된다.
func insertServingEndpoint(ctx context.Context, t *Target) error {
	token, err := t.Cipher.Encrypt(map[string]string{"token": "counter-secret"})
	if err != nil {
		return err
	}
	_, err = t.DB.Exec(ctx, `insert into tbl_serving_endpoint (id, cluster_id, base_url, encrypted_token, models, created_at, updated_at)
		values (gen_random_uuid(), $1, 'https://unlisted.compare.invalid/v1', $2, '["org/m1"]', now(), now())`, t.Vars["sv"], token)
	return err
}
