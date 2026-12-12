package actionplan

import (
	"bytes"
	"encoding/json"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/durokukie/kukie-api/internal/jsontime"
	"github.com/durokukie/kukie-api/internal/store"
)

// markdown 은 계획서다 (Kotlin SnakeYamlActionPlanMarkdownRenderer): 머리 YAML + Intent·Expected Effects·Side Effects.
//
// YAML 은 칸 순서와 값이 Kotlin 과 같다. 글자 모양은 조금 다를 수 있다 (SnakeYAML 은 YAML 1.1 규칙으로 작은따옴표를 쓰고
// 80자에서 줄을 접는다. 여기서는 go.yaml.in/yaml/v3 가 큰따옴표를 쓰고 접지 않는다). 화면은 이 원문을 그리지 않고
// 항목별 칸을 쓴다 (kukie-electron PlanDetailDialog).
func markdown(p store.TblActionPlan, payload, decision, result map[string]any) (string, error) {
	or := func(v any, empty any) any {
		if v == nil {
			return empty
		}
		return v
	}
	var appliedAt any
	if p.AppliedAt != nil {
		appliedAt = jsontime.InstantAt(*p.AppliedAt).String()
	}
	var failure any
	if p.FailureReason != nil {
		failure = *p.FailureReason
	}
	fields := []struct {
		key   string
		value any
	}{
		{"id", p.Code},
		{"created_at", or(payload["created_at"], jsontime.InstantAt(p.CreatedAt).String())},
		{"call_id", p.ToolCallID},
		{"tool", p.ToolName},
		{"args", or(payload["args"], map[string]any{})},
		{"skill", or(payload["skill"], "")},
		{"target", or(payload["target"], map[string]any{})},
		{"command", or(payload["command"], []any{})},
		{"risk_level", p.Risk},
		{"status", p.Status},
		{"dry_run_result", payload[keyDryRun]},
		{"decision_guidance", payload[keyGuidance]},
		{"decision", nilIfEmpty(decision)},
		{"execution_result", nilIfEmpty(result)},
		{"failure_reason", failure},
		{"applied_at", appliedAt},
		{"run_id", p.RunID.String()},
	}
	// 머리 칸 순서를 지키려고 yaml.Node 로 직접 짠다 (Go 맵은 순서가 없다).
	doc := &yaml.Node{Kind: yaml.MappingNode}
	for _, f := range fields {
		var v yaml.Node
		if err := v.Encode(plain(f.value)); err != nil {
			return "", err
		}
		doc.Content = append(doc.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: f.key}, &v)
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	enc.CompactSeqIndent() // "- " 를 들여쓰기로 본다: SnakeYAML 처럼 목록이 키와 같은 칸에서 시작한다
	if err := enc.Encode(doc); err != nil {
		return "", err
	}
	intent, _ := payload["intent"].(string)
	return "# Action Plan\n\n```yaml\n" + strings.TrimRight(buf.String(), " \n") + "\n```\n\n" +
		"# Intent\n\n" + intent + "\n\n" +
		"## Expected Effects\n\n" + bullets(payload["expected_effects"]) + "\n\n" +
		"## Side Effects\n\n" + bullets(payload["side_effects"]) + "\n", nil
}

// plain 은 json.Number 를 진짜 숫자로 바꾼다. 그대로 두면 yaml 이 문자열("3")로 쓴다.
func plain(v any) any {
	switch t := v.(type) {
	case json.Number:
		if i, err := t.Int64(); err == nil {
			return i
		}
		if f, err := t.Float64(); err == nil {
			return f
		}
		return string(t)
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, item := range t {
			out[k] = plain(item)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i := range t {
			out[i] = plain(t[i])
		}
		return out
	default:
		return v
	}
}

func nilIfEmpty(m map[string]any) any {
	if m == nil {
		return nil
	}
	return m
}

func bullets(v any) string {
	list, _ := v.([]any)
	lines := make([]string, len(list))
	for i, item := range list {
		lines[i] = "- " + display(item)
	}
	return strings.Join(lines, "\n")
}

func display(v any) string {
	if v == nil {
		return "null"
	}
	if s, ok := v.(string); ok {
		return s
	}
	return strings.TrimSpace(strings.Join(strs([]any{v}), ""))
}
