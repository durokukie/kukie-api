package compare

import (
	"encoding/json"
	"fmt"
	"sort"
)

// Diff 는 두 JSON 값의 다른 곳을 경로와 함께 적는다. 같으면 빈 목록.
func Diff(kotlin, golang any) []string {
	var out []string
	diff("$", kotlin, golang, &out)
	return out
}

func diff(path string, k, g any, out *[]string) {
	switch kt := k.(type) {
	case map[string]any:
		gt, ok := g.(map[string]any)
		if !ok {
			*out = append(*out, fmt.Sprintf("%s: Kotlin %s, Go %s", path, show(k), show(g)))
			return
		}
		keys := map[string]bool{}
		for key := range kt {
			keys[key] = true
		}
		for key := range gt {
			keys[key] = true
		}
		sorted := make([]string, 0, len(keys))
		for key := range keys {
			sorted = append(sorted, key)
		}
		sort.Strings(sorted)
		for _, key := range sorted {
			kv, kok := kt[key]
			gv, gok := gt[key]
			switch {
			case !kok:
				*out = append(*out, fmt.Sprintf("%s.%s: Go 에만 있음 (%s)", path, key, show(gv)))
			case !gok:
				*out = append(*out, fmt.Sprintf("%s.%s: Kotlin 에만 있음 (%s)", path, key, show(kv)))
			default:
				diff(path+"."+key, kv, gv, out)
			}
		}
	case []any:
		gt, ok := g.([]any)
		if !ok {
			*out = append(*out, fmt.Sprintf("%s: Kotlin %s, Go %s", path, show(k), show(g)))
			return
		}
		if len(kt) != len(gt) {
			*out = append(*out, fmt.Sprintf("%s: 길이 Kotlin %d, Go %d", path, len(kt), len(gt)))
		}
		for i := 0; i < len(kt) && i < len(gt); i++ {
			diff(fmt.Sprintf("%s[%d]", path, i), kt[i], gt[i], out)
		}
	default:
		if show(k) != show(g) {
			*out = append(*out, fmt.Sprintf("%s: Kotlin %s, Go %s", path, show(k), show(g)))
		}
	}
}

func show(v any) string {
	b, _ := json.Marshal(v)
	s := string(b)
	if len(s) > 300 {
		s = s[:300] + "…"
	}
	return s
}
