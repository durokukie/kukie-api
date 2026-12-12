package cluster

import (
	_ "embed"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode"
)

// AWS 연결 템플릿 v7 파라미터 이름 (Kotlin AwsAccessTemplate)
const (
	awsParamIssuerURL         = "KukieIssuerUrl"
	awsParamSubject           = "KukieSubject"
	awsParamExternalID        = "ExternalId"
	awsParamAccessLevel       = "AccessLevel"
	awsParamAllowedNamespaces = "AllowedNamespaces"
	awsParamGPUNodeControl    = "GpuNodeControl"
	awsParamGPUClusterPattern = "GpuClusterPattern"
)

// awsAccessTemplateV7 은 kukie-infra 의 고객 템플릿 v7 사본이다 (Kotlin src/main/resources/aws/kukie-access-v7.yaml 과 같은 글자).
//
//go:embed templates/aws/kukie-access-v7.yaml
var awsAccessTemplateV7 string

var (
	templateParameter = regexp.MustCompile(`^  ([A-Za-z0-9]+):\s*(#.*)?$`)
	templateProperty  = regexp.MustCompile(`^    ([A-Za-z]+):.*$`)
	// 큰따옴표 안에 넣으므로 " 와 \ 와 줄바꿈만 막으면 되지만, 템플릿 값에 필요한 글자만 받는다.
	// * 와 ? 는 AllowedNamespaces·GpuClusterPattern 패턴에 쓰이고, 빈 값은 GpuClusterPattern 의 "적지 않음"이다
	templateSafeValue = regexp.MustCompile(`^[A-Za-z0-9:/._*?-]*$`)
	lineBreak         = regexp.MustCompile(`\r\n|\n|\r`)
)

// fillAWSTemplate 은 Kotlin AwsAccessTemplate.fill 이다. 템플릿에는 !Sub 같은 태그가 있어 YAML 로 읽고 다시 쓰지 않고,
// 최상위 Parameters 안의 그 파라미터 블록에서 `Default:` 줄만 바꾸거나(없으면 `Type:` 줄 뒤에) 넣는다. 나머지 글자는 그대로다.
// 파라미터가 템플릿에 없거나 값에 YAML 을 깰 글자가 있으면 오류다.
func fillAWSTemplate(template string, defaults map[string]string) (string, error) {
	for name, value := range defaults {
		if !templateSafeValue.MatchString(value) {
			return "", fmt.Errorf("%s 값에 쓸 수 없는 글자가 있다", name)
		}
	}
	lines := lineBreak.Split(template, -1)
	parametersAt := -1
	for i, l := range lines {
		if strings.TrimRightFunc(l, unicode.IsSpace) == "Parameters:" {
			parametersAt = i
			break
		}
	}
	if parametersAt < 0 {
		return "", fmt.Errorf("템플릿에 Parameters 가 없다")
	}
	parametersEnd := len(lines)
	for i := parametersAt + 1; i < len(lines); i++ {
		if !isBlank(lines[i]) && !strings.HasPrefix(lines[i], " ") && !strings.HasPrefix(lines[i], "#") {
			parametersEnd = i
			break
		}
	}

	missing := map[string]bool{}
	for name := range defaults {
		missing[name] = true
	}
	// 뒤에서부터 넣어야 앞 블록의 줄 번호가 밀리지 않는다
	for start := parametersEnd - 1; start > parametersAt; start-- {
		m := templateParameter.FindStringSubmatch(lines[start])
		if m == nil {
			continue
		}
		name := m[1]
		value, ok := defaults[name]
		if !ok {
			continue
		}
		delete(missing, name)
		end := parametersEnd
		for i := start + 1; i < parametersEnd; i++ {
			if !isBlank(lines[i]) && !strings.HasPrefix(lines[i], "   ") {
				end = i
				break
			}
		}
		defaultLine := `    Default: "` + value + `"`
		defaultAt, typeAt := -1, -1
		for i := start + 1; i < end; i++ {
			p := templateProperty.FindStringSubmatch(lines[i])
			if p == nil {
				continue
			}
			if p[1] == "Default" && defaultAt < 0 {
				defaultAt = i
			}
			if p[1] == "Type" && typeAt < 0 {
				typeAt = i
			}
		}
		switch {
		case defaultAt >= 0:
			// Default 값이 다음 줄로 이어지면(블록 스칼라나 여섯 칸 들여쓴 줄) 바꾸지 않는다
			if defaultAt+1 < end && strings.HasPrefix(lines[defaultAt+1], "      ") {
				return "", fmt.Errorf("%s 의 Default 가 여러 줄이다", name)
			}
			lines[defaultAt] = defaultLine
		case typeAt >= 0:
			lines = append(lines[:typeAt+1], append([]string{defaultLine}, lines[typeAt+1:]...)...)
		default:
			return "", fmt.Errorf("%s 에 Type 이 없다", name)
		}
	}
	if len(missing) > 0 {
		names := make([]string, 0, len(missing))
		for name := range missing {
			names = append(names, name)
		}
		sort.Strings(names)
		return "", fmt.Errorf("템플릿에 파라미터가 없다: %v", names)
	}
	return strings.Join(lines, "\n"), nil
}

// isBlank 는 Kotlin String.isBlank 다.
func isBlank(s string) bool { return strings.TrimFunc(s, unicode.IsSpace) == "" }
