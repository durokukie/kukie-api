package app

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/durokukie/kukie-api/internal/cluster"
	"github.com/durokukie/kukie-api/internal/testsupport"
)

// Kotlin AwsClusterIntegrationTest·ConnectAwsRoleIntegrationTest·AwsInstallIntegrationTest 를 옮긴 것이다.
// Kotlin 은 FakeEksAccessGateway 를 끼우지만, 여기서는 진짜 AWS SDK 호출을 가짜 STS·EKS(testsupport.FakeAWS)로 보내고
// namespace 확인도 가짜 Kubernetes API 에 EKS 토큰으로 진짜로 묻는다.

const (
	awsAccount      = "123456789012"
	awsOtherAccount = "210987654321"
	awsRegion       = "ap-northeast-2"
	eksName         = "prod"
)

type awsEnv struct {
	testApp
	t       *testing.T
	aws     *testsupport.FakeAWS
	kube    *testsupport.FakeKubernetes
	adminID uuid.UUID
	admin   []string
	teamID  string
}

func newAWSEnv(t *testing.T, env map[string]string) *awsEnv {
	fake := testsupport.StartFakeAWS()
	t.Cleanup(fake.Close)
	kube := testsupport.StartFakeKubernetes("unused")
	t.Cleanup(kube.Close)
	all := map[string]string{"CLUSTER_ALLOW_LOCAL": "true", "AWS_ENDPOINT_URL_STS": fake.URL, "AWS_ENDPOINT_URL_EKS": fake.URL}
	for k, v := range env {
		all[k] = v
	}
	a := newTestApp(t, all)
	a.EKS.WithDelays(time.Millisecond, time.Millisecond)
	fake.Do(func(f *testsupport.FakeAWS) {
		f.Clusters[awsRegion] = []testsupport.FakeEKSCluster{{Name: eksName, Status: "ACTIVE", Version: "1.33", Endpoint: kube.URL, CAData: kube.CAData}}
	})
	adminID, admin := a.user(t, "관리자", "admin@example.com")
	teamID := decode[teamBody](t, a.do("POST", "/teams", `{"name":"Kukie"}`, admin...)).ID
	return &awsEnv{testApp: a, t: t, aws: fake, kube: kube, adminID: adminID, admin: admin, teamID: teamID}
}

// member 는 팀에 회원을 하나 넣는다.
func (e *awsEnv) member(name, email, role string) (uuid.UUID, []string) {
	e.t.Helper()
	// 같은 이메일을 두 번 넣지 않게 이메일 앞에 난수를 붙인다
	id, h := e.user(e.t, name, uuid.NewString()[:8]+"-"+email)
	_, err := e.pool.Exec(e.t.Context(), `insert into tbl_team_membership (id, team_id, user_id, role, created_at, updated_at) values ($1, $2, $3, $4, now(), now())`,
		uuid.New(), e.teamID, id, role)
	require.NoError(e.t, err)
	return id, h
}

