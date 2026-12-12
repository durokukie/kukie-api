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
