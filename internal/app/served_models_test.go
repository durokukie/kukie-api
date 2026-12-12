package app

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/durokukie/kukie-api/internal/testsupport"
)

// Kotlin GpuClusterIntegrationTest 중 모델 띄우기·중지·연장·측정·대화 시작 경우를 옮긴 것이다.
// Kotlin 의 FakeEksAccessGateway 대신 EKS 토큰으로 가짜 Kubernetes API 의 ServedModel CRD 를 진짜로 다룬다.

const servedName = "gpt-oss-20b"

func (e *awsEnv) readyModel() {
	e.kube.SetServedModel(servedName, testsupport.ServedModel(servedName, "openai/gpt-oss-20b", "Ready"))
}

func withState(edit func(obj map[string]any)) map[string]any {
	obj := testsupport.ServedModel(servedName, "openai/gpt-oss-20b", "Ready")
	edit(obj)
	return obj
}

func (e *awsEnv) postModel(s gpuSetup, model string, storageGi int, gpusJSON string) (int, map[string]any) {
	gpus := ""
	if gpusJSON != "" {
		gpus = `,"gpus":` + gpusJSON
	}
	return e.json("POST", "/clusters/"+s.clusterID+"/gpu/served-models", `{"model":"`+model+`","storageGi":`+strconv.Itoa(storageGi)+gpus+`}`, s.h)
}

func (e *awsEnv) servedPath(s gpuSetup, name, action string) string {
	p := "/clusters/" + s.clusterID + "/gpu/served-models/" + name
	if action != "" {
		p += "/" + action
	}
	return p
}

// createdBodies 는 가짜 Kubernetes 가 받은 ServedModel 만들기 본문이다.
func (e *awsEnv) createdBodies(t *testing.T) []map[string]any {
	var out []map[string]any
	for _, w := range e.kube.TakeServedModelWrites() {
		if raw, ok := strings.CutPrefix(w, "POST "); ok {
			var m map[string]any
			require.NoError(t, json.Unmarshal([]byte(raw), &m))
			out = append(out, m)
		}
	}
	return out
}

func engineOf(body map[string]any) map[string]any {
	return body["spec"].(map[string]any)["engine"].(map[string]any)
}