func (e *awsEnv) json(method, path, body string, h []string) (int, map[string]any) {
	e.t.Helper()
	rec := e.do(method, path, body, h...)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

// start 는 연결을 시작하고 (연결 id, ExternalId) 를 준다.
func (e *awsEnv) start() (string, string) {
	e.t.Helper()
	status, out := e.json("POST", "/clusters/aws/connections", `{"teamId":"`+e.teamID+`"}`, e.admin)
	require.Equal(e.t, 200, status, out)
	return out["id"].(string), out["externalId"].(string)
}

// newConnection 은 Kotlin 시험처럼 저장소에 새 연결(역할 ARN 을 받기 전)을 바로 넣는다.
func (e *awsEnv) newConnection() (string, string) {
	e.t.Helper()
	id := uuid.Must(uuid.NewV7())
	ext := "kukie-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	_, err := e.pool.Exec(e.t.Context(), `insert into tbl_aws_connection (id, team_id, external_id, created_by, created_at, updated_at)
		values ($1, $2, $3, $4, now(), now())`, id, e.teamID, ext, e.adminID)
	require.NoError(e.t, err)
	return id.String(), ext
}

// connect 는 Kotlin 시험의 connect 처럼 저장소에 바로 연결한 상태를 적는다.
func (e *awsEnv) connect(id, account, level string) {
	e.t.Helper()
	_, err := e.pool.Exec(e.t.Context(), `update tbl_aws_connection set account_id = $2, access_level = $3, connected_at = now(),
		last_account_id = null, last_stack_id = null, last_stack_deleted_at = null where id = $1`, id, account, level)
	require.NoError(e.t, err)
}

func roleOf(account, externalID string) string {
	return "arn:aws:iam::" + account + ":role/KukieAccess-" + externalID
}

// saveEKS 는 등록 API 대신 DB 에 EKS 클러스터를 넣는다 (Kotlin saveEks).
func (e *awsEnv) saveEKS(name, account, externalID, clusterName, namespace, level string) uuid.UUID {
	e.t.Helper()
	cipher, err := cluster.NewCipher(testCredentialKey)
	require.NoError(e.t, err)
	cred, err := cipher.Encrypt(map[string]string{"type": "eks", "accountId": account, "externalId": externalID, "region": awsRegion, "clusterName": clusterName})
	require.NoError(e.t, err)
	id := uuid.Must(uuid.NewV7())
	_, err = e.pool.Exec(e.t.Context(), `insert into tbl_cluster
		(id, team_id, registered_by, name, provider, api_server, insecure, credential, context_name, default_namespace,
		 fingerprint, status, access_level, created_at, updated_at)
		values ($1, $2, $3, $4, 'EKS', $5, false, $6, $7, $8, 'fp', 'connected', $9, now(), now())`,
		id, e.teamID, e.adminID, name, "https://"+clusterName+".eks.example.com/"+id.String(), cred, clusterName, namespace, level)
	require.NoError(e.t, err)
	return id
}

func (e *awsEnv) connectionRow(id string) (account, last *string, level string, deletedAt *time.Time) {
	e.t.Helper()
	require.NoError(e.t, e.pool.QueryRow(e.t.Context(), `select account_id, last_account_id, access_level, last_stack_deleted_at from tbl_aws_connection where id = $1`, id).
		Scan(&account, &last, &level, &deletedAt))
	return
}

func TestAWSConnections(t *testing.T) {
	e := newAWSEnv(t, nil)
	_, bob := e.member("Bob", "bob@example.com", "MEMBER")

	t.Run("관리자가 AWS 연결을 시작하면 ExternalId 와 템플릿 받는 경로를 준다", func(t *testing.T) {
		e.aws.TakeAssumed()
		status, out := e.json("POST", "/clusters/aws/connections", `{"teamId":"`+e.teamID+`"}`, e.admin)
		require.Equal(t, 200, status, out)
		ext := out["externalId"].(string)
		assert.Regexp(t, regexp.MustCompile(`^kukie-[0-9a-f]{16}$`), ext)
		assert.Equal(t, "kukie-access-"+ext, out["stackName"])
		assert.Equal(t, "/clusters/aws/connections/"+out["id"].(string)+"/template", out["templatePath"])
		assert.Equal(t, "https://ap-northeast-2.console.aws.amazon.com/cloudformation/home?region=ap-northeast-2#/stacks/create/template", out["createStackUrl"])
		for _, k := range []string{"accountId", "lastAccountId", "accessLevel", "stackConsoleUrl", "stackDeleted"} {
			v, ok := out[k]
			assert.True(t, ok, k)
			assert.Nil(t, v, k)
		}
		var team, by string
		require.NoError(t, e.pool.QueryRow(t.Context(), `select team_id::text, created_by::text from tbl_aws_connection where external_id = $1`, ext).Scan(&team, &by))
		assert.Equal(t, e.teamID, team)
		assert.Equal(t, e.adminID.String(), by)

		_, again := e.json("POST", "/clusters/aws/connections", `{"teamId":"`+e.teamID+`"}`, e.admin)
		assert.Equal(t, ext, again["externalId"], "역할 ARN 을 받기 전에 다시 시작하면 같은 연결을 준다")
	})

	t.Run("구성원은 AWS 연결을 시작하거나 목록을 볼 수 없다", func(t *testing.T) {
		e.aws.TakeAssumed()
		st, code := e.errCode("POST", "/clusters/aws/connections", `{"teamId":"`+e.teamID+`"}`, bob)
		assert.Equal(t, 403, st)
		assert.Equal(t, "NOT_TEAM_ADMIN", code)
		st, code = e.errCode("GET", "/clusters/aws/connections?teamId="+e.teamID, "", bob)
		assert.Equal(t, 403, st)
		assert.Equal(t, "NOT_TEAM_ADMIN", code)
	})

	t.Run("연결된 계정이 있거나 해제한 연결이 있으면 다른 AWS 계정을 연결할 새 ExternalId 를 주고, 목록은 만든 순서다", func(t *testing.T) {
		e.aws.TakeAssumed()
		firstID, first := e.start()
		e.connect(firstID, awsAccount, "limited")
		secondID, second := e.start()
		assert.NotEqual(t, first, second)
		e.connect(secondID, awsOtherAccount, "full")
		st, out := e.json("DELETE", "/clusters/aws/connections/"+secondID, "", e.admin)
		require.Equal(t, 200, st, out)
		_, third := e.start()
		assert.NotEqual(t, second, third)

		rec := e.do("GET", "/clusters/aws/connections?teamId="+e.teamID, "", e.admin...)
		require.Equal(t, 200, rec.Code, rec.Body.String())
		list := decode[[]map[string]any](t, rec)
		require.Len(t, list, 3)
		assert.Equal(t, []any{first, second, third}, []any{list[0]["externalId"], list[1]["externalId"], list[2]["externalId"]})
		assert.Equal(t, awsAccount, list[0]["accountId"])
		assert.Equal(t, "limited", list[0]["accessLevel"])
		assert.Nil(t, list[0]["stackDeleted"], "연결되어 있으면 스택 삭제를 확인하지 않는다")
		assert.Nil(t, list[1]["accountId"])
		assert.Equal(t, awsOtherAccount, list[1]["lastAccountId"])
		assert.Equal(t, false, list[1]["stackDeleted"], "해제한 스택의 역할이 남아 있다")
		assert.Nil(t, list[2]["stackDeleted"], "해제한 적이 없으면 확인하지 않는다")
		assert.Nil(t, list[2]["stackConsoleUrl"])
		assert.Equal(t, []string{roleOf(awsOtherAccount, second)}, e.aws.TakeAssumed(), "해제한 연결만 맡아 본다")
	})

	t.Run("연결을 시작하지 않은 팀의 AWS 연결 목록은 비어 있다", func(t *testing.T) {
		e.aws.TakeAssumed()
		otherTeam := decode[teamBody](t, e.do("POST", "/teams", `{"name":"Other"}`, e.admin...)).ID
		rec := e.do("GET", "/clusters/aws/connections?teamId="+otherTeam, "", e.admin...)
		assert.Equal(t, 200, rec.Code)
		assert.JSONEq(t, `[]`, rec.Body.String())
	})
}

func TestAWSDisconnect(t *testing.T) {
	e := newAWSEnv(t, nil)

	t.Run("관리자가 연결을 해제하면 EKS 마다 access entry 를 한 번씩 지우고 스택 콘솔 주소를 준다", func(t *testing.T) {
		e.aws.TakeAssumed()
		id, ext := e.newConnection()
		e.connect(id, awsAccount, "limited")
		other, otherExt := e.newConnection()
		e.connect(other, awsOtherAccount, "limited")
		e.saveEKS("a", awsAccount, ext, eksName, "web", "limited")
		e.saveEKS("b", awsAccount, ext, eksName, "api", "limited")
		e.saveEKS("c", awsOtherAccount, otherExt, eksName, "web", "limited")
		e.aws.Do(func(f *testsupport.FakeAWS) {
			for _, role := range []string{roleOf(awsAccount, ext), roleOf(awsOtherAccount, otherExt)} {
				f.Entries[eksName] = mapWith(f.Entries[eksName], role)
			}
		})

		st, out := e.json("DELETE", "/clusters/aws/connections/"+id, "", e.admin)
		require.Equal(t, 200, st, out)
		assert.Equal(t, "kukie-access-"+ext, out["stackName"])
		assert.Equal(t, "https://ap-northeast-2.console.aws.amazon.com/cloudformation/home?region=ap-northeast-2#/stacks?filteringText=kukie-access-"+ext+
			"&filteringStatus=active&viewNested=true", out["stackConsoleUrl"], "스택 ARN 을 모르면 스택 이름으로 거른 목록 주소를 준다")
		assert.Equal(t, []string{"DeleteAccessEntry " + eksName}, e.aws.TakeCalls(), "같은 EKS 는 한 번만, 다른 계정의 EKS 는 건드리지 않는다")
		e.aws.Do(func(f *testsupport.FakeAWS) {
			assert.NotContains(t, f.Entries[eksName], roleOf(awsAccount, ext))
			assert.Contains(t, f.Entries[eksName], roleOf(awsOtherAccount, otherExt))
		})
		account, last, _, _ := e.connectionRow(id)
		assert.Nil(t, account)
		assert.Equal(t, awsAccount, *last)
		otherAccount, _, _, _ := e.connectionRow(other)
		assert.Equal(t, awsOtherAccount, *otherAccount)
	})

	t.Run("스택 ARN 이 있으면 그 스택의 정보 화면을 준다", func(t *testing.T) {
		e.aws.TakeAssumed()
		id, ext := e.newConnection()
		e.connect(id, "111111111111", "full")
		stack := "arn:aws:cloudformation:us-west-2:111111111111:stack/kukie-access-" + ext + "/1b2c3d4e-5f60-11ef-8a1b-0a1b2c3d4e5f"
		_, err := e.pool.Exec(t.Context(), `update tbl_aws_connection set stack_id = $2 where id = $1`, id, stack)
		require.NoError(t, err)
		_, out := e.json("DELETE", "/clusters/aws/connections/"+id, "", e.admin)
		assert.Equal(t, "https://us-west-2.console.aws.amazon.com/cloudformation/home?region=us-west-2#/stacks/stackinfo?stackId="+
			strings.NewReplacer(":", "%3A", "/", "%2F").Replace(stack), out["stackConsoleUrl"])
	})

	t.Run("access entry 를 정리하지 못해도 연결은 해제한다", func(t *testing.T) {
		e.aws.TakeAssumed()
		id, ext := e.newConnection()
		e.connect(id, "222222222222", "limited")
		e.saveEKS("d", "222222222222", ext, eksName, "web", "limited")
		e.aws.Do(func(f *testsupport.FakeAWS) { f.DeniedRoles[roleOf("222222222222", ext)] = true })
		st, _ := e.json("DELETE", "/clusters/aws/connections/"+id, "", e.admin)
		assert.Equal(t, 200, st)
		account, _, _, _ := e.connectionRow(id)
		assert.Nil(t, account)
	})

	t.Run("구성원은 연결을 해제할 수 없고 없는 연결은 404", func(t *testing.T) {
		e.aws.TakeAssumed()
		id, _ := e.newConnection()
		_, bob := e.member("Bob", "bob@example.com", "MEMBER")
		st, code := e.errCode("DELETE", "/clusters/aws/connections/"+id, "", bob)
		assert.Equal(t, 403, st)
		assert.Equal(t, "NOT_TEAM_ADMIN", code)
		st, code = e.errCode("DELETE", "/clusters/aws/connections/"+uuid.NewString(), "", e.admin)
		assert.Equal(t, 404, st)
		assert.Equal(t, "AWS_CONNECTION_NOT_STARTED", code)
	})
}

func (e *awsEnv) mustNew() string {
	id, _ := e.newConnection()
	return id
}

func mapWith(m map[string]*testsupport.FakeAccessEntry, role string) map[string]*testsupport.FakeAccessEntry {
	if m == nil {
		m = map[string]*testsupport.FakeAccessEntry{}
	}
	m[role] = &testsupport.FakeAccessEntry{CreatedAt: time.Now().Add(-time.Hour), Policies: map[string][]string{}}
	return m
}

func TestAWSStackDeleted(t *testing.T) {
	e := newAWSEnv(t, nil)
	id, ext := e.start()
	e.connect(id, awsAccount, "limited")
	st, _ := e.json("DELETE", "/clusters/aws/connections/"+id, "", e.admin)
	require.Equal(t, 200, st)
	list := func() map[string]any {
		rec := e.do("GET", "/clusters/aws/connections?teamId="+e.teamID, "", e.admin...)
		require.Equal(t, 200, rec.Code)
		return decode[[]map[string]any](t, rec)[0]
	}
	role := roleOf(awsAccount, ext)

	t.Run("해제한 스택의 역할이 남아 있으면 아직 지우지 않았다고 알리고 지울 스택을 준다", func(t *testing.T) {
		e.aws.TakeAssumed()
		got := list()
		assert.Equal(t, false, got["stackDeleted"])
		assert.Contains(t, got["stackConsoleUrl"], "filteringText=kukie-access-"+ext)
	})

	t.Run("해제한 스택의 역할을 확인하지 못하면 모른다고 알린다", func(t *testing.T) {
		e.aws.TakeAssumed()
		e.aws.Do(func(f *testsupport.FakeAWS) { f.BrokenRoles[role] = true })
		assert.Nil(t, list()["stackDeleted"])
		e.aws.Do(func(f *testsupport.FakeAWS) { delete(f.BrokenRoles, role) })
	})

	t.Run("해제한 스택의 역할이 사라지면 지웠다고 적고 다시 묻지 않는다", func(t *testing.T) {
		e.aws.TakeAssumed()
		e.aws.Do(func(f *testsupport.FakeAWS) { f.DeniedRoles[role] = true })
		e.aws.TakeAssumed()
		assert.Equal(t, true, list()["stackDeleted"])
		_, _, _, deletedAt := e.connectionRow(id)
		assert.NotNil(t, deletedAt)
		assert.Equal(t, true, list()["stackDeleted"])
		assert.Len(t, e.aws.TakeAssumed(), 1, "확인한 뒤에는 AWS 에 다시 묻지 않는다")
	})
}

func TestAWSConnectRole(t *testing.T) {
	e := newAWSEnv(t, nil)
	paste := func(id, body string, h []string) (int, map[string]any) {
		return e.json("POST", "/clusters/aws/connections/"+id+"/role", body, h)
	}
	roleBody := func(role, level string, extra string) string {
		if !strings.Contains(extra, "gpuNodeControl") {
			extra = `,"gpuNodeControl":false` + extra
		}
		return `{"roleArn":"` + role + `","accessLevel":"` + level + `"` + extra + `}`
	}

	t.Run("역할 ARN 을 붙여 넣으면 역할을 맡아 본 뒤 계정과 고른 값을 저장한다", func(t *testing.T) {
		e.aws.TakeAssumed()
		id, ext := e.newConnection()
		st, out := paste(id, roleBody(" "+roleOf(awsAccount, ext)+" ", "full", `,"gpuNodeControl":true,"gpuClusterPattern":"gpu-*"`), e.admin)
		require.Equal(t, 200, st, out)
		assert.Equal(t, awsAccount, out["accountId"])
		assert.Equal(t, "full", out["accessLevel"])
		assert.Contains(t, out["stackConsoleUrl"], "filteringText=kukie-access-"+ext)
		assert.Equal(t, []string{roleOf(awsAccount, ext)}, e.aws.TakeAssumed())
		var gpu bool
		var pattern *string
		require.NoError(t, e.pool.QueryRow(t.Context(), `select gpu_node_control, gpu_cluster_pattern from tbl_aws_connection where id = $1`, id).Scan(&gpu, &pattern))
		assert.True(t, gpu)
		assert.Equal(t, "gpu-*", *pattern)
	})

	t.Run("역할 이름이 이 연결의 ExternalId 와 다르거나 경로가 붙으면 맡아 보지 않는다", func(t *testing.T) {
		e.aws.TakeAssumed()
		id, ext := e.newConnection()
		for _, role := range []string{roleOf(awsAccount, "kukie-0000000000000000"), "arn:aws:iam::" + awsAccount + ":role/path/KukieAccess-" + ext, "nope"} {
			st, out := paste(id, roleBody(role, "limited", ""), e.admin)
			assert.Equal(t, 400, st, role)
			assert.Equal(t, "AWS_ROLE_ARN_MISMATCH", out["code"], role)
		}
		assert.Empty(t, e.aws.TakeAssumed())
	})

	t.Run("역할을 아직 맡을 수 없으면 연결하지 않고 다시 부르면 연결한다", func(t *testing.T) {
		e.aws.TakeAssumed()
		id, ext := e.newConnection()
		role := roleOf("232323232323", ext)
		e.aws.Do(func(f *testsupport.FakeAWS) { f.DeniedRoles[role] = true })
		st, out := paste(id, roleBody(role, "limited", ""), e.admin)
		assert.Equal(t, 400, st)
		assert.Equal(t, "AWS_ROLE_NOT_ASSUMABLE", out["code"])
		account, _, _, _ := e.connectionRow(id)
		assert.Nil(t, account)
		e.aws.Do(func(f *testsupport.FakeAWS) { delete(f.DeniedRoles, role) })
		st, _ = paste(id, roleBody(role, "limited", ""), e.admin)
		assert.Equal(t, 200, st)
	})

	t.Run("다른 계정에 연결했던 연결이거나 팀의 다른 연결이 쓰는 계정이면 맡아 보지 않는다", func(t *testing.T) {
		e.aws.TakeAssumed()
		id, ext := e.newConnection()
		e.connect(id, "333333333333", "full")
		st, out := paste(id, roleBody(roleOf("444444444444", ext), "full", ""), e.admin)
		assert.Equal(t, 409, st)
		assert.Equal(t, "AWS_ACCOUNT_MISMATCH", out["code"])

		other, otherExt := e.newConnection()
		st, out = paste(other, roleBody(roleOf("333333333333", otherExt), "full", ""), e.admin)
		assert.Equal(t, 409, st)
		assert.Equal(t, "AWS_ACCOUNT_ALREADY_CONNECTED", out["code"])
		assert.Empty(t, e.aws.TakeAssumed())
	})

	t.Run("팀 관리자가 아니면 연결할 수 없고 요청 모양이 틀리면 400", func(t *testing.T) {
		e.aws.TakeAssumed()
		id, ext := e.newConnection()
		_, carol := e.member("Carol", "carol@example.com", "MEMBER")
		st, out := paste(id, roleBody(roleOf(awsAccount, ext), "full", ""), carol)
		assert.Equal(t, 403, st)
		assert.Equal(t, "NOT_TEAM_ADMIN", out["code"])
		for body, message := range map[string]string{
			roleBody(" ", "full", ""):                                                    "must not be blank",
			roleBody(strings.Repeat("a", 201), "full", ""):                               "size must be between 0 and 200",
			roleBody("x", "admin", ""):                                                   "잘못된 요청입니다.",
			`{"roleArn":"x","gpuNodeControl":false}`:                                     "잘못된 요청입니다.",
			`{"roleArn":"x","accessLevel":"full"}`:                                       "잘못된 요청입니다.",
			roleBody("x", "full", `,"gpuClusterPattern":"a/b"`):                          `must match "^[-_*?0-9A-Za-z]{0,100}$"`,
			roleBody("x", "full", `,"gpuClusterPattern":"`+strings.Repeat("a", 101)+`"`): `must match "^[-_*?0-9A-Za-z]{0,100}$"`,
		} {
			st, out := paste(id, body, e.admin)
			assert.Equal(t, 400, st, body)
			assert.Equal(t, message, out["message"], body)
		}
	})

	t.Run("해제한 뒤 스택을 다시 만들면 등록해 둔 EKS 마다 옛 access entry 를 지우고 다시 붙인다", func(t *testing.T) {
		e.aws.TakeAssumed()
		id, ext := e.newConnection()
		e.connect(id, "555555555555", "limited")
		a := e.saveEKS("web", "555555555555", ext, eksName, "web", "limited")
		b := e.saveEKS("api", "555555555555", ext, eksName, "api", "limited")
		st, _ := e.json("DELETE", "/clusters/aws/connections/"+id, "", e.admin)
		require.Equal(t, 200, st)
		e.aws.TakeCalls()

		st, out := paste(id, roleBody(roleOf("555555555555", ext), "limited", ""), e.admin)
		require.Equal(t, 200, st, out)
		assert.Equal(t, []string{"CreateAccessEntry prod", "AssociateAccessPolicy prod AmazonEKSEditPolicy [web]",
			"AssociateAccessPolicy prod AmazonEKSEditPolicy [api web]"}, e.aws.TakeCalls(),
			"연결 해제가 이미 지웠으면 지우기는 거부(없음)되고 넘어가 다시 붙인다")
		for _, c := range []uuid.UUID{a, b} {
			var level *string
			var failed *time.Time
			require.NoError(t, e.pool.QueryRow(t.Context(), `select access_level, access_level_failed_at from tbl_cluster where id = $1`, c).Scan(&level, &failed))
			assert.Equal(t, "limited", *level)
			assert.Nil(t, failed)
		}
	})

	t.Run("연결된 연결에 다른 레벨로 다시 붙여 넣으면 등록된 EKS 마다 정책을 바꿔 붙이고, 레벨이 그대로면 건드리지 않는다", func(t *testing.T) {
		e.aws.TakeAssumed()
		id, ext := e.newConnection()
		account := "666666666666"
		st, _ := paste(id, roleBody(roleOf(account, ext), "limited", ""), e.admin)
		require.Equal(t, 200, st)
		c := e.saveEKS("six", account, ext, eksName, "web", "limited")
		e.aws.TakeCalls()

		st, out := paste(id, roleBody(roleOf(account, ext), "full", ""), e.admin)
		require.Equal(t, 200, st, out)
		assert.Equal(t, []string{"CreateAccessEntry prod", "AssociateAccessPolicy prod AmazonEKSClusterAdminPolicy"}, e.aws.TakeCalls())
		var level string
		require.NoError(t, e.pool.QueryRow(t.Context(), `select access_level from tbl_cluster where id = $1`, c).Scan(&level))
		assert.Equal(t, "full", level)

		st, _ = paste(id, roleBody(roleOf(account, ext), "full", ""), e.admin)
		require.Equal(t, 200, st)
		assert.Empty(t, e.aws.TakeCalls(), "레벨이 그대로면 access entry 를 건드리지 않는다")

		// 붙이기가 끝내 거부되면 실패한 때를 남긴다
		e.aws.Do(func(f *testsupport.FakeAWS) { f.DeniedClusters[eksName] = true })
		st, _ = paste(id, roleBody(roleOf(account, ext), "limited", ""), e.admin)
		require.Equal(t, 200, st)
		var failed *time.Time
		require.NoError(t, e.pool.QueryRow(t.Context(), `select access_level, access_level_failed_at from tbl_cluster where id = $1`, c).Scan(&level, &failed))
		assert.Equal(t, "full", level)
		assert.NotNil(t, failed)
		e.aws.Do(func(f *testsupport.FakeAWS) { delete(f.DeniedClusters, eksName) })
	})
}

func TestAWSTemplate(t *testing.T) {
	e := newAWSEnv(t, nil)
	id, ext := e.start()

	t.Run("팀 값을 기본값으로 채운 템플릿 파일을 내려준다", func(t *testing.T) {
		e.aws.TakeAssumed()
		rec := e.do("GET", "/clusters/aws/connections/"+id+"/template", "", e.admin...)
		require.Equal(t, 200, rec.Code, rec.Body.String())
		assert.Equal(t, "application/yaml;charset=UTF-8", rec.Header().Get("Content-Type"))
		assert.Equal(t, `attachment; filename="kukie-access-`+ext+`.yaml"`, rec.Header().Get("Content-Disposition"))
		body := rec.Body.String()
		assert.Contains(t, body, "  KukieIssuerUrl:\n    Type: String\n    Default: \"http://localhost:5173/oidc/"+e.teamID+"\"\n")
		assert.Contains(t, body, "  KukieSubject:\n    Type: String\n    Default: \"kukie:team:"+e.teamID+"\"\n")
		assert.Contains(t, body, "  ExternalId:\n    Type: String\n    Default: \""+ext+"\"\n")
		assert.Contains(t, body, "  AccessLevel:\n    Type: String\n    Default: \"full\"\n", "고른 값을 주지 않으면 템플릿 기본값 그대로")
	})

	t.Run("템플릿 내려받기에 고른 값을 주면 그 값도 기본값으로 채운다", func(t *testing.T) {
		e.aws.TakeAssumed()
		rec := e.do("GET", "/clusters/aws/connections/"+id+"/template?accessLevel=limited&allowedNamespaces=ml", "", e.admin...)
		require.Equal(t, 200, rec.Code)
		body := rec.Body.String()
		assert.Contains(t, body, "  AccessLevel:\n    Type: String\n    Default: \"limited\"\n")
		assert.Contains(t, body, "  AllowedNamespaces:\n    Type: String\n    Default: \"ml\"\n")
		assert.Contains(t, body, "  GpuNodeControl:\n    Type: String\n    Default: \"false\"\n")
	})

	t.Run("템플릿 내려받기에 잘못된 값을 주면 받지 않는다", func(t *testing.T) {
		e.aws.TakeAssumed()
		for query, message := range map[string]string{
			"accessLevel=admin":                           "권한 레벨은 full 또는 limited 여야 합니다.",
			"accessLevel=full&gpuNodeControl=true":        "GPU 노드 조작을 켜면 GPU 클러스터 패턴을 적어야 합니다.",
			"accessLevel=limited&allowedNamespaces=a%22b": "네임스페이스는 소문자·숫자·하이픈으로 된 이름이고 끝에만 * 를 붙일 수 있습니다.",
			"accessLevel=full&gpuClusterPattern=a%2Fb":    "GPU 클러스터 패턴은 100자 이하의 영문·숫자·-·_·*·? 여야 합니다.",
		} {
			st, out := e.json("GET", "/clusters/aws/connections/"+id+"/template?"+query, "", e.admin)
			assert.Equal(t, 400, st, query)
			assert.Equal(t, message, out["message"], query)
		}
	})

	t.Run("팀 관리자가 아니면 템플릿을 받을 수 없다", func(t *testing.T) {
		e.aws.TakeAssumed()
		_, bob := e.member("Bob", "bob@example.com", "MEMBER")
		st, code := e.errCode("GET", "/clusters/aws/connections/"+id+"/template", "", bob)
		assert.Equal(t, 403, st)
		assert.Equal(t, "NOT_TEAM_ADMIN", code)
	})
}

func TestAWSInstall(t *testing.T) {
	e := newAWSEnv(t, nil)
	issue := func(id, body string, h []string) (int, map[string]any) {
		return e.json("POST", "/clusters/aws/connections/"+id+"/install-code", body, h)
	}
	code := func(id, body string) string {
		st, out := issue(id, body, e.admin)
		require.Equal(t, 200, st, out)
		return out["code"].(string)
	}
	complete := func(code, account string) (int, string) {
		rec := e.do("POST", "/aws/install/"+code+"/complete", `{"accountId":"`+account+`"}`)
		if rec.Code < 500 {
			assert.Equal(t, "text/plain;charset=UTF-8", rec.Header().Get("Content-Type"))
		}
		return rec.Code, rec.Body.String()
	}

	t.Run("연결 명령을 만들면 코드와 CloudShell 한 줄 명령과 만료 시각을 준다", func(t *testing.T) {
		e.aws.TakeAssumed()
		id, ext := e.newConnection()
		before := time.Now()
		st, out := issue(id, `{"accessLevel":"full"}`, e.admin)
		require.Equal(t, 200, st, out)
		c := out["code"].(string)
		assert.Regexp(t, regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`), c)
		stack := "kukie-access-" + ext
		base := "http://localhost:5173/api/aws/install/" + c
		assert.Equal(t, stack, out["stackName"])
		assert.Equal(t, "https://ap-northeast-2.console.aws.amazon.com/cloudshell/home?region=ap-northeast-2", out["cloudShellUrl"])
		assert.Equal(t, "curl -fsS -o "+stack+".yaml '"+base+"/template'"+
			" && aws cloudformation deploy --region ap-northeast-2 --stack-name "+stack+" --template-file "+stack+".yaml"+
			" --capabilities CAPABILITY_NAMED_IAM --no-fail-on-empty-changeset"+
			" && curl -sS --fail-with-body --retry 12 --retry-delay 5 -H 'Content-Type: application/json'"+
			` -d "{\"accountId\":\"$(aws sts get-caller-identity --query Account --output text)\"}" '`+base+"/complete'", out["command"])
		expires, err := time.Parse(time.RFC3339Nano, out["expiresAt"].(string))
		require.NoError(t, err)
		assert.InDelta(t, 3600, expires.Sub(before).Seconds(), 10)
		// 저장소에는 코드 원문이 없고 해시만 1시간 동안 있다
		assert.Zero(t, e.rdb.Exists(t.Context(), "aws-install-code:"+c).Val())
		ttl := e.rdb.TTL(t.Context(), "aws-install-code:"+cluster.HashInstallCode(c)).Val()
		assert.Greater(t, ttl, 3500*time.Second)
		assert.Equal(t, cluster.HashInstallCode(c), e.rdb.Get(t.Context(), "aws-install-code:connection:"+id).Val())
	})

	t.Run("GPU 노드 조작을 켜고 클러스터 패턴을 비우거나 값이 틀리면 명령을 만들지 않는다", func(t *testing.T) {
		e.aws.TakeAssumed()
		id, _ := e.newConnection()
		for body, message := range map[string]string{
			`{"accessLevel":"full","gpuNodeControl":true}`:                         "GPU 노드 조작을 켜면 GPU 클러스터 패턴을 적어야 합니다.",
			`{"accessLevel":"full","gpuNodeControl":true,"gpuClusterPattern":" "}`: "GPU 클러스터 패턴은 100자 이하의 영문·숫자·-·_·*·? 여야 합니다.",
			`{"accessLevel":"limited","allowedNamespaces":"Kukie"}`:                "네임스페이스는 소문자·숫자·하이픈으로 된 이름이고 끝에만 * 를 붙일 수 있습니다.",
			`{"accessLevel":"full","gpuClusterPattern":"a/b"}`:                     "GPU 클러스터 패턴은 100자 이하의 영문·숫자·-·_·*·? 여야 합니다.",
			`{"accessLevel":"admin"}`:                                              "잘못된 요청입니다.",
		} {
			st, out := issue(id, body, e.admin)
			assert.Equal(t, 400, st, body)
			assert.Equal(t, message, out["message"], body)
		}
	})

	t.Run("팀 관리자가 아니면 연결 명령을 만들 수 없다", func(t *testing.T) {
		e.aws.TakeAssumed()
		id, _ := e.newConnection()
		_, bob := e.member("Bob", "bob@example.com", "MEMBER")
		st, _ := issue(id, `{"accessLevel":"full"}`, bob)
		assert.Equal(t, 403, st)
	})

	t.Run("로그인 없이 코드로 받은 템플릿에는 고른 값까지 모두 기본값으로 들어 있고, 받아도 코드는 남는다", func(t *testing.T) {
		e.aws.TakeAssumed()
		id, ext := e.newConnection()
		c := code(id, `{"accessLevel":"limited","allowedNamespaces":"team-*","gpuNodeControl":true,"gpuClusterPattern":"gpu-*"}`)
		rec := e.do("GET", "/aws/install/"+c+"/template", "")
		require.Equal(t, 200, rec.Code, rec.Body.String())
		assert.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
		assert.Equal(t, "application/yaml;charset=UTF-8", rec.Header().Get("Content-Type"))
		body := rec.Body.String()
		assert.Contains(t, body, "  KukieIssuerUrl:\n    Type: String\n    Default: \"http://localhost:5173/oidc/"+e.teamID+"\"\n")
		assert.Contains(t, body, "  ExternalId:\n    Type: String\n    Default: \""+ext+"\"\n")
		assert.Contains(t, body, "  AccessLevel:\n    Type: String\n    Default: \"limited\"\n")
		assert.Contains(t, body, "  AllowedNamespaces:\n    Type: String\n    Default: \"team-*\"\n")
		assert.Contains(t, body, "  GpuNodeControl:\n    Type: String\n    Default: \"true\"\n")
		assert.Contains(t, body, "    Default: \"gpu-*\"\n    MaxLength: 100\n")
		assert.Contains(t, body, "  RoleArn:\n")
		assert.Equal(t, 200, e.do("GET", "/aws/install/"+c+"/template", "").Code)

		empty := code(id, `{"accessLevel":"full"}`)
		body = e.do("GET", "/aws/install/"+empty+"/template", "").Body.String()
		assert.Contains(t, body, "  AllowedNamespaces:\n    Type: String\n    Default: \"kukie-*\"\n")
		assert.Contains(t, body, "    Default: \"\"\n    MaxLength: 100\n", "GPU 클러스터 패턴을 적지 않으면 템플릿의 빈 기본값 그대로다")
	})

	t.Run("없거나 만료된 코드로는 템플릿을 받을 수 없고 한 줄 글로 알린다, 명령을 다시 만들면 앞 코드는 못 쓴다", func(t *testing.T) {
		e.aws.TakeAssumed()
		id, _ := e.newConnection()
		first := code(id, `{"accessLevel":"full"}`)
		second := code(id, `{"accessLevel":"limited"}`)
		require.NotEqual(t, first, second)
		expired := code(e.mustNew(), `{"accessLevel":"full"}`)
		e.rdb.Del(t.Context(), "aws-install-code:"+cluster.HashInstallCode(expired))
		for _, wrong := range []string{first, expired, cluster.NewInstallCode(), "short"} {
			rec := e.do("GET", "/aws/install/"+wrong+"/template", "")
			assert.Equal(t, 404, rec.Code, wrong)
			assert.Equal(t, "text/plain;charset=UTF-8", rec.Header().Get("Content-Type"))
			assert.Equal(t, "Kukie: 연결 코드가 없거나 만료되었습니다. Kukie 화면에서 명령을 다시 만들어 주세요. (AWS_INSTALL_CODE_NOT_FOUND)\n", rec.Body.String())
		}
		st, _ := complete(first, awsAccount)
		assert.Equal(t, 404, st)
		assert.Equal(t, 200, e.do("GET", "/aws/install/"+second+"/template", "").Code)
		assert.Empty(t, e.aws.TakeAssumed())
	})

	t.Run("계정 번호를 알리면 역할 붙여 넣기처럼 역할을 맡아 보고 고른 값으로 연결한 뒤 코드를 지운다", func(t *testing.T) {
		e.aws.TakeAssumed()
		id, ext := e.newConnection()
		c := code(id, `{"accessLevel":"full","gpuNodeControl":true,"gpuClusterPattern":"de*"}`)
		st, text := complete(c, "777777777777")
		require.Equal(t, 200, st, text)
		assert.Equal(t, "Kukie: AWS 계정 777777777777 을(를) 연결했습니다. Kukie 화면으로 돌아가 EKS 클러스터를 고르세요.\n", text)
		assert.Equal(t, []string{roleOf("777777777777", ext)}, e.aws.TakeAssumed())
		account, _, level, _ := e.connectionRow(id)
		assert.Equal(t, "777777777777", *account)
		assert.Equal(t, "full", level)
		st, _ = complete(c, "777777777777")
		assert.Equal(t, 404, st, "코드는 한 번만 쓴다")
		assert.Equal(t, 404, e.do("GET", "/aws/install/"+c+"/template", "").Code)
		assert.Zero(t, e.rdb.Exists(t.Context(), "aws-install-code:connection:"+id).Val())
	})

	t.Run("해제한 뒤 다시 연결하면 등록해 둔 EKS 의 access entry 를 다시 붙인다", func(t *testing.T) {
		e.aws.TakeAssumed()
		id, ext := e.newConnection()
		e.connect(id, "888888888888", "limited")
		e.saveEKS("eight", "888888888888", ext, eksName, "kukie-app", "limited")
		st, _ := e.json("DELETE", "/clusters/aws/connections/"+id, "", e.admin)
		require.Equal(t, 200, st)
		e.aws.TakeCalls()
		st, text := complete(code(id, `{"accessLevel":"limited"}`), "888888888888")
		require.Equal(t, 200, st, text)
		assert.Equal(t, []string{"CreateAccessEntry prod", "AssociateAccessPolicy prod AmazonEKSEditPolicy [kukie-app]"}, e.aws.TakeCalls())
	})

	t.Run("방금 만든 역할을 아직 맡을 수 없으면 503 으로 다시 부르게 하고 코드는 남긴다", func(t *testing.T) {
		e.aws.TakeAssumed()
		id, ext := e.newConnection()
		c := code(id, `{"accessLevel":"limited"}`)
		role := roleOf("999999999999", ext)
		e.aws.Do(func(f *testsupport.FakeAWS) { f.DeniedRoles[role] = true })
		st, text := complete(c, "999999999999")
		assert.Equal(t, 503, st)
		assert.Equal(t, "Kukie: 방금 만든 역할을 아직 맡을 수 없습니다. 역할이 AWS 에 퍼지는 데 몇 초 걸립니다. 계속 실패하면 스택이 만들어졌는지 확인해 주세요. (AWS_ROLE_NOT_ASSUMABLE)\n", text)
		e.aws.Do(func(f *testsupport.FakeAWS) { delete(f.DeniedRoles, role) })
		st, _ = complete(c, "999999999999")
		assert.Equal(t, 200, st)
		_, _, level, _ := e.connectionRow(id)
		assert.Equal(t, "limited", level)
	})

	t.Run("다른 계정에 연결했던 연결이면 맡아 보지 않는다", func(t *testing.T) {
		e.aws.TakeAssumed()
		id, _ := e.newConnection()
		e.connect(id, "101010101010", "full")
		c := code(id, `{"accessLevel":"full"}`)
		e.aws.TakeAssumed()
		st, text := complete(c, "202020202020")
		assert.Equal(t, 409, st)
		assert.Contains(t, text, "(AWS_ACCOUNT_MISMATCH)")
		assert.Empty(t, e.aws.TakeAssumed())
	})

	t.Run("코드를 만든 사람이 더는 팀 관리자가 아니면 연결하지 않는다", func(t *testing.T) {
		e.aws.TakeAssumed()
		// 팀에 다른 관리자가 남아 있다
		e.member("Dan", "dan@example.com", "ADMIN")
		c := code(e.mustNew(), `{"accessLevel":"full"}`)
		_, err := e.pool.Exec(t.Context(), `update tbl_team_membership set role = 'MEMBER' where team_id = $1 and user_id = $2`, e.teamID, e.adminID)
		require.NoError(t, err)
		t.Cleanup(func() {
			_, _ = e.pool.Exec(context.Background(), `update tbl_team_membership set role = 'ADMIN' where team_id = $1 and user_id = $2`, e.teamID, e.adminID)
		})
		st, text := complete(c, "303030303030")
		assert.Equal(t, 403, st)
		assert.Contains(t, text, "(NOT_TEAM_ADMIN)")
		assert.Empty(t, e.aws.TakeAssumed())
	})

	t.Run("계정 번호가 12자리 숫자가 아니면 받지 않는다", func(t *testing.T) {
		e.aws.TakeAssumed()
		c := code(e.mustNew(), `{"accessLevel":"full"}`)
		for body, text := range map[string]string{
			`{"accountId":"12345"}`:        "Kukie: accountId 는 12자리 숫자여야 합니다. (BAD_REQUEST)\n",
			`{"accountId":"12345678901a"}`: "Kukie: accountId 는 12자리 숫자여야 합니다. (BAD_REQUEST)\n",
			`{}`:                           "Kukie: accountId 가 필요합니다. (BAD_REQUEST)\n",
			`nope`:                         "Kukie: 잘못된 요청입니다. (BAD_REQUEST)\n",
		} {
			rec := e.do("POST", "/aws/install/"+c+"/complete", body)
			assert.Equal(t, 400, rec.Code, body)
			assert.Equal(t, "text/plain;charset=UTF-8", rec.Header().Get("Content-Type"))
			assert.Equal(t, text, rec.Body.String(), body)
		}
		assert.Empty(t, e.aws.TakeAssumed())
	})

	t.Run("한 코드로 너무 많이 시도하면 더 맡아 보지 않는다", func(t *testing.T) {
		e.aws.TakeAssumed()
		c := code(e.mustNew(), `{"accessLevel":"full"}`)
		e.rdb.Set(t.Context(), "aws-install-code:attempts:"+cluster.HashInstallCode(c), "60", time.Hour)
		st, text := complete(c, "404040404040")
		assert.Equal(t, 429, st)
		assert.Contains(t, text, "(AWS_INSTALL_TOO_MANY_ATTEMPTS)")
		assert.Empty(t, e.aws.TakeAssumed())
	})
}

