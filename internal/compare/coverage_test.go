package compare

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCoverage(t *testing.T) {
	kotlin, err := Routes([]byte(`{"paths":{"/teams/{teamId}":{"get":{},"delete":{},"parameters":[]},"/hosting/apps":{"post":{}},"/clusters/{clusterId}/gpu":{"get":{}}}}`))
	require.NoError(t, err)
	golang, err := Routes([]byte(`{"paths":{"/teams/{id}":{"get":{},"delete":{}},"/actuator/health":{"get":{}}}}`))
	require.NoError(t, err)

	groups, goOnly := Coverage(kotlin, golang)

	assert.Equal(t, []CoverageGroup{
		{Name: "clusters/{}/gpu", Kotlin: 1, Missing: []Route{{"GET", "/clusters/{}/gpu"}}},
		{Name: "hosting", Kotlin: 1, Missing: []Route{{"POST", "/hosting/apps"}}},
		{Name: "teams", Kotlin: 2, Ported: 2},
	}, groups)
	assert.Equal(t, []Route{{"GET", "/actuator/health"}}, goOnly)
	report := CoverageReport(groups, goOnly)
	assert.Contains(t, report, "Kotlin 경로 4 개 중 **2 개 옮김**, 2 개 아직")
	assert.Contains(t, report, "| teams ✅ | 2 | 2 |  |")
}

// 두 서버가 똑같이 틀려도 Want 와 다르면 실패여야 한다.
func TestWantCatchesSameFailure(t *testing.T) {
	k, g := &Target{Name: "Kotlin", Vars: map[string]string{}}, &Target{Name: "Go", Vars: map[string]string{}}
	steps := []Step{
		{Name: "같이 틀림", Inspect: func(*Target) any { return map[string]any{"표": false} }, Want: map[string]any{"표": true}},
		{Name: "같이 맞음", Inspect: func(*Target) any { return map[string]any{"표": true} }, Want: map[string]any{"표": true}},
	}
	results := Run(t.Context(), k, g, steps, nil)
	assert.True(t, results[0].Failed(), results[0].Differences)
	assert.Len(t, results[0].Differences, 2, "Kotlin·Go 둘 다 기대와 다르다고 적는다")
	assert.False(t, results[1].Failed())
}

func TestWithRealPrometheus(t *testing.T) {
	steps := WithRealPrometheus([]Step{{Name: "앞"}, {Name: "OCI 토큰 교환 횟수"}, {Name: "뒤"}})
	assert.Equal(t, "OCI 토큰 교환 횟수", steps[1].Name)
	assert.Equal(t, "진짜 클러스터 등록 (kind + kube-prometheus-stack)", steps[2].Name)
	assert.Equal(t, "뒤", steps[len(steps)-1].Name)
}
