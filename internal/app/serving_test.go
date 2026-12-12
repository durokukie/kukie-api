package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// 서빙 시험 (Kotlin serving 의 통합 시험들). 가짜 카운터는 httptest TLS 서버이고, 주소 검사는 공인 주소를 돌려주는 가짜 DNS 로 통과시킨 뒤
// 실제 연결만 가짜 카운터로 돌린다.

const (
	servingGatewayToken = "gateway-token-0123456789"
	servingAgentToken   = "agent-token-0123456789"
)

type servingResolver struct{}

func (servingResolver) Resolve(_ context.Context, host string) ([]netip.Addr, error) {
	if strings.EqualFold(host, "example.com") {
		return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
	}
	return nil, fmt.Errorf("unknown host %s", host)
}

type servingEnv struct {
	testApp
	adminID, carolID, bobID uuid.UUID
	admin, carol, bob, dave []string
	teamID                  uuid.UUID
	clusterID               string
}

func newServingEnv(t *testing.T, env map[string]string) *servingEnv {
	t.Helper()
	all := map[string]string{"KUKIE_GATEWAY_INTERNAL_TOKEN": servingGatewayToken, "KUKIE_INTERNAL_TOKEN": servingAgentToken,
		"SERVING_RELAY_ALLOWEDHOSTS": "example.com", "SERVING_PORTAL_PUBLICAPIBASEURL": "https://api.example.com/serving/v1"}
	for k, v := range env {
		all[k] = v
	}
	e := &servingEnv{testApp: newTestApp(t, all)}
	e.Serving.WithResolver(servingResolver{})
	e.adminID, e.admin = e.user(t, "관리자", "admin@example.com")
	e.bobID, e.bob = e.user(t, "Bob", "bob@example.com")
	e.carolID, e.carol = e.user(t, "Carol", "carol@example.com")
	_, e.dave = e.user(t, "Dave", "dave@example.com")
	e.teamID = uuid.MustParse(decode[teamBody](t, e.do("POST", "/teams", `{"name":"Kukie"}`, e.admin...)).ID)
	inv := decode[map[string]any](t, e.do("POST", "/teams/"+e.teamID.String()+"/invitations", `{"email":"bob@example.com"}`, e.admin...))
	require.Equal(t, 204, e.do("POST", "/teams/invitations/"+inv["id"].(string)+"/accept", "", e.bob...).Code)
	e.clusterID = e.cluster(t, e.teamID, e.adminID, "dev", "GENERIC", "default")
	return e
}

func (e *servingEnv) path(p string) string { return "/clusters/" + e.clusterID + "/serving" + p }

// invite 는 이메일을 초대하고 그 사람이 받게 한다. 권한 id 를 준다.
func (e *servingEnv) invite(t *testing.T, email string, accept []string) string {
	t.Helper()
	rec := e.do("POST", e.path("/invitations"), `{"email":"`+email+`"}`, e.admin...)
	require.Equal(t, 201, rec.Code, rec.Body.String())
	id := decode[map[string]any](t, rec)["id"].(string)
	if accept != nil {
		require.Equal(t, 204, e.do("POST", "/serving/invitations/"+id+"/accept", "", accept...).Code)
	}
	return id
}

func (e *servingEnv) issueKey(t *testing.T, accessID string, who []string) (token, keyID string) {
	t.Helper()
	rec := e.do("POST", "/serving/accesses/"+accessID+"/keys", `{"name":"k"}`, who...)
	require.Equal(t, 201, rec.Code, rec.Body.String())
	body := decode[map[string]any](t, rec)
	return body["token"].(string), body["key"].(map[string]any)["id"].(string)
}

func (e *servingEnv) gateway(method, path, body string) *httptest.ResponseRecorder {
	return e.do(method, "/internal/serving-gateway"+path, body, "X-Kukie-Internal-Token", servingGatewayToken)
}

func errCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	return decode[map[string]any](t, rec)["code"].(string)
}

