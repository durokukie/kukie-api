package app

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// cluster 는 등록 API(5단계) 대신 DB 에 클러스터를 바로 넣는다.
func (a testApp) cluster(t *testing.T, teamID, by uuid.UUID, name, provider, namespace string) string {
	t.Helper()
	id := uuid.Must(uuid.NewV7())
	_, err := a.pool.Exec(t.Context(), `insert into tbl_cluster
		(id, team_id, registered_by, name, provider, api_server, insecure, credential, context_name, default_namespace,
		 fingerprint, status, created_at, updated_at)
		values ($1, $2, $3, $4, $5, 'https://k8s.example.com', false, 'enc', 'ctx', $6, 'fp', 'connected', now(), now())`,
		id, teamID, by, name, provider, namespace)
	require.NoError(t, err)
	return id.String()
}

// session 은 그 클러스터를 쓰는 대화를 하나 넣는다. runStatus 가 있으면 run 도 하나 넣는다.
func (a testApp) session(t *testing.T, clusterID string, userID uuid.UUID, runStatus string) {
	t.Helper()
	sid := uuid.Must(uuid.NewV7())
	_, err := a.pool.Exec(t.Context(), `insert into tbl_chat_session
		(id, user_id, cluster_id, title, context_name, namespace, cluster_fingerprint, visibility, version, created_at, updated_at)
		values ($1, $2, $3, 't', 'ctx', 'default', 'fp', 'private', 0, now(), now())`, sid, userID, clusterID)
	require.NoError(t, err)
	if runStatus == "" {
		return
	}
	_, err = a.pool.Exec(t.Context(), `insert into tbl_chat_run
		(id, session_id, request_id, turn_no, kind, mode, status, started_at, created_at, updated_at)
		values ($1, $2, 'req', 1, 'chat', 'ask', $3, now(), now(), now())`, uuid.Must(uuid.NewV7()), sid, runStatus)
	require.NoError(t, err)
}