func TestServedModelCreate(t *testing.T) {
	e := newAWSEnv(t, nil)

	t.Run("ServedModel 을 llm namespace 에 서버 설정의 엔진으로 만든다", func(t *testing.T) {
		s := e.eksCluster("ADMIN", "full", false, star())
		status, body := e.postModel(s, "Qwen/Qwen3.6-35B-A3B", 120, "")
		require.Equal(t, 201, status, body)
		assert.Equal(t, map[string]any{"namespace": "llm", "name": "qwen3-6-35b-a3b", "model": "Qwen/Qwen3.6-35B-A3B"}, body)
		created := e.createdBodies(t)
		require.Len(t, created, 1)
		assert.Equal(t, map[string]any{"apiVersion": "serving.kukie.io/v1alpha1", "kind": "ServedModel",
			"metadata": map[string]any{"name": "qwen3-6-35b-a3b", "namespace": "llm"},
			"spec": map[string]any{"source": map[string]any{"huggingface": "Qwen/Qwen3.6-35B-A3B"},
				"engine": map[string]any{"image": "vllm/vllm-openai:v0.32.0@sha256:6ee133356d49ed24cee03dd0cda3d3980279a11c107ce3e752c89e76540f41c9",
					"args": []any{"--max-model-len", "16384", "--gpu-memory-utilization", "0.92"}, "gpus": 1.0},
				"storage": map[string]any{"size": "120Gi", "retainOnDelete": true}}}, created[0])
	})

	for name, c := range map[string]struct {
		control bool
		pattern *string
	}{"v5 full 스택이면 GpuNodeControl 과 GpuClusterPattern 없이 모델을 시작한다": {false, nil},
		"GpuClusterPattern 밖 클러스터여도 full 이면 모델을 시작한다": {true, strp("other-*")}} {
		t.Run(name, func(t *testing.T) {
			s := e.eksCluster("ADMIN", "full", c.control, c.pattern)
			status, body := e.postModel(s, "openai/gpt-oss-20b", 40, "")
			require.Equal(t, 201, status, body)
			assert.Equal(t, servedName, body["name"])
		})
	}

	t.Run("gpus 를 안 보내거나 null 이면 1장으로 시작하고 자원을 넣지 않는다", func(t *testing.T) {
		s := e.eksCluster("ADMIN", "full", false, star())
		for _, gpus := range []string{"", "null", "1"} {
			e.kube.SetServedModel(servedName, nil)
			status, body := e.postModel(s, "openai/gpt-oss-20b", 40, gpus)
			require.Equal(t, 201, status, body)
			engine := engineOf(e.createdBodies(t)[0])
			assert.Equal(t, 1.0, engine["gpus"], gpus)
			assert.NotContains(t, engine, "resources", gpus)
		}
	})

	t.Run("gpus 가 2 4 8 이면 장수에 맞춘 자원으로 시작한다", func(t *testing.T) {
		s := e.eksCluster("ADMIN", "full", false, star())
		for _, gpus := range []int{2, 4, 8} {
			e.kube.SetServedModel("gpt-oss-120b", nil)
			status, body := e.postModel(s, "openai/gpt-oss-120b", 100, strconv.Itoa(gpus))
			require.Equal(t, 201, status, body)
			engine := engineOf(e.createdBodies(t)[0])
			assert.Equal(t, float64(gpus), engine["gpus"])
			assert.Equal(t, map[string]any{"requests": map[string]any{"cpu": strconv.Itoa(4 * gpus), "memory": strconv.Itoa(32*gpus) + "Gi"},
				"limits": map[string]any{"memory": strconv.Itoa(64*gpus) + "Gi"}}, engine["resources"])
		}
	})

	t.Run("감사 로그에 GPU 수를 남긴다", func(t *testing.T) {
		s := e.eksCluster("ADMIN", "full", false, star())
		var logs bytes.Buffer
		e.GPU.WithLogger(slog.New(slog.NewTextHandler(&logs, nil)))
		status, _ := e.postModel(s, "openai/gpt-oss-120b", 100, "4")
		require.Equal(t, 201, status)
		e.kube.SetServedModel("gpt-oss-120b", nil)
		status, _ = e.postModel(s, "openai/gpt-oss-20b", 40, "")
		require.Equal(t, 201, status)
		assert.Contains(t, logs.String(), "action=start-model namespace=llm name=gpt-oss-120b model=openai/gpt-oss-120b storageGi=100 gpus=4")
		assert.Contains(t, logs.String(), "action=start-model namespace=llm name=gpt-oss-20b model=openai/gpt-oss-20b storageGi=40 gpus=1")
	})

	t.Run("팀 Admin 이 아니면 모델을 시작할 수 없다", func(t *testing.T) {
		s := e.eksCluster("MEMBER", "full", false, star())
		status, body := e.postModel(s, "openai/gpt-oss-20b", 40, "")
		assert.Equal(t, [2]any{403, "NOT_TEAM_ADMIN"}, [2]any{status, body["code"]})
	})

	t.Run("namespace 에 다른 ServedModel 이 있으면 만들지 않는다", func(t *testing.T) {
		s := e.eksCluster("ADMIN", "full", false, star())
		e.kube.SetServedModel("other", testsupport.ServedModel("other", "Qwen/Qwen3-32B", "Ready"))
		status, body := e.postModel(s, "openai/gpt-oss-20b", 40, "")
		assert.Equal(t, [2]any{409, "SERVED_MODEL_EXISTS"}, [2]any{status, body["code"]})
		assert.Empty(t, e.createdBodies(t))
	})

	for name, c := range map[string]struct {
		status int
		want   [2]any
	}{
		"CRD 나 namespace 가 없으면 GPU_ADDON_NOT_INSTALLED 다": {404, [2]any{409, "GPU_ADDON_NOT_INSTALLED"}},
		"쿠버네티스가 거부하면 GPU_SERVING_DENIED 다":                {403, [2]any{403, "GPU_SERVING_DENIED"}},
		"쿠버네티스가 처리하지 못하면 GPU_CLUSTER_API_FAILED 다":        {500, [2]any{502, "GPU_CLUSTER_API_FAILED"}},
	} {
		t.Run(name, func(t *testing.T) {
			s := e.eksCluster("ADMIN", "full", false, star())
			e.kube.SetGPUStatus(c.status)
			status, body := e.postModel(s, "openai/gpt-oss-20b", 40, "")
			assert.Equal(t, c.want, [2]any{status, body["code"]})
		})
	}

	t.Run("limited 면 GpuNodeControl 이 켜져 있어도 쿠버네티스를 부르지 않고 모델 시작을 거부한다", func(t *testing.T) {
		s := e.eksCluster("ADMIN", "limited", true, star())
		before := e.kube.Calls()
		status, body := e.postModel(s, "openai/gpt-oss-20b", 40, "")
		assert.Equal(t, [2]any{403, "GPU_SERVING_DENIED"}, [2]any{status, body["code"]})
		assert.Equal(t, before, e.kube.Calls())
	})

	for name, update := range map[string]string{
		"연결을 해제했으면":          `update tbl_aws_connection set account_id = null where id = $1`,
		"연결이 다른 계정으로 바뀌었으면":  `update tbl_aws_connection set account_id = '210987654321' where id = $1`,
		"스택을 limited 로 내렸으면": `update tbl_aws_connection set access_level = 'limited' where id = $1`,
	} {
		t.Run(name+" 쿠버네티스를 부르지 않고 모델 시작과 중지를 거부한다", func(t *testing.T) {
			s := e.eksCluster("ADMIN", "full", false, star())
			_, err := e.pool.Exec(t.Context(), update, s.connID)
			require.NoError(t, err)
			before := e.kube.Calls()
			status, body := e.postModel(s, "openai/gpt-oss-20b", 40, "")
			assert.Equal(t, [2]any{403, "GPU_SERVING_DENIED"}, [2]any{status, body["code"]})
			status, body = e.json("DELETE", e.servedPath(s, servedName, ""), "", s.h)
			assert.Equal(t, [2]any{403, "GPU_SERVING_DENIED"}, [2]any{status, body["code"]})
			assert.Equal(t, before, e.kube.Calls())
		})
	}

	t.Run("모델 형식이 CRD 패턴과 다르거나 저장 공간이 범위를 벗어나면 400 이다", func(t *testing.T) {
		s := e.eksCluster("ADMIN", "full", false, star())
		for _, c := range []struct {
			model   string
			storage int
			message string
		}{
			{"no-slash", 40, "모델은 허깅페이스의 조직/이름 형식이어야 합니다."},
			{"a/b/c", 40, "모델은 허깅페이스의 조직/이름 형식이어야 합니다."},
			{"-org/name", 40, "모델은 허깅페이스의 조직/이름 형식이어야 합니다."},
			{"org/" + strings.Repeat("a", 200), 40, "모델 이름은 3자 이상 200자 이하여야 합니다."},
			{"openai/gpt-oss-20b", 19, "저장 공간은 20Gi 이상이어야 합니다."},
			{"openai/gpt-oss-20b", 501, "저장 공간은 500Gi 이하여야 합니다."},
		} {
			status, body := e.postModel(s, c.model, c.storage, "")
			assert.Equal(t, [3]any{400, "BAD_REQUEST", c.message}, [3]any{status, body["code"], body["message"]}, c.model)
		}
		assert.Empty(t, e.createdBodies(t))
	})

	t.Run("저장 공간의 경계값은 받는다", func(t *testing.T) {
		s := e.eksCluster("ADMIN", "full", false, star())
		for _, storage := range []int{20, 500} {
			e.kube.SetServedModel(servedName, nil)
			status, body := e.postModel(s, "openai/gpt-oss-20b", storage, "")
			assert.Equal(t, 201, status, body)
		}
	})

	t.Run("gpus 가 1 2 4 8 이 아니면 쿠버네티스를 부르지 않고 400 이다", func(t *testing.T) {
		s := e.eksCluster("ADMIN", "full", false, star())
		before := e.kube.Calls()
		for _, gpus := range []string{"0", "-1", "3", "5", "6", "7", "9", "16", "2.5", "2.0", "99999999999", `"2"`, `"four"`, `""`, "true", "[2]"} {
			status, body := e.postModel(s, "openai/gpt-oss-20b", 40, gpus)
			assert.Equal(t, [2]any{400, "BAD_REQUEST"}, [2]any{status, body["code"]}, gpus)
		}
		assert.Equal(t, before, e.kube.Calls())
		_, body := e.postModel(s, "openai/gpt-oss-20b", 40, "3")
		assert.Equal(t, "GPU 수는 1, 2, 4, 8 중 하나여야 합니다.", body["message"])
	})

	t.Run("EKS 가 아니면 모델을 시작하거나 중지할 수 없다", func(t *testing.T) {
		s := e.genericCluster("ADMIN")
		status, body := e.postModel(s, "openai/gpt-oss-20b", 40, "")
		assert.Equal(t, [2]any{400, "GPU_NOT_SUPPORTED"}, [2]any{status, body["code"]})
		status, body = e.json("DELETE", e.servedPath(s, servedName, ""), "", s.h)
		assert.Equal(t, [2]any{400, "GPU_NOT_SUPPORTED"}, [2]any{status, body["code"]})
	})

	t.Run("후보에서 모델을 시작하면 그 클러스터의 즐겨찾기에 저절로 들어간다", func(t *testing.T) {
		s := e.eksCluster("ADMIN", "full", false, star())
		status, _ := e.postModel(s, "Qwen/Qwen3-32B", 80, "")
		require.Equal(t, 201, status)
		status, body := e.json("GET", "/clusters/"+s.clusterID+"/gpu/model-favorites", "", s.h)
		require.Equal(t, 200, status)
		assert.Equal(t, []any{"Qwen/Qwen3-32B"}, body["models"])
	})
}