func sha(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// Kotlin ServingAccessIntegrationTest: 초대·받기·거절·거두기와 권한
func TestServingAccess(t *testing.T) {
	e := newServingEnv(t, nil)

	// 인증 없는 요청과 잘못된 이메일 및 페이지 범위를 거절한다
	assert.Equal(t, 401, e.do("POST", e.path("/invitations"), `{"email":"carol@example.com"}`).Code)
	rec := e.do("POST", e.path("/invitations"), `{"email":"carol"}`, e.admin...)
	assert.Equal(t, 400, rec.Code)
	assert.Equal(t, "must be a well-formed email address", decode[map[string]any](t, rec)["message"])
	assert.Equal(t, 400, e.do("GET", e.path("/accesses?size=101"), "", e.admin...).Code)
	assert.Equal(t, 400, e.do("GET", e.path("/accesses?page=-1"), "", e.admin...).Code)

	// 일반 팀원과 다른 회사 관리자는 초대·목록에 접근할 수 없다
	assert.Equal(t, 403, e.do("POST", e.path("/invitations"), `{"email":"x@example.com"}`, e.bob...).Code)
	assert.Equal(t, 404, e.do("GET", e.path("/accesses"), "", e.dave...).Code)

	// 초대는 이메일 대소문자를 정규화한다
	rec = e.do("POST", e.path("/invitations"), `{"email":" Carol@Example.COM "}`, e.admin...)
	require.Equal(t, 201, rec.Code, rec.Body.String())
	access := decode[map[string]any](t, rec)
	assert.Equal(t, "carol@example.com", access["email"])
	assert.Equal(t, "PENDING", access["status"])
	assert.Nil(t, access["userId"])
	accessID := access["id"].(string)
	assert.Equal(t, "SERVING_ACCESS_ALREADY_EXISTS", errCode(t, e.do("POST", e.path("/invitations"), `{"email":"carol@example.com"}`, e.admin...)))

	// 다른 사용자는 초대 조회 수락 거절을 할 수 없다
	assert.Empty(t, decode[[]any](t, e.do("GET", "/serving/invitations", "", e.bob...)))
	assert.Equal(t, "SERVING_ACCESS_NOT_FOUND", errCode(t, e.do("POST", "/serving/invitations/"+accessID+"/accept", "", e.bob...)))
	assert.Equal(t, "SERVING_ACCESS_NOT_FOUND", errCode(t, e.do("POST", "/serving/invitations/"+accessID+"/decline", "", e.bob...)))
	invites := decode[[]map[string]any](t, e.do("GET", "/serving/invitations", "", e.carol...))
	require.Len(t, invites, 1)
	assert.Equal(t, "dev", invites[0]["clusterName"])
	assert.Equal(t, "Kukie", invites[0]["providerName"])

	// 팀 가입 없이 받는다
	require.Equal(t, 204, e.do("POST", "/serving/invitations/"+accessID+"/accept", "", e.carol...).Code)
	assert.Equal(t, "SERVING_ACCESS_NOT_ACTIVE", errCode(t, e.do("POST", "/serving/invitations/"+accessID+"/accept", "", e.carol...)))
	mine := decode[[]map[string]any](t, e.do("GET", "/serving/clusters", "", e.carol...))
	require.Len(t, mine, 1)
	assert.Equal(t, accessID, mine[0]["accessId"])
	assert.Equal(t, e.clusterID, mine[0]["clusterId"])
	// 활성 이용 권한이 있으면 다시 초대할 수 없다
	assert.Equal(t, 409, e.do("POST", e.path("/invitations"), `{"email":"carol@example.com"}`, e.admin...).Code)
	// API 이용자는 관리자 목록을 읽거나 권한을 취소하지 못한다
	assert.Equal(t, 404, e.do("GET", e.path("/accesses"), "", e.carol...).Code)
	assert.Equal(t, 404, e.do("DELETE", e.path("/accesses/"+accessID), "", e.carol...).Code)

	// 만료 초대는 조회되지 않고 받으면 410, 만료된 초대는 새 id 로 다시 초대한다
	bobAccess := e.invite(t, "bob@example.com", nil)
	_, err := e.pool.Exec(t.Context(), `update tbl_serving_access set invitation_expires_at = now() at time zone 'utc' - interval '1 minute' where id = $1`, bobAccess)
	require.NoError(t, err)
	assert.Empty(t, decode[[]any](t, e.do("GET", "/serving/invitations", "", e.bob...)))
	assert.Equal(t, 410, e.do("POST", "/serving/invitations/"+bobAccess+"/accept", "", e.bob...).Code)
	page := decode[map[string]any](t, e.do("GET", e.path("/accesses"), "", e.admin...))
	assert.Equal(t, float64(2), page["totalElements"])
	assert.Equal(t, "EXPIRED", page["content"].([]any)[0].(map[string]any)["status"], "최근 것부터, 지난 초대는 EXPIRED 로 보인다")
	again := e.invite(t, "bob@example.com", nil)
	assert.NotEqual(t, bobAccess, again)
	var status string
	require.NoError(t, e.pool.QueryRow(t.Context(), `select status from tbl_serving_access where id = $1`, bobAccess).Scan(&status))
	assert.Equal(t, "EXPIRED", status)

	// 초대 거절 후에는 내 목록에 나오지 않고 새 초대를 받을 수 있다
	require.Equal(t, 204, e.do("POST", "/serving/invitations/"+again+"/decline", "", e.bob...).Code)
	assert.Empty(t, decode[[]any](t, e.do("GET", "/serving/clusters", "", e.bob...)))
	assert.Equal(t, "SERVING_ACCESS_NOT_ACTIVE", errCode(t, e.do("DELETE", e.path("/accesses/"+again), "", e.admin...)))
	pending := e.invite(t, "bob@example.com", nil)
	// 관리자가 대기 초대를 거두면 더 이상 받을 수 없다
	require.Equal(t, 204, e.do("DELETE", e.path("/accesses/"+pending), "", e.admin...).Code)
	assert.Equal(t, 409, e.do("POST", "/serving/invitations/"+pending+"/accept", "", e.bob...).Code)

	// A 경로에 B 권한 id 를 넣어도 취소되지 않는다
	other := e.cluster(t, e.teamID, e.adminID, "other", "GENERIC", "other")
	assert.Equal(t, 404, e.do("DELETE", "/clusters/"+other+"/serving/accesses/"+accessID, "", e.admin...).Code)
	// 거두면 내 목록에서 빠지고, 다시 초대해도 옛 권한은 살아나지 않는다
	require.Equal(t, 204, e.do("DELETE", e.path("/accesses/"+accessID), "", e.admin...).Code)
	assert.Empty(t, decode[[]any](t, e.do("GET", "/serving/clusters", "", e.carol...)))
	renewed := e.invite(t, "carol@example.com", e.carol)
	assert.NotEqual(t, accessID, renewed)
	assert.Equal(t, 404, e.do("GET", "/serving/accesses/"+accessID+"/info", "", e.carol...).Code)
	assert.Equal(t, 200, e.do("GET", "/serving/accesses/"+renewed+"/info", "", e.carol...).Code)

	// 클러스터가 지워지면 이용 권한도 지워진다
	_, err = e.pool.Exec(t.Context(), `delete from tbl_cluster where id = $1`, e.clusterID)
	require.NoError(t, err)
	assert.Empty(t, decode[[]any](t, e.do("GET", "/serving/clusters", "", e.carol...)))
}

// Kotlin ServingApiKeyIntegrationTest
func TestServingKeys(t *testing.T) {
	e := newServingEnv(t, nil)
	accessID := e.invite(t, "carol@example.com", nil)
	// 초대를 받기 전에는 키를 만들 수 없다
	assert.Equal(t, 404, e.do("POST", "/serving/accesses/"+accessID+"/keys", `{"name":"k"}`, e.carol...).Code)
	require.Equal(t, 204, e.do("POST", "/serving/invitations/"+accessID+"/accept", "", e.carol...).Code)

	// 입력 검증
	rec := e.do("POST", "/serving/accesses/"+accessID+"/keys", `{"name":" "}`, e.carol...)
	assert.Equal(t, "must not be blank", decode[map[string]any](t, rec)["message"])
	assert.Equal(t, 400, e.do("POST", "/serving/accesses/"+accessID+"/keys", `{"name":"k","expiresInDays":366}`, e.carol...).Code)
	assert.Equal(t, 400, e.do("POST", "/serving/accesses/"+accessID+"/keys", `{"name":" "}`, e.carol...).Code, "Kotlin isBlank 는 NBSP 도 공백")
	// 관리자도 사용자 대신 키를 만들지 못한다
	assert.Equal(t, 404, e.do("POST", "/serving/accesses/"+accessID+"/keys", `{"name":"k"}`, e.admin...).Code)

	// 원문은 만들 때만 준다
	rec = e.do("POST", "/serving/accesses/"+accessID+"/keys", `{"name":"  laptop  ","expiresInDays":30}`, e.carol...)
	require.Equal(t, 201, rec.Code, rec.Body.String())
	assert.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
	issued := decode[map[string]any](t, rec)
	token := issued["token"].(string)
	key := issued["key"].(map[string]any)
	assert.Regexp(t, `^kk_[A-Za-z0-9_-]{43}$`, token)
	assert.Equal(t, "laptop", key["name"])
	assert.Equal(t, token[:12], key["prefix"])
	assert.Nil(t, key["revokedAt"])
	var stored string
	require.NoError(t, e.pool.QueryRow(t.Context(), `select token_hash from tbl_serving_api_key where id = $1`, key["id"]).Scan(&stored))
	assert.Equal(t, sha(token), stored, "Kotlin 과 같은 SHA-256 16진수로 저장한다")
	list := e.do("GET", "/serving/accesses/"+accessID+"/keys", "", e.carol...)
	assert.NotContains(t, list.Body.String(), token)

	// 상한은 폐기·만료 키를 빼고 5개
	ids := []string{key["id"].(string)}
	for i := 0; i < 4; i++ {
		_, id := e.issueKey(t, accessID, e.carol)
		ids = append(ids, id)
	}
	assert.Equal(t, "SERVING_KEY_LIMIT_REACHED", errCode(t, e.do("POST", "/serving/accesses/"+accessID+"/keys", `{"name":"k"}`, e.carol...)))
	require.Equal(t, 204, e.do("DELETE", "/serving/accesses/"+accessID+"/keys/"+ids[1], "", e.carol...).Code)
	require.Equal(t, 204, e.do("DELETE", "/serving/accesses/"+accessID+"/keys/"+ids[1], "", e.carol...).Code, "폐기는 멱등")
	_, err := e.pool.Exec(t.Context(), `update tbl_serving_api_key set expires_at = now() at time zone 'utc' - interval '1 second' where id = $1`, ids[2])
	require.NoError(t, err)
	e.issueKey(t, accessID, e.carol)
	e.issueKey(t, accessID, e.carol)
	assert.Equal(t, 409, e.do("POST", "/serving/accesses/"+accessID+"/keys", `{"name":"k"}`, e.carol...).Code)

	// 본인과 그 관리자만 목록과 폐기에 접근한다
	page := decode[map[string]any](t, e.do("GET", "/serving/accesses/"+accessID+"/keys?size=3", "", e.carol...))
	assert.Equal(t, float64(7), page["totalElements"])
	assert.Equal(t, float64(3), page["totalPages"])
	assert.Len(t, page["content"], 3)
	assert.Equal(t, 404, e.do("GET", "/serving/accesses/"+accessID+"/keys", "", e.bob...).Code)
	assert.Equal(t, 403, e.do("GET", e.path("/accesses/"+accessID+"/keys"), "", e.bob...).Code)
	assert.Equal(t, 200, e.do("GET", e.path("/accesses/"+accessID+"/keys"), "", e.admin...).Code)
	assert.Equal(t, "SERVING_KEY_NOT_FOUND", errCode(t, e.do("DELETE", e.path("/accesses/"+accessID+"/keys/"+uuid.NewString()), "", e.admin...)))
	require.Equal(t, 204, e.do("DELETE", e.path("/accesses/"+accessID+"/keys/"+ids[3]), "", e.admin...).Code)
	// 같은 사용자의 다른 클러스터 경로로는 폐기할 수 없다
	other := e.cluster(t, e.teamID, e.adminID, "other", "GENERIC", "other")
	assert.Equal(t, 404, e.do("DELETE", "/clusters/"+other+"/serving/accesses/"+accessID+"/keys/"+ids[4], "", e.admin...).Code)

	// 만료된 키와 잘못된 키, 폐기한 키는 같은 인증 오류다
	for _, bad := range []string{"Bearer kk_" + strings.Repeat("a", 43), "Bearer nope", "Basic " + token} {
		rec := e.do("GET", "/serving/v1/models", "", "Authorization", bad)
		assert.Equal(t, 401, rec.Code, bad)
		assert.Equal(t, "Bearer", rec.Header().Get("WWW-Authenticate"))
		assert.JSONEq(t, `{"error":{"message":"유효하지 않은 API 키입니다.","type":"kukie_error","code":"SERVING_KEY_INVALID"}}`, rec.Body.String())
	}
	// 로그인 토큰은 키를 대신하지 않는다
	assert.Equal(t, 401, e.do("GET", "/serving/v1/models", "", e.carol...).Code)
	// 거두면 키도 쓸 수 없다 (카운터가 없어 503 이던 키가 401 이 된다)
	assert.Equal(t, "SERVING_ENDPOINT_NOT_CONFIGURED", relayCode(t, e.do("GET", "/serving/v1/models", "", "Authorization", "Bearer "+token)))
	require.Equal(t, 204, e.do("DELETE", e.path("/accesses/"+accessID), "", e.admin...).Code)
	assert.Equal(t, 401, e.do("GET", "/serving/v1/models", "", "Authorization", "Bearer "+token).Code)
	assert.Equal(t, 200, e.do("GET", "/serving/accesses/"+accessID+"/keys", "", e.carol...).Code, "거둔 권한의 키 목록도 본인은 본다")
}

func relayCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	return decode[map[string]map[string]any](t, rec)["error"]["code"].(string)
}