func TestEKSCandidates(t *testing.T) {
	e := newAWSEnv(t, nil)
	id, ext := e.newConnection()
	candidates := func(body string, h []string) (int, string) {
		rec := e.do("POST", "/clusters/aws/candidates", body, h...)
		return rec.Code, rec.Body.String()
	}
	body := func(conn, account string) string {
		return `{"connectionId":"` + conn + `","accountId":"` + account + `"}`
	}

	t.Run("연결을 시작한 팀은 설정된 리전의 EKS 클러스터를 본다", func(t *testing.T) {
		e.aws.TakeAssumed()
		st, out := candidates(body(id, awsAccount), e.admin)
		require.Equal(t, 200, st, out)
		assert.JSONEq(t, `[{"name":"prod","region":"ap-northeast-2","status":"ACTIVE","version":"1.33"}]`, out)
		assert.Equal(t, []string{roleOf(awsAccount, ext)}, e.aws.TakeAssumed())
	})

	t.Run("없는 연결·다른 계정·다른 팀·구성원·모양 틀린 계정은 AWS 를 부르지 않고 거절한다", func(t *testing.T) {
		e.aws.TakeAssumed()
		st, code := e.errCode("POST", "/clusters/aws/candidates", body(uuid.NewString(), awsAccount), e.admin)
		assert.Equal(t, [2]any{404, "AWS_CONNECTION_NOT_STARTED"}, [2]any{st, code})

		connected, _ := e.newConnection()
		e.connect(connected, "121212121212", "limited")
		st, code = e.errCode("POST", "/clusters/aws/candidates", body(connected, awsOtherAccount), e.admin)
		assert.Equal(t, [2]any{409, "AWS_ACCOUNT_MISMATCH"}, [2]any{st, code})

		_, stranger := e.user(t, "Stranger", "stranger@example.com")
		st, code = e.errCode("POST", "/clusters/aws/candidates", body(id, awsAccount), stranger)
		assert.Equal(t, [2]any{403, "NOT_TEAM_MEMBER"}, [2]any{st, code})

		_, bob := e.member("Bob", "bob@example.com", "MEMBER")
		st, code = e.errCode("POST", "/clusters/aws/candidates", body(id, awsAccount), bob)
		assert.Equal(t, [2]any{403, "NOT_TEAM_ADMIN"}, [2]any{st, code})

		st, out := e.json("POST", "/clusters/aws/candidates", body(id, "12345"), e.admin)
		assert.Equal(t, 400, st)
		assert.Equal(t, `must match "\d{12}"`, out["message"])
		assert.Empty(t, e.aws.TakeAssumed())
	})

	t.Run("고객 계정의 역할을 맡지 못하면 알려 준다", func(t *testing.T) {
		e.aws.TakeAssumed()
		e.aws.Do(func(f *testsupport.FakeAWS) { f.DeniedRoles[roleOf("131313131313", ext)] = true })
		st, code := e.errCode("POST", "/clusters/aws/candidates", body(id, "131313131313"), e.admin)
		assert.Equal(t, [2]any{400, "AWS_ROLE_NOT_ASSUMABLE"}, [2]any{st, code})
	})
}

