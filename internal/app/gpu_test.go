package app

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/durokukie/kukie-api/internal/cluster"
	"github.com/durokukie/kukie-api/internal/testsupport"
)

// Kotlin GpuClusterIntegrationTest 중 노드 그룹·사전 검사 경우를 옮긴 것이다.
// Kotlin 은 FakeEksAccessGateway 를 끼우지만, 여기서는 진짜 AWS SDK 호출을 가짜 EKS 노드 그룹(testsupport.FakeAWS)으로 보내고
// 사전 검사 Job·Pod 는 EKS 토큰으로 가짜 Kubernetes API 에 진짜로 묻는다. Kotlin 의 클러스터 이름 demo 대신 prod 다.

type gpuSetup struct {
	clusterID string
	h         []string
	connID    uuid.UUID
}

// defaultNodegroups 는 Kotlin FakeEksAccessGateway.DEFAULT_NODEGROUP_STATES 와 같다 (GPU 하나, 일반 하나).
func defaultNodegroups() []testsupport.FakeNodegroup {
	return []testsupport.FakeNodegroup{
		{Name: "general", InstanceTypes: []string{"m7g.large"}, Status: "ACTIVE", Desired: 2, Min: 1, Max: 3},
		{Name: "gpu", InstanceTypes: []string{"g6e.xlarge"}, Status: "ACTIVE", Desired: 0, Min: 0, Max: 2},
	}
}

func (e *awsEnv) resetGPU() {
	e.aws.Do(func(f *testsupport.FakeAWS) {
		f.Nodegroups[eksName] = defaultNodegroups()
		f.NodegroupReadError, f.NodegroupUpdateError = "", ""
	})
	e.aws.TakeCalls()
	e.kube.ResetGPU()
}

// eksCluster 는 스택 알림으로 연결을 마친 새 팀에 EKS 클러스터를 하나 등록해 둔다 (Kotlin eksCluster).
// 클러스터 주소와 CA 는 가짜 Kubernetes API 다.
func (e *awsEnv) eksCluster(role, level string, gpuNodeControl bool, pattern *string) gpuSetup {
	e.t.Helper()
	e.resetGPU()
	userID, h := e.user(e.t, "회원", uuid.NewString()[:8]+"@example.com")
	teamID := e.savedTeam(e.t, userID, h, role)
	ext := "kukie-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	connID := uuid.Must(uuid.NewV7())
	_, err := e.pool.Exec(e.t.Context(), `insert into tbl_aws_connection (id, team_id, external_id, created_by, account_id, connected_at,
		access_level, gpu_node_control, gpu_cluster_pattern, created_at, updated_at) values ($1, $2, $3, $4, $5, now(), $6, $7, $8, now(), now())`,
		connID, teamID, ext, userID, awsAccount, level, gpuNodeControl, pattern)
	require.NoError(e.t, err)
	cipher, err := cluster.NewCipher(testCredentialKey)
	require.NoError(e.t, err)
	cred, err := cipher.Encrypt(map[string]string{"type": "eks", "accountId": awsAccount, "externalId": ext, "region": awsRegion, "clusterName": eksName})
	require.NoError(e.t, err)
	id := uuid.Must(uuid.NewV7())
	_, err = e.pool.Exec(e.t.Context(), `insert into tbl_cluster
		(id, team_id, registered_by, name, provider, api_server, ca_data, insecure, credential, context_name, default_namespace,
		 fingerprint, status, access_level, created_at, updated_at)
		values ($1, $2, $3, $4, 'EKS', $5, $6, false, $7, $8, 'kukie-demo', 'fp', 'connected', $9, now(), now())`,
		id, teamID, userID, "eks-"+uuid.NewString()[:8], e.kube.URL, e.kube.CAData, cred, eksName, level)
	require.NoError(e.t, err)
	return gpuSetup{clusterID: id.String(), h: h, connID: connID}
}

func star() *string { s := "*"; return &s }

func (e *awsEnv) nodeGroups(s gpuSetup) map[string]any {
	e.t.Helper()
	rec := e.do("GET", "/clusters/"+s.clusterID+"/gpu/node-groups", "", s.h...)
	require.Equal(e.t, 200, rec.Code, rec.Body.String())
	return decode[map[string]any](e.t, rec)
}