// Kotlin ConnectorCredentialIntegrationTest·ConnectorModelStatusIntegrationTest·ServingModelAccessIntegrationTest·GatewayKeySnapshotIntegrationTest
func TestServingConnectorAndGateway(t *testing.T) {
	e := newServingEnv(t, map[string]string{"KUKIE_CONNECTOR_RENEW_MIN_INTERVAL": "30s"})

	// 등록 입력 검증과 관리자만
	rec := e.do("POST", e.path("/connector-credential"), `{"models":["a",null]}`, e.admin...)
	assert.Equal(t, "모델 이름이 올바르지 않습니다.", decode[map[string]any](t, rec)["message"])
	assert.Equal(t, 400, e.do("POST", e.path("/connector-credential"), `{"models":[]}`, e.admin...).Code)
	assert.Equal(t, 403, e.do("POST", e.path("/connector-credential"), `{"models":["a"]}`, e.bob...).Code)

	rec = e.do("POST", e.path("/connector-credential"), `{"models":["org/m1","org/m1","org/m2"]}`, e.admin...)
	require.Equal(t, 201, rec.Code, rec.Body.String())
	assert.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
	issued := decode[map[string]any](t, rec)
	token := issued["token"].(string)
	assert.Regexp(t, `^[0-9a-f]{64}$`, token)
	assert.Equal(t, []any{"org/m1", "org/m2"}, issued["models"])

	// 게이트웨이 토큰만 받는다. 에이전트 토큰으로는 401, 게이트웨이 토큰으로 다른 내부 API 도 401
	assert.Equal(t, 401, e.do("POST", "/internal/serving-gateway/connector-bindings", "", "X-Kukie-Internal-Token", servingAgentToken).Code)
	assert.Equal(t, 401, e.do("POST", "/internal/serving-gateway/connector-bindings", "").Code)
	assert.Equal(t, 401, e.do("GET", "/internal/llm-model", "", "X-Kukie-Internal-Token", servingGatewayToken).Code)
	rec = e.gateway("POST", "/connector-bindings", "")
	require.Equal(t, 200, rec.Code)
	assert.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
	bindings := decode[map[string][]map[string]any](t, rec)["bindings"]
	require.Len(t, bindings, 1)
	assert.Equal(t, sha(token), bindings[0]["tokenSha256"], "내부 조회는 해시만")
	assert.Nil(t, bindings[0]["previousTokenSha256"])

	// 새로 뜬 모델은 공개 목록에 꺼진 채로 오르고 켜면 쓸 수 있다
	now := time.Now().UTC().Format(time.RFC3339Nano)
	status := func(hash string, ready string) *httptest.ResponseRecorder {
		return e.gateway("POST", "/model-status", `{"statuses":[{"clusterId":"`+e.clusterID+`","tokenSha256":"`+hash+`","connected":true,"checkedAt":"`+now+`","readyModels":`+ready+`}]}`)
	}
	assert.Equal(t, 400, status("XYZ", `[]`).Code)
	assert.Equal(t, "must be true", decode[map[string]any](t, status(sha(token), `["-bad"]`))["message"])
	require.Equal(t, 204, status(sha(token), `["org/m1","org/new"]`).Code)
	assert.Equal(t, []any{map[string]any{"id": "org/m1", "enabled": true}, map[string]any{"id": "org/m2", "enabled": true}, map[string]any{"id": "org/new", "enabled": false}},
		decode[[]any](t, e.do("GET", e.path("/model-access"), "", e.admin...)))
	info := decode[map[string]any](t, e.do("GET", e.path("/info"), "", e.admin...))
	assert.Equal(t, "CONNECTOR", info["connectionMode"])
	assert.Equal(t, "CONNECTED", info["connectionStatus"])
	assert.Equal(t, true, info["configured"])
	assert.Equal(t, "https://api.example.com/serving/v1", info["apiBaseUrl"])
	assert.Equal(t, []any{
		map[string]any{"id": "org/m1", "state": "AVAILABLE", "enabled": true},
		map[string]any{"id": "org/m2", "state": "UNAVAILABLE", "enabled": true},
		map[string]any{"id": "org/new", "state": "AVAILABLE", "enabled": false}}, info["modelStatuses"])
	assert.Greater(t, info["modelStatusValidForSeconds"], float64(40))
	// 미등록 모델과 불완전한 요청은 거절한다
	assert.Equal(t, "SERVING_MODEL_NOT_REGISTERED", errCode(t, e.do("PATCH", e.path("/model-access"), `{"model":"org/none","enabled":true}`, e.admin...)))
	assert.Equal(t, "must not be null", decode[map[string]any](t, e.do("PATCH", e.path("/model-access"), `{"model":"org/m1"}`, e.admin...))["message"])
	assert.Equal(t, 403, e.do("PATCH", e.path("/model-access"), `{"model":"org/m1","enabled":false}`, e.bob...).Code)
	require.Equal(t, 204, e.do("PATCH", e.path("/model-access"), `{"model":"org/m2","enabled":false}`, e.admin...).Code)

	// 키 목록은 쓸 수 있는 키의 해시와 클러스터별 켠 모델만 준다
	accessID := e.invite(t, "carol@example.com", e.carol)
	keyToken, keyID := e.issueKey(t, accessID, e.carol)
	_, revoked := e.issueKey(t, accessID, e.carol)
	require.Equal(t, 204, e.do("DELETE", "/serving/accesses/"+accessID+"/keys/"+revoked, "", e.carol...).Code)
	snapshot := decode[map[string]any](t, e.gateway("POST", "/key-snapshot", ""))
	keys := snapshot["keys"].([]any)
	require.Len(t, keys, 1)
	assert.Equal(t, sha(keyToken), keys[0].(map[string]any)["tokenSha256"])
	assert.Equal(t, keyID, keys[0].(map[string]any)["keyId"])
	assert.Equal(t, map[string]any{e.clusterID: []any{"org/m1"}}, snapshot["clusterModels"], "끈 org/m2 와 새 org/new 는 빠진다")
	mine := decode[map[string]any](t, e.do("GET", "/serving/accesses/"+accessID+"/info", "", e.carol...))
	assert.Equal(t, []any{"org/m1"}, mine["models"], "사용자는 켠 모델만 본다")

	// 갱신: 현재 자격으로 하면 새 자격을 주고 직전 자격은 겹침 기간만 남는다
	assert.Equal(t, "must not be null", decode[map[string]any](t, e.gateway("POST", "/connector-credential/renew", `{"tokenSha256":"`+sha(token)+`"}`))["message"])
	assert.Equal(t, "SERVING_CONNECTOR_CREDENTIAL_INVALID", errCode(t, e.gateway("POST", "/connector-credential/renew", `{"clusterId":"`+e.clusterID+`","tokenSha256":"`+sha("x")+`"}`)))
	rec = e.gateway("POST", "/connector-credential/renew", `{"clusterId":"`+e.clusterID+`","tokenSha256":"`+sha(token)+`"}`)
	require.Equal(t, 200, rec.Code, rec.Body.String())
	token2 := decode[map[string]any](t, rec)["token"].(string)
	bindings = decode[map[string][]map[string]any](t, e.gateway("POST", "/connector-bindings", ""))["bindings"]
	assert.Equal(t, sha(token2), bindings[0]["tokenSha256"])
	assert.Equal(t, sha(token), bindings[0]["previousTokenSha256"])
	// 너무 잦으면 거절한다
	assert.Equal(t, "SERVING_CONNECTOR_RENEW_TOO_SOON", errCode(t, e.gateway("POST", "/connector-credential/renew", `{"clusterId":"`+e.clusterID+`","tokenSha256":"`+sha(token2)+`"}`)))
	// 응답을 잃고 직전 자격으로 다시 오면 새 자격을 다시 주고 직전 자격 만료는 늘리지 않는다
	var previousExpires time.Time
	require.NoError(t, e.pool.QueryRow(t.Context(), `update tbl_connector_credential set rotated_at = rotated_at - interval '1 minute' where cluster_id = $1 returning previous_expires_at`, e.clusterID).Scan(&previousExpires))
	rec = e.gateway("POST", "/connector-credential/renew", `{"clusterId":"`+e.clusterID+`","tokenSha256":"`+sha(token)+`"}`)
	require.Equal(t, 200, rec.Code, rec.Body.String())
	var previousHash string
	var previousExpires2 time.Time
	require.NoError(t, e.pool.QueryRow(t.Context(), `select previous_token_hash, previous_expires_at from tbl_connector_credential where cluster_id = $1`, e.clusterID).Scan(&previousHash, &previousExpires2))
	assert.Equal(t, sha(token), previousHash)
	assert.True(t, previousExpires.Equal(previousExpires2))
	// 옛 자격의 상태 보고는 받지 않는다
	require.Equal(t, 204, status(sha(token2), `["org/m1"]`).Code)
	var reported string
	require.NoError(t, e.pool.QueryRow(t.Context(), `select ready_models::text from tbl_connector_model_status where cluster_id = $1`, e.clusterID).Scan(&reported))
	assert.Equal(t, `["org/m1", "org/new"]`, reported)

	// 폐기는 멱등이고 직전 자격도 지운다. 만료 자격은 내부 목록에 없다
	require.Equal(t, 204, e.do("DELETE", e.path("/connector-credential"), "", e.admin...).Code)
	require.Equal(t, 204, e.do("DELETE", e.path("/connector-credential"), "", e.admin...).Code)
	assert.Empty(t, decode[map[string][]any](t, e.gateway("POST", "/connector-bindings", ""))["bindings"])
	info = decode[map[string]any](t, e.do("GET", e.path("/info"), "", e.admin...))
	assert.Equal(t, "EXPIRED", info["connectionStatus"])
	assert.Equal(t, false, info["configured"])
	snapshot = decode[map[string]any](t, e.gateway("POST", "/key-snapshot", ""))
	assert.Equal(t, map[string]any{e.clusterID: []any{}}, snapshot["clusterModels"], "만료한 커넥터의 클러스터는 모델이 없다")
}