// 4단계 끝난 기준: 목록·단건·대화 수·이름 바꾸기·삭제, 권한(남의 팀 404, 멤버는 못 바꿈).
func TestClusterFlow(t *testing.T) {
	a := newTestApp(t, nil)
	adminID, admin := a.user(t, "관리자", "admin@example.com")
	bobID, bob := a.user(t, "Bob", "bob@example.com")
	_, carol := a.user(t, "Carol", "carol@example.com")

	teamID := uuid.MustParse(decode[teamBody](t, a.do("POST", "/teams", `{"name":"Kukie"}`, admin...)).ID)
	otherTeam := uuid.MustParse(decode[teamBody](t, a.do("POST", "/teams", `{"name":"Other"}`, carol...)).ID)
	// Bob 을 MEMBER 로
	inv := decode[map[string]any](t, a.do("POST", "/teams/"+teamID.String()+"/invitations", `{"email":"bob@example.com"}`, admin...))
	require.Equal(t, 204, a.do("POST", "/teams/invitations/"+inv["id"].(string)+"/accept", "", bob...).Code)

	gen := a.cluster(t, teamID, adminID, "dev", "GENERIC", "default")
	eks := a.cluster(t, teamID, adminID, "prod-eks", "EKS", "app")
	foreign := a.cluster(t, otherTeam, adminID, "theirs", "GENERIC", "default")

	// 1. 목록
	rec := a.do("GET", "/clusters", "", bob...)
	require.Equal(t, 200, rec.Code, rec.Body.String())
	list := decode[[]map[string]any](t, rec)
	require.Len(t, list, 2, "남의 팀 클러스터는 안 보인다")
	c := list[0]
	assert.Equal(t, "dev", c["name"])
	assert.Equal(t, "GENERIC", c["provider"])
	assert.Equal(t, "connected", c["status"])
	assert.Equal(t, "ctx", c["context"])
	assert.Equal(t, "default", c["namespace"])
	assert.Nil(t, c["hasGpu"])
	assert.Nil(t, c["accessLevel"])
	assert.NotContains(t, c, "credential", "자격 정보는 내보내지 않는다")
	assert.Len(t, c, 17, "Kotlin ClusterResponse 필드 17개")

	assert.Len(t, decode[[]map[string]any](t, a.do("GET", "/clusters?teamId="+teamID.String(), "", bob...)), 2)
	st, cd := a.errCode("GET", "/clusters?teamId="+otherTeam.String(), "", bob)
	assert.Equal(t, []any{403, "NOT_TEAM_MEMBER"}, []any{st, cd})
	st, _ = a.errCode("GET", "/clusters?teamId=nope", "", bob)
	assert.Equal(t, 400, st)

	// 2. 단건: 남의 팀 것은 없는 것과 같다
	assert.Equal(t, 200, a.do("GET", "/clusters/"+gen, "", bob...).Code)
	for _, id := range []string{foreign, uuid.NewString()} {
		st, cd = a.errCode("GET", "/clusters/"+id, "", bob)
		assert.Equal(t, []any{404, "NOT_FOUND"}, []any{st, cd})
		assert.Equal(t, "존재하지 않는 클러스터입니다.", decode[map[string]string](t, a.do("GET", "/clusters/"+id, "", bob...))["message"])
	}

	// 3. 대화 수·바꾸기·삭제는 관리자만
	st, cd = a.errCode("GET", "/clusters/"+gen+"/conversations/count", "", bob)
	assert.Equal(t, []any{403, "NOT_TEAM_ADMIN"}, []any{st, cd})
	st, cd = a.errCode("PATCH", "/clusters/"+gen, `{"name":"x"}`, bob)
	assert.Equal(t, []any{403, "NOT_TEAM_ADMIN"}, []any{st, cd})

	// 4. 이름·namespace 바꾸기
	rec = a.do("PATCH", "/clusters/"+gen, `{"name":"  dev-2  ","namespace":" team-a "}`, admin...)
	require.Equal(t, 200, rec.Code, rec.Body.String())
	assert.Equal(t, "dev-2", decode[map[string]any](t, rec)["name"])
	assert.Equal(t, "team-a", decode[map[string]any](t, rec)["namespace"])
	for body, want := range map[string]string{
		`{}`:                  "NOTHING_TO_UPDATE",
		`{"namespace":"  "}`:  "NOTHING_TO_UPDATE",
		`{"name":"   "}`:      "BAD_REQUEST",
		`{"name":"prod-eks"}`: "CLUSTER_NAME_TAKEN",
		`{"kubeconfig":"x"}`:  "NOT_IMPLEMENTED",
	} {
		_, cd = a.errCode("PATCH", "/clusters/"+gen, body, admin)
		assert.Equal(t, want, cd, body)
	}
	st, cd = a.errCode("PATCH", "/clusters/"+eks, `{"namespace":"other"}`, admin)
	assert.Equal(t, []any{400, "CLUSTER_PROVIDER_MISMATCH"}, []any{st, cd})
	assert.Equal(t, 200, a.do("PATCH", "/clusters/"+eks, `{"name":"prod"}`, admin...).Code, "EKS 도 이름은 바꿀 수 있다")
	// 같은 주소·namespace 로 맞추면 이미 등록된 것
	st, cd = a.errCode("PATCH", "/clusters/"+gen, `{"namespace":"app"}`, admin)
	assert.Equal(t, []any{409, "CLUSTER_ALREADY_REGISTERED"}, []any{st, cd})

	// 5. 대화가 있으면 삭제를 막고, 끝나지 않은 요청이 있으면 함께 지우기도 막는다
	a.session(t, gen, bobID, "")
	rec = a.do("GET", "/clusters/"+gen+"/conversations/count", "", admin...)
	assert.Equal(t, map[string]any{"count": float64(1)}, decode[map[string]any](t, rec))
	st, cd = a.errCode("DELETE", "/clusters/"+gen, "", admin)
	assert.Equal(t, []any{409, "CLUSTER_IN_USE"}, []any{st, cd})
	a.session(t, gen, bobID, "running")
	st, cd = a.errCode("DELETE", "/clusters/"+gen+"?deleteConversations=true", "", admin)
	assert.Equal(t, []any{409, "CLUSTER_HAS_ACTIVE_RUN"}, []any{st, cd})
	_, err := a.pool.Exec(t.Context(), `update tbl_chat_run set status = 'completed'`)
	require.NoError(t, err)
	assert.Equal(t, 204, a.do("DELETE", "/clusters/"+gen+"?deleteConversations=true", "", admin...).Code)
	var sessions int
	require.NoError(t, a.pool.QueryRow(t.Context(), `select count(*) from tbl_chat_session`).Scan(&sessions))
	assert.Zero(t, sessions)
	st, cd = a.errCode("GET", "/clusters/"+gen, "", admin)
	assert.Equal(t, []any{404, "NOT_FOUND"}, []any{st, cd})

	// 6. EKS 삭제 (고객 EKS 정리는 5단계)
	assert.Equal(t, 204, a.do("DELETE", "/clusters/"+eks, "", admin...).Code)
	assert.Empty(t, decode[[]map[string]any](t, a.do("GET", "/clusters", "", admin...)))
}