func (e *awsEnv) putDesired(s gpuSetup, name string, desired string) (int, map[string]any) {
	return e.json("PUT", "/clusters/"+s.clusterID+"/gpu/node-groups/"+name, `{"desired":`+desired+`}`, s.h)
}

func TestGPUNodeGroups(t *testing.T) {
	e := newAWSEnv(t, nil)

	t.Run("GPU 노드 그룹만 보여 주고 full 에 GpuNodeControl 이 켜져 있으면 control 이 true 다", func(t *testing.T) {
		s := e.eksCluster("MEMBER", "full", true, star())
		assert.Equal(t, map[string]any{"supported": true, "control": true, "nodeGroups": []any{map[string]any{
			"name": "gpu", "instanceTypes": []any{"g6e.xlarge"}, "status": "ACTIVE", "desired": 0.0, "min": 0.0, "max": 2.0}}}, e.nodeGroups(s))
	})

	t.Run("g 나 p 뒤에 숫자가 오는 인스턴스만 GPU 노드 그룹이다", func(t *testing.T) {
		s := e.eksCluster("MEMBER", "full", false, star())
		ng := func(name string, types ...string) testsupport.FakeNodegroup {
			return testsupport.FakeNodegroup{Name: name, InstanceTypes: types, Status: "ACTIVE", Max: 2}
		}
		e.aws.Do(func(f *testsupport.FakeAWS) {
			f.Nodegroups[eksName] = []testsupport.FakeNodegroup{ng("graviton", "m7g.large"), ng("memory", "r6i.large"), ng("gr", "gr6.4xlarge"),
				ng("p", "p5.48xlarge"), ng("mixed", "t3.large", "g5.xlarge")}
		})
		var names []any
		for _, g := range e.nodeGroups(s)["nodeGroups"].([]any) {
			names = append(names, g.(map[string]any)["name"])
		}
		// Kotlin 과 같이 이름순이다
		assert.Equal(t, []any{"mixed", "p"}, names)
	})

	t.Run("limited 면 GpuNodeControl 이 켜져 있어도 control 이 false 다", func(t *testing.T) {
		assert.Equal(t, false, e.nodeGroups(e.eksCluster("MEMBER", "limited", true, star()))["control"])
	})

	for _, p := range []string{"prod", "pr*", "p?od", "*"} {
		t.Run("클러스터 이름이 GpuClusterPattern 에 맞으면 control 이 true 다: "+p, func(t *testing.T) {
			assert.Equal(t, true, e.nodeGroups(e.eksCluster("MEMBER", "full", true, &p))["control"])
		})
	}
	for _, p := range []*string{nil, strp("other"), strp("pr?"), strp("Prod")} {
		t.Run("클러스터 이름이 GpuClusterPattern 밖이거나 패턴이 없으면 control 이 false 다", func(t *testing.T) {
			assert.Equal(t, false, e.nodeGroups(e.eksCluster("MEMBER", "full", true, p))["control"])
		})
	}

	t.Run("패턴 밖 클러스터면 AWS 를 부르지 않고 노드 수 변경을 거부한다", func(t *testing.T) {
		s := e.eksCluster("ADMIN", "full", true, strp("other-*"))
		e.aws.TakeAssumed()
		status, body := e.putDesired(s, "gpu", "1")
		assert.Equal(t, [2]any{403, "GPU_NODE_CONTROL_DENIED"}, [2]any{status, body["code"]})
		assert.Empty(t, e.aws.TakeAssumed())
	})

	t.Run("AWS 나 클러스터가 처리하지 못하면 GET·PUT 모두 502 다", func(t *testing.T) {
		s := e.eksCluster("ADMIN", "full", true, star())
		e.aws.Do(func(f *testsupport.FakeAWS) { f.NodegroupReadError = "ClientException" })
		for _, method := range []string{"GET", "PUT"} {
			status, body := e.json(method, "/clusters/"+s.clusterID+"/gpu/node-groups"+map[string]string{"GET": "", "PUT": "/gpu"}[method], `{"desired":1}`, s.h)
			assert.Equal(t, [2]any{502, "GPU_CLUSTER_API_FAILED"}, [2]any{status, body["code"]}, method)
		}
	})

	t.Run("v5 이하 스택이면 control 이 false 다", func(t *testing.T) {
		assert.Equal(t, false, e.nodeGroups(e.eksCluster("MEMBER", "full", false, star()))["control"])
	})

	t.Run("연결을 해제했으면 control 이 false 다", func(t *testing.T) {
		s := e.eksCluster("MEMBER", "full", true, star())
		_, err := e.pool.Exec(t.Context(), `update tbl_aws_connection set account_id = null, last_account_id = $2 where id = $1`, s.connID, awsAccount)
		require.NoError(t, err)
		assert.Equal(t, false, e.nodeGroups(s)["control"])
	})

	t.Run("EKS 가 아니면 supported 가 false 이고 목록이 비어 있다", func(t *testing.T) {
		userID, h := e.user(t, "회원", uuid.NewString()[:8]+"@example.com")
		teamID := e.savedTeam(t, userID, h, "MEMBER")
		id := e.cluster(t, teamID, userID, "gen", "GENERIC", "default")
		e.aws.TakeAssumed()
		assert.Equal(t, map[string]any{"supported": false, "control": false, "nodeGroups": []any{}}, e.nodeGroups(gpuSetup{clusterID: id, h: h}))
		assert.Empty(t, e.aws.TakeAssumed())
	})

	t.Run("팀 구성원이 아니면 노드 그룹을 볼 수 없다", func(t *testing.T) {
		s := e.eksCluster("ADMIN", "full", true, star())
		_, stranger := e.user(t, "남", uuid.NewString()[:8]+"@example.com")
		status, body := e.json("GET", "/clusters/"+s.clusterID+"/gpu/node-groups", "", stranger)
		assert.Equal(t, [2]any{404, "NOT_FOUND"}, [2]any{status, body["code"]})
	})

	t.Run("역할이 노드 그룹을 읽지 못하면 EKS_ACCESS_DENIED 다", func(t *testing.T) {
		s := e.eksCluster("MEMBER", "full", false, star())
		e.aws.Do(func(f *testsupport.FakeAWS) { f.NodegroupReadError = "AccessDeniedException" })
		status, body := e.json("GET", "/clusters/"+s.clusterID+"/gpu/node-groups", "", s.h)
		assert.Equal(t, [2]any{403, "EKS_ACCESS_DENIED"}, [2]any{status, body["code"]})
	})

	t.Run("GPU 노드 그룹의 desired 만 바꾸고 바뀐 상태를 돌려준다", func(t *testing.T) {
		s := e.eksCluster("ADMIN", "full", true, star())
		status, body := e.putDesired(s, "gpu", "2")
		require.Equal(t, 200, status, body)
		assert.Equal(t, map[string]any{"name": "gpu", "instanceTypes": []any{"g6e.xlarge"}, "status": "UPDATING", "desired": 2.0, "min": 0.0, "max": 2.0}, body)
		assert.Equal(t, []string{"UpdateNodegroupConfig prod gpu desired=2 min=0 max=2"}, e.aws.TakeCalls())
	})

	t.Run("이미 그 값이면 AWS 에 바꾸라고 하지 않고 지금 상태를 돌려준다", func(t *testing.T) {
		s := e.eksCluster("ADMIN", "full", true, star())
		status, body := e.putDesired(s, "gpu", "0")
		require.Equal(t, 200, status, body)
		assert.Equal(t, [2]any{0.0, "ACTIVE"}, [2]any{body["desired"], body["status"]})
		assert.Empty(t, e.aws.TakeCalls())
	})

	t.Run("팀 Admin 이 아니면 노드 수를 바꿀 수 없다", func(t *testing.T) {
		s := e.eksCluster("MEMBER", "full", true, star())
		e.aws.TakeAssumed()
		status, body := e.putDesired(s, "gpu", "1")
		assert.Equal(t, [2]any{403, "NOT_TEAM_ADMIN"}, [2]any{status, body["code"]})
		assert.Empty(t, e.aws.TakeAssumed())
	})

	t.Run("control 이 false 면 AWS 를 부르지 않고 거부한다", func(t *testing.T) {
		s := e.eksCluster("ADMIN", "full", false, star())
		e.aws.TakeAssumed()
		status, body := e.putDesired(s, "gpu", "1")
		assert.Equal(t, [2]any{403, "GPU_NODE_CONTROL_DENIED"}, [2]any{status, body["code"]})
		assert.Empty(t, e.aws.TakeAssumed())
	})

	for name, c := range map[string]struct{ read, update, code string }{
		"AWS 가 거부하면 GPU_NODE_CONTROL_DENIED 다":           {update: "AccessDeniedException", code: "GPU_NODE_CONTROL_DENIED"},
		"노드 그룹을 읽다 거부되어도 GPU_NODE_CONTROL_DENIED 다":      {read: "AccessDeniedException", code: "GPU_NODE_CONTROL_DENIED"},
		"다른 변경이 진행 중이면 NODE_GROUP_BUSY 다":                {update: "ResourceInUseException", code: "NODE_GROUP_BUSY"},
		"지금 상태에서 받을 수 없는 요청이면 NODE_GROUP_BUSY 다":         {update: "InvalidRequestException", code: "NODE_GROUP_BUSY"},
		"읽은 뒤 min·max 가 바뀌었으면 INVALID_NODE_COUNT 다":      {update: "InvalidParameterException", code: "INVALID_NODE_COUNT"},
		"바꾸는 사이 노드 그룹이 지워졌으면 GPU_NODE_GROUP_NOT_FOUND 다": {update: "ResourceNotFoundException", code: "GPU_NODE_GROUP_NOT_FOUND"},
	} {
		t.Run(name, func(t *testing.T) {
			s := e.eksCluster("ADMIN", "full", true, star())
			e.aws.Do(func(f *testsupport.FakeAWS) { f.NodegroupReadError, f.NodegroupUpdateError = c.read, c.update })
			status, body := e.putDesired(s, "gpu", "1")
			assert.Equal(t, c.code, body["code"], status)
		})
	}

	t.Run("desired 가 min 보다 작거나 max 보다 크면 INVALID_NODE_COUNT 다", func(t *testing.T) {
		s := e.eksCluster("ADMIN", "full", true, star())
		e.aws.Do(func(f *testsupport.FakeAWS) {
			f.Nodegroups[eksName] = []testsupport.FakeNodegroup{{Name: "gpu", InstanceTypes: []string{"g6e.xlarge"}, Status: "ACTIVE", Desired: 1, Min: 1, Max: 2}}
		})
		for _, d := range []string{"-1", "0", "3"} {
			status, body := e.putDesired(s, "gpu", d)
			assert.Equal(t, [2]any{400, "INVALID_NODE_COUNT"}, [2]any{status, body["code"]}, d)
		}
		assert.Empty(t, e.aws.TakeCalls())
	})

	t.Run("GPU 노드 그룹이 아니거나 없거나 이름이 잘못되면 찾을 수 없다", func(t *testing.T) {
		s := e.eksCluster("ADMIN", "full", true, star())
		for _, name := range []string{"general", "missing", "bad.name"} {
			status, body := e.putDesired(s, name, "1")
			assert.Equal(t, [2]any{404, "GPU_NODE_GROUP_NOT_FOUND"}, [2]any{status, body["code"]}, name)
		}
		assert.Empty(t, e.aws.TakeCalls())
	})

	t.Run("desired 가 없거나 null 이면 400 이다", func(t *testing.T) {
		s := e.eksCluster("ADMIN", "full", true, star())
		for _, body := range []string{`{}`, `{"desired":null}`} {
			status, out := e.json("PUT", "/clusters/"+s.clusterID+"/gpu/node-groups/gpu", body, s.h)
			assert.Equal(t, [2]any{400, "BAD_REQUEST"}, [2]any{status, out["code"]}, body)
		}
	})

	t.Run("EKS 가 아니면 노드 수를 바꿀 수 없다", func(t *testing.T) {
		userID, h := e.user(t, "관리자", uuid.NewString()[:8]+"@example.com")
		teamID := e.savedTeam(t, userID, h, "ADMIN")
		id := e.cluster(t, teamID, userID, "gen", "GENERIC", "default")
		status, body := e.putDesired(gpuSetup{clusterID: id, h: h}, "gpu", "1")
		assert.Equal(t, [2]any{400, "GPU_NOT_SUPPORTED"}, [2]any{status, body["code"]})
	})
}