func TestRegisterEKS(t *testing.T) {
	e := newAWSEnv(t, nil)
	register := func(conn, account, namespace, name string, h []string) (int, map[string]any) {
		return e.json("POST", "/clusters/aws", fmt.Sprintf(`{"connectionId":"%s","accountId":"%s","region":"%s","clusterName":"%s","namespace":"%s","name":"%s"}`,
			conn, account, awsRegion, eksName, namespace, name), h)
	}
	entry := func(role string) *testsupport.FakeAccessEntry {
		var out *testsupport.FakeAccessEntry
		e.aws.Do(func(f *testsupport.FakeAWS) {
			if en := f.Entries[eksName][role]; en != nil {
				copied := *en
				out = &copied
			}
		})
		return out
	}

	t.Run("관리자는 EKS 클러스터를 등록하고 자격증명 대신 연결 정보를 암호화해 둔다", func(t *testing.T) {
		e.aws.TakeAssumed()
		id, ext := e.newConnection()
		st, out := register(id, awsAccount, " kukie-demo ", " 운영 EKS ", e.admin)
		require.Equal(t, 201, st, out)
		assert.Equal(t, e.teamID, out["teamId"])
		assert.Equal(t, e.adminID.String(), out["registeredBy"])
		assert.Equal(t, "운영 EKS", out["name"])
		assert.Equal(t, "EKS", out["provider"])
		assert.Equal(t, e.kube.URL, out["apiServer"])
		assert.Equal(t, eksName, out["context"])
		assert.Equal(t, "kukie-demo", out["namespace"])
		assert.Equal(t, "disconnected", out["status"])
		assert.Equal(t, false, out["insecure"])
		assert.Equal(t, "limited", out["accessLevel"])
		assert.Nil(t, out["accessLevelFailedAt"])
		ca := e.kube.CAData
		assert.Equal(t, cluster.Fingerprint(e.kube.URL, &ca), out["fingerprint"])
		assert.Len(t, out, 17)
		raw, _ := json.Marshal(out)
		assert.NotContains(t, string(raw), ext)

		en := entry(roleOf(awsAccount, ext))
		require.NotNil(t, en)
		assert.Equal(t, []string{"kukie-gpu-reader"}, en.Groups)
		assert.Equal(t, map[string][]string{"arn:aws:eks::aws:cluster-access-policy/AmazonEKSEditPolicy": {"kukie-demo"}}, en.Policies)
		assert.Positive(t, e.kube.EKSCalls(), "namespace 를 EKS 토큰으로 확인했다")

		var credential string
		require.NoError(t, e.pool.QueryRow(t.Context(), `select credential from tbl_cluster where id = $1`, out["id"]).Scan(&credential))
		cipher, _ := cluster.NewCipher(testCredentialKey)
		stored, err := cipher.Decrypt(credential)
		require.NoError(t, err)
		assert.Equal(t, map[string]string{"type": "eks", "accountId": awsAccount, "externalId": ext, "region": awsRegion, "clusterName": eksName}, stored)

		st, again := register(id, awsAccount, "kukie-demo", "다른 이름", e.admin)
		assert.Equal(t, [2]any{409, "CLUSTER_ALREADY_REGISTERED"}, [2]any{st, again["code"]})
		st, again = register(id, awsAccount, "kukie-other", "운영 EKS", e.admin)
		assert.Equal(t, [2]any{409, "CLUSTER_NAME_TAKEN"}, [2]any{st, again["code"]})
	})

	t.Run("전체 권한으로 연결한 계정의 EKS 는 클러스터 관리자 정책으로 등록한다", func(t *testing.T) {
		e.aws.TakeAssumed()
		id, ext := e.newConnection()
		e.connect(id, "141414141414", "full")
		e.aws.Do(func(f *testsupport.FakeAWS) { f.NoGroups = true })
		defer e.aws.Do(func(f *testsupport.FakeAWS) { f.NoGroups = false })
		st, out := register(id, "141414141414", "kukie-full", "전체", e.admin)
		require.Equal(t, 201, st, out)
		assert.Equal(t, "full", out["accessLevel"])
		en := entry(roleOf("141414141414", ext))
		assert.Empty(t, en.Groups, "GPU 읽기를 켜지 않은 역할이면 그룹 없이 만든다")
		assert.Equal(t, map[string][]string{"arn:aws:eks::aws:cluster-access-policy/AmazonEKSClusterAdminPolicy": nil}, en.Policies)
	})

	t.Run("연결된 계정과 다른 계정, 패턴·시스템 namespace, 설정하지 않은 리전, 없는 연결은 고객 계정을 건드리지 않고 거부한다", func(t *testing.T) {
		e.aws.TakeAssumed()
		id, _ := e.newConnection()
		e.connect(id, "151515151515", "limited")
		st, out := register(id, awsOtherAccount, "kukie-demo", "x", e.admin)
		assert.Equal(t, [2]any{409, "AWS_ACCOUNT_MISMATCH"}, [2]any{st, out["code"]})
		for _, ns := range []string{"kukie-*", "kukie-?", "kube-system", "Kukie", "-kukie", strings.Repeat("a", 64)} {
			st, out = register(id, "151515151515", ns, "x", e.admin)
			assert.Equal(t, [2]any{400, "INVALID_NAMESPACE"}, [2]any{st, out["code"]}, ns)
		}
		st, out = e.json("POST", "/clusters/aws", `{"connectionId":"`+id+`","accountId":"151515151515","region":"us-east-1","clusterName":"prod","namespace":"web","name":"x"}`, e.admin)
		assert.Equal(t, [2]any{400, "AWS_REGION_NOT_SUPPORTED"}, [2]any{st, out["code"]})
		st, out = register(uuid.NewString(), "151515151515", "web", "x", e.admin)
		assert.Equal(t, [2]any{404, "AWS_CONNECTION_NOT_STARTED"}, [2]any{st, out["code"]})
		_, bob := e.member("Bob", "bob@example.com", "MEMBER")
		st, out = register(id, "151515151515", "web", "x", bob)
		assert.Equal(t, [2]any{403, "NOT_TEAM_ADMIN"}, [2]any{st, out["code"]})
		assert.Empty(t, e.aws.TakeAssumed())
	})

	t.Run("요청 모양이 틀리면 칸 순서대로 처음 걸린 문구를 준다", func(t *testing.T) {
		e.aws.TakeAssumed()
		id, _ := e.newConnection()
		for fields, message := range map[string]string{
			`"accountId":"1","region":"r","clusterName":"c","namespace":"n","name":"x"`:                                           `must match "\d{12}"`,
			`"accountId":"123456789012","region":" ","clusterName":"c","namespace":"n","name":"x"`:                                "must not be blank",
			`"accountId":"123456789012","region":"r","clusterName":"-c","namespace":"n","name":"x"`:                               `must match "[0-9A-Za-z][A-Za-z0-9_-]*"`,
			`"accountId":"123456789012","region":"r","clusterName":"` + strings.Repeat("c", 101) + `","namespace":"n","name":"x"`: "size must be between 0 and 100",
			`"accountId":"123456789012","region":"r","clusterName":"c","namespace":"n","name":"` + strings.Repeat("x", 101) + `"`: "size must be between 0 and 100",
		} {
			st, out := e.json("POST", "/clusters/aws", `{"connectionId":"`+id+`",`+fields+`}`, e.admin)
			assert.Equal(t, 400, st, fields)
			assert.Equal(t, message, out["message"], fields)
		}
	})

	t.Run("제한된 권한의 계정에서 namespace 를 붙이지 못하면 AllowedNamespaces 를 확인하라고 알리고, 전체 권한이면 스택을 확인하라고 알린다", func(t *testing.T) {
		e.aws.TakeAssumed()
		id, ext := e.newConnection()
		e.aws.Do(func(f *testsupport.FakeAWS) { f.DeniedNamespaces["payments"] = true })
		st, out := register(id, "161616161616", "payments", "결제", e.admin)
		assert.Equal(t, [2]any{403, "EKS_NAMESPACE_NOT_ALLOWED"}, [2]any{st, out["code"]})
		assert.Contains(t, out["message"], "AllowedNamespaces")
		assert.Nil(t, entry(roleOf("161616161616", ext)), "이번 호출이 만든 entry 는 지운다")

		full, fullExt := e.newConnection()
		e.connect(full, "171717171717", "full")
		e.aws.Do(func(f *testsupport.FakeAWS) { f.DeniedClusters[eksName] = true })
		st, out = register(full, "171717171717", "web", "전체 거부", e.admin)
		assert.Equal(t, [2]any{403, "EKS_ACCESS_DENIED"}, [2]any{st, out["code"]})
		assert.Nil(t, entry(roleOf("171717171717", fullExt)))
		e.aws.Do(func(f *testsupport.FakeAWS) { delete(f.DeniedClusters, eksName) })
	})

	t.Run("클러스터에 없는 namespace 면 등록하지 않고 붙인 권한을 거둔다", func(t *testing.T) {
		e.aws.TakeAssumed()
		id, ext := e.newConnection()
		st, _ := register(id, "181818181818", "kukie-app", "앱", e.admin)
		require.Equal(t, 201, st)
		e.kube.SetNamespaceStatus("kukie-typo", 404)
		e.aws.TakeCalls()
		st, out := register(id, "181818181818", "kukie-typo", "오타", e.admin)
		assert.Equal(t, 400, st)
		assert.Equal(t, "NAMESPACE_NOT_FOUND", out["code"])
		assert.Equal(t, "클러스터에서 kukie-typo 네임스페이스를 찾지 못했습니다(없거나 아직 준비 중입니다). 없다면 kubectl create namespace kukie-typo 로 만들어 주세요.", out["message"])
		assert.Equal(t, []string{"AssociateAccessPolicy prod AmazonEKSEditPolicy [kukie-app kukie-typo]", "AssociateAccessPolicy prod AmazonEKSEditPolicy [kukie-app]"},
			e.aws.TakeCalls(), "먼저 등록한 namespace 만 남긴다")
		assert.Equal(t, map[string][]string{"arn:aws:eks::aws:cluster-access-policy/AmazonEKSEditPolicy": {"kukie-app"}}, entry(roleOf("181818181818", ext)).Policies)
	})

	t.Run("붙인 권한이 아직 퍼지지 않았으면 권한을 남긴 채 등록하지 않고 다시 부르면 등록한다", func(t *testing.T) {
		e.aws.TakeAssumed()
		id, ext := e.newConnection()
		e.kube.SetNamespaceStatus("slow", 403)
		st, out := register(id, "191919191919", "slow", "느림", e.admin)
		assert.Equal(t, [2]any{409, "NAMESPACE_GRANT_PENDING"}, [2]any{st, out["code"]})
		assert.NotNil(t, entry(roleOf("191919191919", ext)))
		e.kube.SetNamespaceStatus("slow", 200)
		st, _ = register(id, "191919191919", "slow", "느림", e.admin)
		assert.Equal(t, 201, st)
	})

	t.Run("권한 대기 뒤에도 인증이 안 되는 옛 entry 면 지우고 다시 만들어 같은 EKS 의 다른 namespace 까지 다시 붙인 뒤 등록한다", func(t *testing.T) {
		e.aws.TakeAssumed()
		id, ext := e.newConnection()
		account := "202020202021"
		e.connect(id, account, "limited")
		e.saveEKS("old", account, ext, eksName, "kukie-old", "limited")
		role := roleOf(account, ext)
		e.aws.Do(func(f *testsupport.FakeAWS) {
			f.Entries[eksName] = mapWith(f.Entries[eksName], role)
			f.Entries[eksName][role] = &testsupport.FakeAccessEntry{CreatedAt: time.Now().Add(-time.Hour),
				Policies: map[string][]string{"arn:aws:eks::aws:cluster-access-policy/AmazonEKSEditPolicy": {"kukie-old"}}}
		})
		e.kube.SetNamespaceStatus("stale", 401)
		e.aws.TakeCalls()
		// 옛 entry 를 다시 만들어도 인증이 안 되면 안내하고, 다시 불러도 퍼지는 동안(막 만든 entry)은 또 지우지 않는다
		st, out := register(id, account, "stale", "옛", e.admin)
		assert.Equal(t, [2]any{409, "NAMESPACE_GRANT_PENDING"}, [2]any{st, out["code"]})
		assert.Equal(t, []string{"AssociateAccessPolicy prod AmazonEKSEditPolicy [kukie-old stale]", "DeleteAccessEntry prod", "CreateAccessEntry prod",
			"AssociateAccessPolicy prod AmazonEKSEditPolicy [stale]", "AssociateAccessPolicy prod AmazonEKSEditPolicy [kukie-old stale]"}, e.aws.TakeCalls())
		st, _ = register(id, account, "stale", "옛", e.admin)
		assert.Equal(t, 409, st)
		assert.NotContains(t, e.aws.TakeCalls(), "DeleteAccessEntry prod", "막 만든 entry 의 401 은 퍼지는 중으로 보고 지우지 않는다")

		e.kube.SetNamespaceStatus("stale", 200)
		st, _ = register(id, account, "stale", "옛", e.admin)
		assert.Equal(t, 201, st)
	})

	t.Run("사설 주소로 풀리는 EKS 엔드포인트는 등록하지 않고 접근 권한도 만들지 않는다", func(t *testing.T) {
		e.aws.TakeAssumed()
		strict := newAWSEnv(t, map[string]string{"CLUSTER_ALLOW_LOCAL": "false"})
		strict.aws.Do(func(f *testsupport.FakeAWS) { f.Clusters[awsRegion][0].Endpoint = "https://10.0.0.5" })
		id, ext := strict.newConnection()
		st, out := strict.json("POST", "/clusters/aws", `{"connectionId":"`+id+`","accountId":"123456789012","region":"ap-northeast-2","clusterName":"prod","namespace":"web","name":"x"}`, strict.admin)
		assert.Equal(t, [2]any{400, "EKS_ENDPOINT_REJECTED"}, [2]any{st, out["code"]})
		assert.Contains(t, out["message"], "사설")
		strict.aws.Do(func(f *testsupport.FakeAWS) { assert.Nil(t, f.Entries[eksName][roleOf(awsAccount, ext)]) })
	})
}