// Kotlin GatewayKeySnapshotIntegrationTest(사용량)·ServingUsageIntegrationTest
func TestServingGatewayUsage(t *testing.T) {
	e := newServingEnv(t, nil)
	accessID := e.invite(t, "carol@example.com", e.carol)
	_, keyID := e.issueKey(t, accessID, e.carol)
	now := time.Now().UTC()
	at := now.Format(time.RFC3339Nano)
	record := func(id, key, extra string) string {
		return `{"requestId":"` + id + `","keyId":"` + key + `","model":"org/m1","startedAt":"` + at + `","durationMillis":100,` + extra + `}`
	}
	r1, r2 := uuid.NewString(), uuid.NewString()
	body := `{"records":[` + record(r1, keyID, `"outcome":"COMPLETED","status":200,"tokensKnown":true,"inputTokens":10,"outputTokens":20,"ttfbMillis":30`) + `,` +
		record(r2, keyID, `"outcome":"FAILED","status":0,"tokensKnown":false`) + `,` +
		record(uuid.NewString(), uuid.NewString(), `"outcome":"FAILED","status":502,"tokensKnown":false`) + `,` +
		`{"requestId":"` + uuid.NewString() + `","keyId":"` + keyID + `","startedAt":"2020-01-01T00:00:00Z","durationMillis":1,"outcome":"FAILED","status":502,"tokensKnown":false}` +
		`],"rejections":[{"id":"` + uuid.NewString() + `","keyId":"` + keyID + `","model":"org/m1","reason":"concurrency_limit","minute":"` + at + `","count":3}]}`
	// 게이트웨이 토큰이 없으면 거절한다
	assert.Equal(t, 401, e.do("POST", "/internal/serving-gateway/usage", body, "X-Kukie-Internal-Token", servingAgentToken).Code)
	require.Equal(t, 204, e.gateway("POST", "/usage", body).Code)
	require.Equal(t, 204, e.gateway("POST", "/usage", body).Code, "같은 배치를 다시 보내도 한 행만 남는다")
	var n int
	require.NoError(t, e.pool.QueryRow(t.Context(), `select count(*) from tbl_serving_usage`).Scan(&n))
	assert.Equal(t, 2, n, "없는 키와 허용 시간 밖 기록은 건너뛴다")
	var httpStatus, wire *int32
	var outcome string
	var missing bool
	require.NoError(t, e.pool.QueryRow(t.Context(), `select http_status, wire_status, outcome, usage_missing from tbl_serving_usage where id = $1`, r2).
		Scan(&httpStatus, &wire, &outcome, &missing))
	assert.Equal(t, int32(502), *httpStatus, "상태 없는 실패는 502")
	assert.Nil(t, wire)
	assert.Equal(t, "FAILED", outcome)
	assert.True(t, missing)
	require.NoError(t, e.pool.QueryRow(t.Context(), `select count(*) from tbl_serving_rejection`).Scan(&n))
	assert.Equal(t, 1, n)

	// 잘못된 기록은 400
	assert.Equal(t, "완료 상태와 HTTP 상태 또는 토큰 정보가 일치하지 않습니다.", decode[map[string]any](t,
		e.gateway("POST", "/usage", `{"records":[`+record(uuid.NewString(), keyID, `"outcome":"COMPLETED","status":500,"tokensKnown":false`)+`]}`))["message"])
	assert.Equal(t, "사용량 기록에 빈 항목이 있습니다.", decode[map[string]any](t, e.gateway("POST", "/usage", `{"records":[]}`))["message"])
	assert.Equal(t, "size must be between 0 and 500", decode[map[string]any](t,
		e.gateway("POST", "/usage", `{"records":[`+strings.TrimSuffix(strings.Repeat(record(r1, keyID, `"outcome":"FAILED","status":502,"tokensKnown":false`)+",", 501), ",")+`]}`))["message"])

	// 사용량: 키별·날짜별 합계, 관리자 요약
	usage := decode[map[string]any](t, e.do("GET", "/serving/accesses/"+accessID+"/usage", "", e.carol...))
	totals := usage["totals"].(map[string]any)
	assert.Equal(t, float64(2), totals["requests"])
	assert.Equal(t, float64(1), totals["completed"])
	assert.Equal(t, float64(1), totals["failed"])
	assert.Equal(t, float64(10), totals["inputTokens"])
	assert.Equal(t, float64(1), totals["missingUsage"])
	assert.Equal(t, now.Format(time.DateOnly), usage["to"])
	assert.Empty(t, usage["byUser"], "사용자 쪽은 사용자별이 없다")
	assert.Equal(t, 400, e.do("GET", "/serving/accesses/"+accessID+"/usage?from=2020-01-01", "", e.carol...).Code)
	assert.Equal(t, 404, e.do("GET", "/serving/accesses/"+accessID+"/usage", "", e.bob...).Code)
	admin := decode[map[string]any](t, e.do("GET", e.path("/usage?user="+e.carolID.String()), "", e.admin...))
	assert.Len(t, admin["byUser"], 1)

	overview := decode[map[string]any](t, e.do("GET", e.path("/usage/overview"), "", e.admin...))
	ot := overview["totals"].(map[string]any)
	assert.Equal(t, float64(3), ot["rejected"])
	assert.Equal(t, float64(100), ot["durationP50Ms"])
	assert.Equal(t, float64(30), ot["ttfbP50Ms"])
	assert.Len(t, overview["hourly"], 24)
	assert.Equal(t, []any{map[string]any{"reason": "concurrency_limit", "count": float64(3)}}, overview["rejectedByReason"])
	assert.Len(t, overview["recent"], 2)
	assert.Equal(t, "carol@example.com", overview["recent"].([]any)[0].(map[string]any)["userEmail"])
	empty := decode[map[string]any](t, e.do("GET", e.path("/usage/overview?model=none"), "", e.admin...))
	assert.Nil(t, empty["totals"].(map[string]any)["durationP50Ms"], "기록이 없으면 분위수는 비운다")
	assert.Equal(t, 403, e.do("GET", e.path("/usage/overview"), "", e.bob...).Code)

	// 매시 정리: 마감이 지난 IN_PROGRESS 는 INTERRUPTED, 89일 전 기록은 지운다
	_, err := e.pool.Exec(t.Context(), `update tbl_serving_usage set outcome = 'IN_PROGRESS', deadline_at = started_at where id = $1`, r2)
	require.NoError(t, err)
	_, err = e.pool.Exec(t.Context(), `update tbl_serving_usage set started_at = started_at - interval '100 days' where id = $1`, r1)
	require.NoError(t, err)
	require.NoError(t, e.Serving.Clean(t.Context()))
	require.NoError(t, e.pool.QueryRow(t.Context(), `select outcome from tbl_serving_usage where id = $1`, r2).Scan(&outcome))
	assert.Equal(t, "INTERRUPTED", outcome)
	require.NoError(t, e.pool.QueryRow(t.Context(), `select count(*) from tbl_serving_usage`).Scan(&n))
	assert.Equal(t, 1, n)
}