func TestGPUPrecheck(t *testing.T) {
	var logs bytes.Buffer
	e := newAWSEnv(t, nil)
	post := func(s gpuSetup) (int, map[string]any) {
		return e.json("POST", "/clusters/"+s.clusterID+"/gpu/precheck", "", s.h)
	}
	get := func(s gpuSetup, name string) (int, map[string]any) {
		return e.json("GET", "/clusters/"+s.clusterID+"/gpu/precheck/"+name, "", s.h)
	}
	const job = "kukie-gpu-precheck-1793000000"
	pod := func(phase, waiting string, unschedulable bool, message *string) map[string]any {
		state := map[string]any{}
		if waiting != "" {
			state["waiting"] = map[string]any{"reason": waiting}
		}
		if message != nil {
			state["terminated"] = map[string]any{"message": *message}
		}
		status := map[string]any{"phase": phase, "containerStatuses": []any{map[string]any{"state": state}}}
		if unschedulable {
			status["conditions"] = []any{map[string]any{"type": "PodScheduled", "status": "False", "reason": "Unschedulable"}}
		}
		return map[string]any{"metadata": map[string]any{"name": job + "-abcde"}, "status": status}
	}

	t.Run("사전 검사를 시작하면 기본 namespace 에 고정 이미지의 Job 을 만들고 감사 로그에 남긴다", func(t *testing.T) {
		s := e.eksCluster("ADMIN", "full", false, star())
		e.GPU.WithLogger(slog.New(slog.NewTextHandler(&logs, nil)))
		status, body := post(s)
		require.Equal(t, 202, status, body)
		name := body["name"].(string)
		assert.True(t, strings.HasPrefix(name, "kukie-gpu-precheck-"))
		created := e.kube.Jobs()[name]
		require.NotNil(t, created)
		meta := created["metadata"].(map[string]any)
		assert.Equal(t, "kukie-demo", meta["namespace"])
		container := created["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["containers"].([]any)[0].(map[string]any)
		assert.Contains(t, container["image"], "@sha256:")
		assert.Contains(t, container["command"].([]any)[2], "/connector/v1/connect")
		assert.Contains(t, logs.String(), "action=precheck-start namespace=kukie-demo name="+name)
	})

	t.Run("팀 관리자가 아니면 사전 검사를 시작할 수 없다", func(t *testing.T) {
		s := e.eksCluster("MEMBER", "full", false, star())
		status, _ := post(s)
		assert.Equal(t, 403, status)
		assert.Empty(t, e.kube.Jobs())
	})

	t.Run("AccessLevel 이 limited 면 사전 검사를 시작할 수 없다", func(t *testing.T) {
		s := e.eksCluster("ADMIN", "limited", false, star())
		status, body := post(s)
		assert.Equal(t, [2]any{403, "GPU_SERVING_DENIED"}, [2]any{status, body["code"]})
		assert.Empty(t, e.kube.Jobs())
		status, body = get(s, job)
		assert.Equal(t, [2]any{403, "GPU_SERVING_DENIED"}, [2]any{status, body["code"]})
	})

	t.Run("쿠버네티스가 거부하면 GPU_SERVING_DENIED, 고장이면 GPU_CLUSTER_API_FAILED 다", func(t *testing.T) {
		s := e.eksCluster("ADMIN", "full", false, star())
		e.kube.SetGPUStatus(403)
		status, body := post(s)
		assert.Equal(t, [2]any{403, "GPU_SERVING_DENIED"}, [2]any{status, body["code"]})
		e.kube.SetGPUStatus(500)
		status, body = get(s, job)
		assert.Equal(t, [2]any{502, "GPU_CLUSTER_API_FAILED"}, [2]any{status, body["code"]})
	})

	t.Run("사전 검사가 끝나면 curl 종료 코드를 대상별 결과로 바꾼다", func(t *testing.T) {
		s := e.eksCluster("ADMIN", "full", false, star())
		e.kube.SetPrecheckPod(job, pod("Succeeded", "", false, strp(`{"gateway":0,"huggingface":6,"registry":28}`)))
		status, body := get(s, job)
		require.Equal(t, 200, status, body)
		assert.Equal(t, map[string]any{"state": "DONE", "checks": []any{
			map[string]any{"target": "gateway", "status": "PASS", "reason": nil},
			map[string]any{"target": "huggingface", "status": "FAIL", "reason": "DNS"},
			map[string]any{"target": "registry", "status": "FAIL", "reason": "TIMEOUT"}}}, body)
	})

	for _, message := range []string{`{"gateway":"<script>"}`, "not json", `{"gateway":0}`, `{"gateway":0.0,"huggingface":0,"registry":0}`} {
		t.Run("사전 검사 결과가 약속과 다르면 믿지 않고 FAILED 다: "+message, func(t *testing.T) {
			s := e.eksCluster("ADMIN", "full", false, star())
			e.kube.SetPrecheckPod(job, pod("Succeeded", "", false, &message))
			_, body := get(s, job)
			assert.Equal(t, map[string]any{"state": "FAILED", "checks": []any{}}, body)
		})
	}

	t.Run("사전 검사 Pod 의 상태를 화면이 쓸 상태로 바꾼다", func(t *testing.T) {
		s := e.eksCluster("ADMIN", "full", false, star())
		stateOf := func(p map[string]any) any {
			e.kube.SetPrecheckPod(job, p)
			_, body := get(s, job)
			return body["state"]
		}
		assert.Equal(t, "IMAGE_PULL_FAILED", stateOf(pod("Pending", "ImagePullBackOff", false, nil)))
		assert.Equal(t, "UNSCHEDULABLE", stateOf(pod("Pending", "", true, nil)))
		assert.Equal(t, "RUNNING", stateOf(pod("Running", "", false, nil)))
		assert.Equal(t, "FAILED", stateOf(pod("Failed", "", false, nil)))
		assert.Equal(t, "FAILED", stateOf(pod("Succeeded", "", false, nil)), "결과 없이 끝남")
		// Pod 가 없으면 Job 으로 본다: 없으면 지워진 것, 막 만들었으면 도는 중, 시간 상한이면 실패, 끝났는데 Pod 만 지워졌으면 지워진 것
		assert.Equal(t, "EXPIRED", stateOf(nil))
		e.kube.SetJobConditions(job)
		assert.Equal(t, "RUNNING", stateOf(nil))
		e.kube.SetJobConditions(job, map[string]any{"type": "Failed", "status": "True"})
		assert.Equal(t, "FAILED", stateOf(nil))
		e.kube.SetJobConditions(job, map[string]any{"type": "Complete", "status": "True"})
		assert.Equal(t, "EXPIRED", stateOf(nil))
	})

	t.Run("사전 검사 이름이 형식에 안 맞으면 쿠버네티스를 부르지 않고 EXPIRED 다", func(t *testing.T) {
		s := e.eksCluster("ADMIN", "full", false, star())
		e.kube.SetPrecheckPod("other-job", pod("Running", "", false, nil))
		before := e.kube.Calls()
		_, body := get(s, "other-job")
		assert.Equal(t, map[string]any{"state": "EXPIRED", "checks": []any{}}, body)
		assert.Equal(t, before, e.kube.Calls())
	})

	t.Run("EKS 가 아니면 GPU_NOT_SUPPORTED 다", func(t *testing.T) {
		userID, h := e.user(t, "관리자", uuid.NewString()[:8]+"@example.com")
		teamID := e.savedTeam(t, userID, h, "ADMIN")
		id := e.cluster(t, teamID, userID, "gen", "GENERIC", "default")
		status, body := post(gpuSetup{clusterID: id, h: h})
		assert.Equal(t, [2]any{400, "GPU_NOT_SUPPORTED"}, [2]any{status, body["code"]})
	})
}
