package actionplan

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/durokukie/kukie-api/internal/store"
)

func TestMarkdown(t *testing.T) {
	applied := time.Date(2026, 10, 14, 9, 1, 0, 0, time.UTC)
	reason := "EXECUTION_FAILED"
	p := store.TblActionPlan{
		ID: uuid.New(), Code: "ap-261014-0900-scale_resource", RunID: uuid.MustParse("01900000-0000-7000-8000-000000000001"),
		ToolCallID: "call-1", ToolName: "scale_resource", Status: "APPLIED", Risk: "caution",
		CreatedAt: time.Date(2026, 10, 14, 9, 0, 0, 120000000, time.UTC), AppliedAt: &applied, FailureReason: &reason,
	}
	payload, err := decodeObject([]byte(`{"args":{"replicas":3},"command":["kubectl","--replicas=3"],"target":{"context":"prod"},
		"intent":"web 을 늘린다","expected_effects":["파드가 3개가 된다"],"side_effects":[],"dry_run_result":null,"decision_guidance":"되돌리기"}`))
	require.NoError(t, err)
	md, err := markdown(p, payload, map[string]any{"approved": true}, nil)
	require.NoError(t, err)
	assert.Equal(t, "# Action Plan\n\n```yaml\n"+
		"id: ap-261014-0900-scale_resource\n"+
		"created_at: \"2026-10-14T09:00:00.120Z\"\n"+
		"call_id: call-1\n"+
		"tool: scale_resource\n"+
		"args:\n  replicas: 3\n"+
		"skill: \"\"\n"+
		"target:\n  context: prod\n"+
		"command:\n- kubectl\n- --replicas=3\n"+
		"risk_level: caution\n"+
		"status: APPLIED\n"+
		"dry_run_result: null\n"+
		"decision_guidance: 되돌리기\n"+
		"decision:\n  approved: true\n"+
		"execution_result: null\n"+
		"failure_reason: EXECUTION_FAILED\n"+
		"applied_at: \"2026-10-14T09:01:00Z\"\n"+
		"run_id: 01900000-0000-7000-8000-000000000001\n"+
		"```\n\n# Intent\n\nweb 을 늘린다\n\n## Expected Effects\n\n- 파드가 3개가 된다\n\n## Side Effects\n\n\n", md)
}