func TestServedModelDelete(t *testing.T) {
	e := newAWSEnv(t, nil)

	for name, c := range map[string]struct {
		control bool
		pattern *string
	}{"ServedModel 을 llm namespace 에서 지운다": {false, star()},
		"v5 full 스택이면 GpuNodeControl 과 GpuClusterPattern 없이 모델을 중지한다": {false, nil},
		"GpuClusterPattern 밖 클러스터여도 full 이면 모델을 중지한다":                 {true, strp("other-*")}} {
		t.Run(name, func(t *testing.T) {
			s := e.eksCluster("ADMIN", "full", c.control, c.pattern)
			e.readyModel()
			rec := e.do("DELETE", e.servedPath(s, servedName, ""), "", s.h...)
			assert.Equal(t, 204, rec.Code, rec.Body.String())
			assert.Empty(t, rec.Body.String())
			assert.Equal(t, []string{"DELETE gpt-oss-20b"}, e.kube.TakeServedModelWrites())
		})
	}

	t.Run("팀 Admin 이 아니면 모델을 중지할 수 없다", func(t *testing.T) {
		s := e.eksCluster("MEMBER", "full", false, star())
		status, body := e.json("DELETE", e.servedPath(s, servedName, ""), "", s.h)
		assert.Equal(t, [2]any{403, "NOT_TEAM_ADMIN"}, [2]any{status, body["code"]})
	})

	t.Run("없는 ServedModel 을 지우면 404 다", func(t *testing.T) {
		s := e.eksCluster("ADMIN", "full", false, star())
		status, body := e.json("DELETE", e.servedPath(s, servedName, ""), "", s.h)
		assert.Equal(t, [2]any{404, "SERVED_MODEL_NOT_FOUND"}, [2]any{status, body["code"]})
	})

	t.Run("쿠버네티스 이름이 아니면 쿠버네티스를 부르지 않고 404 다", func(t *testing.T) {
		s := e.eksCluster("ADMIN", "full", false, star())
		before := e.kube.Calls()
		for _, name := range []string{"Upper", "a..b", "bad_name"} {
			status, body := e.json("DELETE", e.servedPath(s, name, ""), "", s.h)
			assert.Equal(t, [2]any{404, "SERVED_MODEL_NOT_FOUND"}, [2]any{status, body["code"]}, name)
		}
		assert.Equal(t, before, e.kube.Calls())
	})

	t.Run("limited 면 쿠버네티스를 부르지 않고 모델 중지를 거부한다", func(t *testing.T) {
		s := e.eksCluster("ADMIN", "limited", true, star())
		status, body := e.json("DELETE", e.servedPath(s, servedName, ""), "", s.h)
		assert.Equal(t, [2]any{403, "GPU_SERVING_DENIED"}, [2]any{status, body["code"]})
	})
}

