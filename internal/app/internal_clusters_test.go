package app

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Kotlin InternalClusterIntegrationTest (kubeconfig 클러스터 경우)와 LlmModelIntegrationTest 를 옮겼다.
// EKS 경우(토큰·namespace 확인)는 internal/cluster 의 가짜 STS·가짜 API 시험이 본다.
func TestInternalClusterAPI(t *testing.T) {
	a := newTestApp(t, map[string]string{"CLUSTER_ALLOW_LOCAL": "true", "KUKIE_INTERNAL_TOKEN": agentToken, "KUKIE_EGRESS_CIDRS": " 147.224.209.73/32 , ,10.0.0.0/8"})
	_, admin := a.user(t, "관리자", "admin@example.com")
	_, carol := a.user(t, "Carol", "carol@example.com")
	teamID := decode[teamBody](t, a.do("POST", "/teams", `{"name":"Kukie"}`, admin...)).ID
	b, _ := json.Marshal(map[string]string{"teamId": teamID, "name": "prod", "kubeconfig": testKubeconfig})
	rec := a.do("POST", "/clusters", string(b), admin...)
	require.Equal(t, 201, rec.Code, rec.Body.String())
	c := decode[map[string]any](t, rec)
	id, fp := c["id"].(string), c["fingerprint"].(string)
	agent := []string{"X-Kukie-Internal-Token", agentToken}
	adminAgent := append(append([]string{}, agent...), admin...)
	conn := "/internal/clusters/" + id + "/connection"

	t.Run("클러스터 연결 정보를 자격증명과 함께 준다", func(t *testing.T) {
		rec := a.do("GET", conn+"?expectedFingerprint="+fp, "", adminAgent...)
		require.Equal(t, 200, rec.Code, rec.Body.String())
		got := decode[map[string]any](t, rec)
		assert.Equal(t, map[string]any{"clusterId": id, "name": "prod", "apiServer": "https://k8s.example.com:6443", "caData": "Q0E=",
			"insecure": false, "contextName": "prod", "namespace": "team-a", "fingerprint": fp, "hasGpu": nil,
			"credential": map[string]any{"token": "secret-token"}}, got)
	})

	t.Run("대화가 기억하는 클러스터와 다르면 409, 남의 팀이면 404, 토큰이 없으면 401", func(t *testing.T) {
		st, cd := a.errCode("GET", conn+"?expectedFingerprint=다른-지문", "", adminAgent)
		assert.Equal(t, [2]any{409, "CLUSTER_CHANGED"}, [2]any{st, cd})
		st, _ = a.errCode("GET", conn, "", append(append([]string{}, agent...), carol...))
		assert.Equal(t, 404, st)
		st, _ = a.errCode("GET", conn, "", admin)
		assert.Equal(t, 401, st, "내부 토큰 없음")
		st, _ = a.errCode("GET", conn, "", agent)
		assert.Equal(t, 401, st, "회원 토큰 없음")
	})

	t.Run("연결 확인 결과를 남기고, 그 사이 kubeconfig 가 바뀌었으면 남기지 않는다", func(t *testing.T) {
		rec := a.do("PATCH", "/internal/clusters/"+id+"/status", `{"status":"connected","checkedAt":"2026-10-14T09:00:00","fingerprint":"`+fp+`"}`, agent...)
		require.Equal(t, 200, rec.Code, rec.Body.String())
		got := decode[map[string]any](t, rec)
		assert.Equal(t, "connected", got["status"])
		assert.Equal(t, "2026-10-14T09:00:00", got["lastCheckedAt"])

		st, cd := a.errCode("PATCH", "/internal/clusters/"+id+"/status", `{"status":"connected","checkedAt":"2026-10-14T09:00:00","fingerprint":"옛-지문"}`, agent)
		assert.Equal(t, [2]any{409, "CLUSTER_CHANGED"}, [2]any{st, cd})
		st, _ = a.errCode("PATCH", "/internal/clusters/"+id+"/status", `{"status":"connected","checkedAt":"2026-10-14T09:00:00"}`, agent)
		assert.Equal(t, 400, st, "지문 없음")
		st, _ = a.errCode("PATCH", "/internal/clusters/"+uuid.NewString()+"/status", `{"status":"connected","checkedAt":"2026-10-14T09:00:00","fingerprint":"x"}`, agent)
		assert.Equal(t, 404, st)
	})

	t.Run("GPU 여부를 남기고 연결 정보와 클러스터 응답에 싣는다", func(t *testing.T) {
		rec := a.do("PATCH", "/internal/clusters/"+id+"/gpu", `{"hasGpu":true,"fingerprint":"`+fp+`"}`, agent...)
		require.Equal(t, 200, rec.Code, rec.Body.String())
		assert.Equal(t, true, decode[map[string]any](t, rec)["hasGpu"])
		assert.Equal(t, true, decode[map[string]any](t, a.do("GET", conn, "", adminAgent...))["hasGpu"])
		assert.Equal(t, true, decode[map[string]any](t, a.do("GET", "/clusters/"+id, "", admin...))["hasGpu"])

		st, cd := a.errCode("PATCH", "/internal/clusters/"+id+"/gpu", `{"hasGpu":true,"fingerprint":"옛-지문"}`, agent)
		assert.Equal(t, [2]any{409, "CLUSTER_CHANGED"}, [2]any{st, cd})
		st, _ = a.errCode("PATCH", "/internal/clusters/"+id+"/gpu", `{"hasGpu":null,"fingerprint":"`+fp+`"}`, agent)
		assert.Equal(t, 400, st, "GPU 여부가 비어 있음")
		st, _ = a.errCode("PATCH", "/internal/clusters/"+id+"/gpu", `{"hasGpu":true,"fingerprint":"`+fp+`"}`, nil)
		assert.Equal(t, 401, st, "내부 토큰 없음")
	})

	t.Run("kubeconfig 로 등록한 클러스터는 구성을 지원하지 않는다고 알리고, 다른 팀은 404", func(t *testing.T) {
		rec := a.do("GET", "/clusters/"+id+"/setup", "", admin...)
		require.Equal(t, 200, rec.Code, rec.Body.String())
		assert.Equal(t, map[string]any{"status": "unsupported", "kubernetesVersion": nil, "platformVersion": nil, "endpointPublic": nil,
			"endpointPrivate": nil, "serviceCidr": nil, "addons": []any{}, "nodegroups": []any{}, "subnets": []any{}}, decode[map[string]any](t, rec))
		st, cd := a.errCode("GET", "/clusters/"+id+"/setup", "", carol)
		assert.Equal(t, [2]any{404, "NOT_FOUND"}, [2]any{st, cd})
	})

	t.Run("Kukie 나가는 주소", func(t *testing.T) {
		rec := a.do("GET", "/clusters/egress", "", admin...)
		require.Equal(t, 200, rec.Code, rec.Body.String())
		assert.Equal(t, map[string]any{"egressCidrs": []any{"147.224.209.73/32", "10.0.0.0/8"}}, decode[map[string]any](t, rec))
	})
}

