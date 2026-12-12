package compare

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// Route 는 메서드와 경로다. 경로 변수 이름은 지운다 (/teams/{teamId} → /teams/{}).
type Route struct{ Method, Path string }

var pathParam = regexp.MustCompile(`\{[^}]*\}`)

// Routes 는 OpenAPI 문서(JSON)의 경로들이다.
func Routes(doc []byte) ([]Route, error) {
	var spec struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(doc, &spec); err != nil {
		return nil, err
	}
	var out []Route
	for path, ops := range spec.Paths {
		for method := range ops {
			switch m := strings.ToUpper(method); m {
			case "GET", "POST", "PUT", "PATCH", "DELETE":
				out = append(out, Route{m, pathParam.ReplaceAllString(strings.TrimRight(path, "/"), "{}")})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Path != out[j].Path {
			return out[i].Path < out[j].Path
		}
		return out[i].Method < out[j].Method
	})
	return out, nil
}

// CoverageGroup 은 경로 앞부분 하나(도메인)의 옮긴 정도다.
type CoverageGroup struct {
	Name           string
	Kotlin, Ported int
	Missing        []Route
}

// Coverage 는 Kotlin 경로 중 Go 에 있는 것을 센다. goOnly 는 Kotlin 에 없는 Go 경로다.
func Coverage(kotlin, golang []Route) (groups []CoverageGroup, goOnly []Route) {
	has := map[Route]bool{}
	for _, r := range golang {
		has[r] = true
	}
	inKotlin := map[Route]bool{}
	byName := map[string]*CoverageGroup{}
	for _, r := range kotlin {
		inKotlin[r] = true
		name := group(r.Path)
		g, ok := byName[name]
		if !ok {
			g = &CoverageGroup{Name: name}
			byName[name] = g
		}
		g.Kotlin++
		if has[r] {
			g.Ported++
		} else {
			g.Missing = append(g.Missing, r)
		}
	}
	for _, g := range byName {
		groups = append(groups, *g)
	}
	sort.Slice(groups, func(i, j int) bool { return groups[i].Name < groups[j].Name })
	for _, r := range golang {
		if !inKotlin[r] {
			goOnly = append(goOnly, r)
		}
	}
	return groups, goOnly
}

// group 은 경로의 도메인 이름이다: 첫 마디, /internal/x 와 /clusters/{}/x 는 둘째 마디까지.
func group(path string) string {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	switch {
	case len(parts) >= 2 && parts[0] == "internal":
		return "internal/" + parts[1]
	case len(parts) >= 3 && parts[0] == "clusters" && parts[1] == "{}":
		return "clusters/{}/" + parts[2]
	case len(parts) >= 2 && parts[0] == "clusters" && parts[1] != "{}":
		return "clusters/" + parts[1]
	}
	return parts[0]
}

// CoverageReport 는 경로 지도를 Markdown 으로 쓴다.
func CoverageReport(groups []CoverageGroup, goOnly []Route) string {
	var b strings.Builder
	total, ported := 0, 0
	for _, g := range groups {
		total += g.Kotlin
		ported += g.Ported
	}
	fmt.Fprintf(&b, "\n## 경로 지도 (Kotlin OpenAPI ↔ Go OpenAPI)\n\nKotlin 경로 %d 개 중 **%d 개 옮김**, %d 개 아직 (Go 에서는 404).\n\n", total, ported, total-ported)
	b.WriteString("| 묶음 | Kotlin | 옮김 | 아직 |\n| -- | --: | --: | -- |\n")
	for _, g := range groups {
		missing := make([]string, len(g.Missing))
		for i, r := range g.Missing {
			missing[i] = "`" + r.Method + " " + r.Path + "`"
		}
		mark := ""
		if g.Ported == g.Kotlin {
			mark = "✅"
		}
		fmt.Fprintf(&b, "| %s %s | %d | %d | %s |\n", g.Name, mark, g.Kotlin, g.Ported, strings.Join(missing, " "))
	}
	if len(goOnly) > 0 {
		b.WriteString("\nKotlin 문서에 없는 Go 경로 (Kotlin 이 문서에서 숨긴 경로이거나 Go 만의 것):\n\n")
		for _, r := range goOnly {
			fmt.Fprintf(&b, "- `%s %s`\n", r.Method, r.Path)
		}
	}
	return b.String()
}