func TestServedModelExtend(t *testing.T) {
	e := newAWSEnv(t, nil)
	extend := func(s gpuSetup, name string, hours int) (int, map[string]any) {
		return e.json("POST", e.servedPath(s, name, "extend"), `{"hours":`+strconv.Itoa(hours)+`}`, s.h)
	}
	keepUntil := func() string {
		return e.kube.GetServedModel(servedName)["metadata"].(map[string]any)["annotations"].(map[string]any)["serving.kukie.io/keep-until"].(string)
	}

	t.Run("연장하면 지금부터 그 시간 뒤를 annotation 에 읽은 버전과 함께 쓴다", func(t *testing.T) {
		s := e.eksCluster("ADMIN", "full", false, star())
		e.readyModel()
		before := time.Now().Truncate(time.Second)
		status, body := extend(s, servedName, 2)
		after := time.Now()
		require.Equal(t, 200, status, body)
		writes := e.kube.TakeServedModelWrites()
		require.Len(t, writes, 1)
		assert.Contains(t, writes[0], `"resourceVersion":"7"`)
		got, err := time.Parse(time.RFC3339, keepUntil())
		require.NoError(t, err)
		assert.False(t, got.Before(before.Add(2*time.Hour)))
		assert.False(t, got.After(after.Add(2*time.Hour)))
		assert.Equal(t, map[string]any{"keepUntil": keepUntil()}, body)
	})

	t.Run("이미 더 늦게 멈출 예정이면 연장해도 그 시각을 줄이지 않는다", func(t *testing.T) {
		s := e.eksCluster("ADMIN", "full", false, star())
		later := time.Now().Add(3 * time.Hour).Truncate(time.Second).UTC()
		laterStill := later.Add(30 * time.Minute)
		for _, c := range []struct {
			state    map[string]any
			expected time.Time
		}{
			{withState(func(o map[string]any) { o["status"].(map[string]any)["stopsAt"] = later.Format(time.RFC3339) }), later},
			{withState(func(o map[string]any) {
				o["status"].(map[string]any)["stopsAt"] = later.Format(time.RFC3339)
				o["metadata"].(map[string]any)["annotations"] = map[string]any{"serving.kukie.io/keep-until": laterStill.Format(time.RFC3339)}
			}), laterStill},
		} {
			e.kube.SetServedModel(servedName, c.state)
			status, body := extend(s, servedName, 1)
			require.Equal(t, 200, status, body)
			assert.Equal(t, c.expected.Format("2006-01-02T15:04:05Z"), body["keepUntil"])
			assert.Equal(t, body["keepUntil"], keepUntil())
		}
	})

	t.Run("쓰는 사이 ServedModel 이 바뀌면 다시 읽고 쓴다", func(t *testing.T) {
		s := e.eksCluster("ADMIN", "full", false, star())
		e.readyModel()
		e.kube.SetPatchConflicts(2, nil)
		status, _ := extend(s, servedName, 1)
		assert.Equal(t, 200, status)
		assert.Len(t, e.kube.TakeServedModelWrites(), 1)
	})

	t.Run("계속 충돌하면 실패로 알린다", func(t *testing.T) {
		s := e.eksCluster("ADMIN", "full", false, star())
		e.readyModel()
		e.kube.SetPatchConflicts(3, nil)
		status, body := extend(s, servedName, 1)
		assert.Equal(t, [2]any{502, "GPU_CLUSTER_API_FAILED"}, [2]any{status, body["code"]})
		assert.Empty(t, e.kube.TakeServedModelWrites())
	})

	t.Run("이미 멈췄거나 지우는 중인 모델은 연장하지 않는다", func(t *testing.T) {
		s := e.eksCluster("ADMIN", "full", false, star())
		for _, state := range []map[string]any{
			testsupport.ServedModel(servedName, "openai/gpt-oss-20b", "Stopped"),
			withState(func(o map[string]any) { o["metadata"].(map[string]any)["deletionTimestamp"] = "2026-12-12T00:00:00Z" }),
		} {
			e.kube.SetServedModel(servedName, state)
			status, body := extend(s, servedName, 1)
			assert.Equal(t, [2]any{409, "MODEL_NOT_READY"}, [2]any{status, body["code"]})
		}
		assert.Empty(t, e.kube.TakeServedModelWrites())
	})

	t.Run("아직 뜨는 중인 모델도 자동 중지를 미룰 수 있다", func(t *testing.T) {
		s := e.eksCluster("ADMIN", "full", false, star())
		e.kube.SetServedModel(servedName, testsupport.ServedModel(servedName, "openai/gpt-oss-20b", "Loading"))
		status, _ := extend(s, servedName, 1)
		assert.Equal(t, 200, status)
	})

	t.Run("연장 시간이 1 에서 4 시간이 아니면 400 이다", func(t *testing.T) {
		s := e.eksCluster("ADMIN", "full", false, star())
		before := e.kube.Calls()
		for _, body := range []string{`{"hours":0}`, `{"hours":5}`, `{}`, `{"hours":"많이"}`} {
			status, out := e.json("POST", e.servedPath(s, servedName, "extend"), body, s.h)
			assert.Equal(t, [2]any{400, "BAD_REQUEST"}, [2]any{status, out["code"]}, body)
		}
		assert.Equal(t, before, e.kube.Calls())
	})

	t.Run("없는 모델을 연장하면 404 다", func(t *testing.T) {
		s := e.eksCluster("ADMIN", "full", false, star())
		status, body := extend(s, servedName, 1)
		assert.Equal(t, [2]any{404, "SERVED_MODEL_NOT_FOUND"}, [2]any{status, body["code"]})
	})

	t.Run("팀 Admin 이 아니거나 limited 거나 이름이 틀리면 연장하지 않는다", func(t *testing.T) {
		member := e.eksCluster("MEMBER", "full", false, star())
		status, body := extend(member, servedName, 1)
		assert.Equal(t, [2]any{403, "NOT_TEAM_ADMIN"}, [2]any{status, body["code"]})
		limited := e.eksCluster("ADMIN", "limited", false, star())
		status, body = extend(limited, servedName, 1)
		assert.Equal(t, [2]any{403, "GPU_SERVING_DENIED"}, [2]any{status, body["code"]})
		status, body = extend(limited, "Bad_Name", 1)
		assert.Equal(t, [2]any{404, "SERVED_MODEL_NOT_FOUND"}, [2]any{status, body["code"]})
	})
}