func TestLlmModel(t *testing.T) {
	a := newTestApp(t, map[string]string{"KUKIE_INTERNAL_TOKEN": agentToken})
	agent := []string{"X-Kukie-Internal-Token", agentToken}
	const url = "/internal/llm-model"
	saved := func() string { v, _ := a.rdb.Client.Get(t.Context(), "llm:model").Result(); return v }

	t.Run("오픈소스 모델로 바꾸면 저장하고 바로 그 설정을 준다", func(t *testing.T) {
		rec := a.do("PUT", url, `{"provider":"OSS","baseUrl":" https://pod-8000.proxy.runpod.net/v1 ","model":"qwen"}`, agent...)
		require.Equal(t, 200, rec.Code, rec.Body.String())
		assert.Equal(t, map[string]any{"provider": "OSS", "baseUrl": "https://pod-8000.proxy.runpod.net/v1", "model": "qwen", "source": "SAVED", "ossApiKeySet": false},
			decode[map[string]any](t, rec))
		assert.JSONEq(t, `{"provider":"OSS","baseUrl":"https://pod-8000.proxy.runpod.net/v1","model":"qwen"}`, saved(), "에이전트가 읽는 Redis 값")
		assert.Equal(t, "qwen", decode[map[string]any](t, a.do("GET", url, "", agent...))["model"])
	})

	t.Run("되돌리면 저장한 값을 지우고 환경 변수 설정을 준다", func(t *testing.T) {
		require.Equal(t, 200, a.do("PUT", url, `{"provider":"OPENAI"}`, agent...).Code)
		assert.JSONEq(t, `{"provider":"OPENAI","baseUrl":null,"model":null}`, saved(), "Jackson 처럼 null 칸도 적는다")
		rec := a.do("DELETE", url, "", agent...)
		require.Equal(t, 200, rec.Code)
		got := decode[map[string]any](t, rec)
		assert.Equal(t, "OPENAI", got["provider"])
		assert.Equal(t, "DEFAULT", got["source"])
		assert.Empty(t, saved())
	})

	t.Run("https 주소나 모델 이름 없이 오픈소스 모델로 바꿀 수 없다", func(t *testing.T) {
		for body, code := range map[string]string{
			`{"provider":"OSS","baseUrl":"http://pod-8000.proxy.runpod.net/v1","model":"qwen"}`: "LLM_MODEL_INVALID",
			`{"provider":"OSS","baseUrl":"https://pod-8000.proxy.runpod.net/v1"}`:               "LLM_MODEL_INVALID",
			`{"provider":"GEMINI"}`: "BAD_REQUEST",
		} {
			st, cd := a.errCode("PUT", url, body, agent)
			assert.Equal(t, [2]any{400, code}, [2]any{st, cd}, body)
		}
		assert.Empty(t, saved())
	})

	t.Run("내부 토큰이 없으면 바꿀 수 없다", func(t *testing.T) {
		st, _ := a.errCode("PUT", url, `{"provider":"OPENAI"}`, nil)
		assert.Equal(t, 401, st)
	})
}