// fakeCounter 는 고객 카운터다 (Kotlin ServingRelayIntegrationTest 의 가짜 카운터).
type fakeCounter struct {
	*httptest.Server
	mu       sync.Mutex
	requests []*http.Request
	bodies   []string
	handler  http.HandlerFunc
}

func newFakeCounter(t *testing.T) *fakeCounter {
	f := &fakeCounter{}
	f.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.requests = append(f.requests, r)
		f.bodies = append(f.bodies, string(body))
		h := f.handler
		f.mu.Unlock()
		h(w, r)
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeCounter) set(h http.HandlerFunc) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.handler = h
}

func (f *fakeCounter) last() (*http.Request, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests[len(f.requests)-1], f.bodies[len(f.bodies)-1]
}

// Kotlin ServingRelayIntegrationTest·ServingRelayHttpIntegrationTest·ServingEndToEndTest
func TestServingRelay(t *testing.T) {
	e := newServingEnv(t, map[string]string{"SERVING_RELAY_TOTALSECONDS": "3", "SERVING_RELAY_IDLESECONDS": "1", "SERVING_RELAY_MAXCONNECTIONSPERKEY": "1"})
	counter := newFakeCounter(t)
	pool := counter.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	e.Serving.WithCounter(pool, func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, counter.Listener.Addr().String())
	})

	// 대상 등록·조회·삭제는 관리자만, 암호화 토큰은 답하지 않는다
	assert.Equal(t, 200, e.do("GET", e.path("/endpoint"), "", e.admin...).Code)
	assert.Empty(t, e.do("GET", e.path("/endpoint"), "", e.admin...).Body.String(), "없으면 빈 본문")
	assert.Equal(t, "SERVING_DESTINATION_REJECTED", errCode(t, e.do("PUT", e.path("/endpoint"), `{"baseUrl":"https://other.example.org/v1","serviceToken":"s","models":["m"]}`, e.admin...)))
	assert.Equal(t, 403, e.do("PUT", e.path("/endpoint"), `{"baseUrl":"https://example.com/v1","serviceToken":"s","models":["m"]}`, e.bob...).Code)
	require.Equal(t, 204, e.do("PUT", e.path("/endpoint"), `{"baseUrl":"https://Example.com/","serviceToken":"counter-secret","models":["org/m1","org/m1","org/m2"]}`, e.admin...).Code)
	rec := e.do("GET", e.path("/endpoint"), "", e.admin...)
	assert.JSONEq(t, `{"baseUrl":"https://example.com/v1","models":["org/m1","org/m2"]}`, rec.Body.String())
	assert.NotContains(t, rec.Body.String(), "counter-secret")

	accessID := e.invite(t, "carol@example.com", e.carol)
	key, _ := e.issueKey(t, accessID, e.carol)
	auth := []string{"Authorization", "Bearer " + key}

	// 모델 목록은 등록한 모델만 준다. 카운터에는 서비스 토큰만 가고 사용자 키는 가지 않는다
	counter.set(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"object":"list","data":[{"id":"org/m1"},{"id":"org/secret"}]}`)
	})
	rec = e.do("GET", "/serving/v1/models", "", auth...)
	require.Equal(t, 200, rec.Code, rec.Body.String())
	assert.JSONEq(t, `{"object":"list","data":[{"id":"org/m1","object":"model","owned_by":"provider"}]}`, rec.Body.String())
	assert.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
	req, _ := counter.last()
	assert.Equal(t, "/v1/models", req.URL.Path)
	assert.Equal(t, "Bearer counter-secret", req.Header.Get("Authorization"))
	assert.Equal(t, "identity", req.Header.Get("Accept-Encoding"))

	// 요청 경로와 중복 모델 필드, 본문 크기
	assert.Equal(t, "SERVING_BAD_REQUEST", relayCode(t, e.do("GET", "/serving/v1/models?x=1", "", auth...)))
	assert.Equal(t, "SERVING_BAD_REQUEST", relayCode(t, e.do("POST", "/serving/v1/chat/completions", `{"model":"org/m1","model":"org/m2"}`, auth...)))
	assert.Equal(t, "SERVING_MODEL_DENIED", relayCode(t, e.do("POST", "/serving/v1/chat/completions", `{"model":"org/secret"}`, auth...)))
	big := `{"model":"org/m1","x":"` + strings.Repeat("a", 1024*1024) + `"}`
	assert.Equal(t, 413, e.do("POST", "/serving/v1/chat/completions", big, auth...).Code)
	text := e.do("POST", "/serving/v1/chat/completions", `{"model":"org/m1"}`, append([]string{"Content-Type", "text/plain"}, auth...)...)
	assert.Equal(t, "SERVING_BAD_REQUEST", relayCode(t, text))

	// JSON 대화: 본문을 그대로 보내고 토큰 수를 적는다
	counter.set(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = io.WriteString(w, `{"id":"c","usage":{"prompt_tokens":7,"completion_tokens":9}}`)
	})
	rec = e.do("POST", "/serving/v1/chat/completions", `{"model":"org/m1","messages":[{"role":"user","content":"hi"}]}`, auth...)
	require.Equal(t, 200, rec.Code, rec.Body.String())
	assert.JSONEq(t, `{"id":"c","usage":{"prompt_tokens":7,"completion_tokens":9}}`, rec.Body.String())
	req, sent := counter.last()
	assert.Equal(t, "/v1/chat/completions", req.URL.Path)
	assert.JSONEq(t, `{"model":"org/m1","messages":[{"role":"user","content":"hi"}]}`, sent)
	lastUsage := func() (string, *int64, *int64, bool, *int32) {
		var outcome string
		var in, out *int64
		var missing bool
		var status *int32
		require.NoError(t, e.pool.QueryRow(t.Context(), `select outcome, input_tokens, output_tokens, usage_missing, http_status from tbl_serving_usage order by started_at desc limit 1`).
			Scan(&outcome, &in, &out, &missing, &status))
		return outcome, in, out, missing, status
	}
	outcome, in, out, missing, status := lastUsage()
	assert.Equal(t, "COMPLETED", outcome)
	assert.Equal(t, int64(7), *in)
	assert.Equal(t, int64(9), *out)
	assert.False(t, missing)
	assert.Equal(t, int32(200), *status)

	// SSE 바이트를 그대로 옮기고 [DONE] 이 있으면 완료
	sse := "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\ndata: {\"usage\":{\"prompt_tokens\":1,\"completion_tokens\":2}}\n\ndata: [DONE]\n\n"
	counter.set(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, sse)
	})
	rec = e.do("POST", "/serving/v1/chat/completions", `{"model":"org/m1","stream":true}`, auth...)
	require.Equal(t, 200, rec.Code)
	assert.Equal(t, sse, rec.Body.String())
	assert.Equal(t, "text/event-stream", rec.Header().Get("Content-Type"))
	assert.Equal(t, "no", rec.Header().Get("X-Accel-Buffering"))
	outcome, in, _, missing, _ = lastUsage()
	assert.Equal(t, "COMPLETED", outcome)
	assert.Equal(t, int64(1), *in)
	assert.False(t, missing)
	// [DONE] 없이 끝나면 INCOMPLETE 이고 사용량이 빠진 것으로 센다
	counter.set(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {}\n\n")
	})
	require.Equal(t, 200, e.do("POST", "/serving/v1/chat/completions", `{"model":"org/m1","stream":true}`, auth...).Code)
	outcome, _, _, missing, _ = lastUsage()
	assert.Equal(t, "INCOMPLETE", outcome)
	assert.True(t, missing)
	// 스트림을 기다리는데 JSON 이 오면 502
	counter.set(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, "{}")
	})
	rec = e.do("POST", "/serving/v1/chat/completions", `{"model":"org/m1","stream":true}`, auth...)
	assert.Equal(t, 502, rec.Code)
	assert.JSONEq(t, `{"error":{"message":"API 중계가 완료되지 않았습니다.","type":"kukie_error","code":"SERVING_UPSTREAM_FAILED"}}`, rec.Body.String())

	// 상위 오류 본문은 내보내지 않고 상태를 나눈다
	for upstream, want := range map[int][2]any{400: {400, "SERVING_UPSTREAM_BAD_REQUEST"}, 401: {502, "SERVING_UPSTREAM_AUTH_FAILED"},
		404: {503, "SERVING_MODEL_UNAVAILABLE"}, 429: {429, "SERVING_UPSTREAM_RATE_LIMITED"}, 500: {502, "SERVING_UPSTREAM_FAILED"},
		302: {502, "SERVING_UPSTREAM_FAILED"}} {
		counter.set(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Location", "https://evil.example.com/")
			w.WriteHeader(upstream)
			_, _ = io.WriteString(w, "secret upstream detail")
		})
		rec := e.do("POST", "/serving/v1/chat/completions", `{"model":"org/m1"}`, auth...)
		assert.Equal(t, want[0], rec.Code, upstream)
		assert.Equal(t, want[1], relayCode(t, rec), upstream)
		assert.NotContains(t, rec.Body.String(), "secret")
		_, _, _, _, status = lastUsage()
		assert.Equal(t, int32(want[0].(int)), *status)
	}

	// 무응답이면 504 TIMEOUT. 키 하나의 동시 상한(1)은 끝나면 돌아온다
	release := make(chan struct{})
	counter.set(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	srv := httptest.NewServer(e.Echo)
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })
	done := make(chan int, 1)
	go func() {
		r, _ := http.NewRequestWithContext(context.Background(), "POST", srv.URL+"/serving/v1/chat/completions", strings.NewReader(`{"model":"org/m1"}`))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+key)
		res, err := http.DefaultClient.Do(r)
		if err != nil {
			done <- 0
			return
		}
		_ = res.Body.Close()
		done <- res.StatusCode
	}()
	time.Sleep(300 * time.Millisecond)
	assert.Equal(t, "SERVING_RELAY_BUSY", relayCode(t, e.do("GET", "/serving/v1/models", "", auth...)))
	assert.Equal(t, 504, <-done)
	outcome, _, _, _, status = lastUsage()
	assert.Equal(t, "TIMEOUT", outcome)
	assert.Equal(t, int32(504), *status)
	counter.set(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[]}`)
	})
	assert.Equal(t, 200, e.do("GET", "/serving/v1/models", "", auth...).Code, "슬롯이 돌아왔다")
}