func TestServedModelMeasure(t *testing.T) {
	e := newAWSEnv(t, nil)
	measure := func(s gpuSetup, name string) (int, map[string]any) {
		return e.json("POST", e.servedPath(s, name, "measure"), "", s.h)
	}

	t.Run("측정을 요청하면 m-epoch초 값을 annotation 에 읽은 버전과 함께 쓴다", func(t *testing.T) {
		s := e.eksCluster("ADMIN", "full", false, star())
		e.readyModel()
		before := time.Now().Unix()
		var logs bytes.Buffer
		e.GPU.WithLogger(slog.New(slog.NewTextHandler(&logs, nil)))
		status, body := measure(s, servedName)
		after := time.Now().Unix()
		require.Equal(t, 200, status, body)
		writes := e.kube.TakeServedModelWrites()
		require.Len(t, writes, 1)
		assert.Contains(t, writes[0], `"resourceVersion":"7"`)
		request := body["request"].(string)
		n, err := strconv.ParseInt(strings.TrimPrefix(request, "m-"), 10, 64)
		require.NoError(t, err)
		assert.True(t, strings.HasPrefix(request, "m-") && n >= before && n <= after)
		assert.Contains(t, writes[0], `"serving.kukie.io/measure":"`+request+`"`)
		assert.Contains(t, logs.String(), "action=measure-model namespace=llm name=gpt-oss-20b")
	})

	t.Run("측정 요청을 쓰는 사이 ServedModel 이 바뀌면 다시 읽어 새 버전으로 쓴다", func(t *testing.T) {
		s := e.eksCluster("ADMIN", "full", false, star())
		e.readyModel()
		e.kube.SetPatchConflicts(2, func(o map[string]any) { o["metadata"].(map[string]any)["resourceVersion"] = "8" })
		status, _ := measure(s, servedName)
		assert.Equal(t, 200, status)
		writes := e.kube.TakeServedModelWrites()
		require.Len(t, writes, 1)
		assert.Contains(t, writes[0], `"resourceVersion":"8"`)
	})

	t.Run("측정 요청이 충돌한 사이 측정이 시작됐으면 쓰지 않고 거절한다", func(t *testing.T) {
		s := e.eksCluster("ADMIN", "full", false, star())
		e.readyModel()
		e.kube.SetPatchConflicts(1, func(o map[string]any) { o["status"].(map[string]any)["phase"] = "Measuring" })
		status, body := measure(s, servedName)
		assert.Equal(t, [2]any{409, "MODEL_NOT_READY"}, [2]any{status, body["code"]})
		assert.Empty(t, e.kube.TakeServedModelWrites())
	})

	t.Run("측정 요청이 계속 충돌하면 실패로 알린다", func(t *testing.T) {
		s := e.eksCluster("ADMIN", "full", false, star())
		e.readyModel()
		e.kube.SetPatchConflicts(3, nil)
		status, body := measure(s, servedName)
		assert.Equal(t, [2]any{502, "GPU_CLUSTER_API_FAILED"}, [2]any{status, body["code"]})
	})

	t.Run("Ready 가 아니거나 지우는 중인 모델은 측정하지 않는다", func(t *testing.T) {
		s := e.eksCluster("ADMIN", "full", false, star())
		for _, state := range []map[string]any{
			testsupport.ServedModel(servedName, "openai/gpt-oss-20b", "Measuring"),
			testsupport.ServedModel(servedName, "openai/gpt-oss-20b", "Loading"),
			testsupport.ServedModel(servedName, "openai/gpt-oss-20b", "Stopped"),
			testsupport.ServedModel(servedName, "openai/gpt-oss-20b", "ready"),
			testsupport.ServedModel(servedName, "openai/gpt-oss-20b", ""),
			withState(func(o map[string]any) { o["metadata"].(map[string]any)["deletionTimestamp"] = "2026-12-12T00:00:00Z" }),
		} {
			e.kube.SetServedModel(servedName, state)
			status, body := measure(s, servedName)
			assert.Equal(t, [2]any{409, "MODEL_NOT_READY"}, [2]any{status, body["code"]})
		}
		assert.Empty(t, e.kube.TakeServedModelWrites())
	})

	t.Run("권한·이름·없는 모델", func(t *testing.T) {
		member := e.eksCluster("MEMBER", "full", false, star())
		status, body := measure(member, servedName)
		assert.Equal(t, [2]any{403, "NOT_TEAM_ADMIN"}, [2]any{status, body["code"]})
		limited := e.eksCluster("ADMIN", "limited", false, star())
		status, body = measure(limited, servedName)
		assert.Equal(t, [2]any{403, "GPU_SERVING_DENIED"}, [2]any{status, body["code"]})
		s := e.eksCluster("ADMIN", "full", false, star())
		status, body = measure(s, "Bad_Name")
		assert.Equal(t, [2]any{404, "SERVED_MODEL_NOT_FOUND"}, [2]any{status, body["code"]})
		status, body = measure(s, servedName)
		assert.Equal(t, [2]any{404, "SERVED_MODEL_NOT_FOUND"}, [2]any{status, body["code"]})
	})
}

// genericCluster 는 새 팀에 kubeconfig 클러스터를 하나 넣는다.
func (e *awsEnv) genericCluster(role string) gpuSetup {
	e.t.Helper()
	userID, h := e.user(e.t, "회원", strconv.FormatInt(time.Now().UnixNano(), 36)+"@example.com")
	teamID := e.savedTeam(e.t, userID, h, role)
	return gpuSetup{clusterID: e.cluster(e.t, teamID, userID, "gen", "GENERIC", "default"), h: h}
}
