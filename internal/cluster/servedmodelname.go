package cluster

import (
	"regexp"
	"strings"
)

// ModelPattern 은 ServedModel CRD 의 spec.source.huggingface 와 같은 규칙이다 (Kotlin ServedModelName.MODEL_PATTERN).
const ModelPattern = `^[A-Za-z0-9][A-Za-z0-9._-]*/[A-Za-z0-9][A-Za-z0-9._-]*$`

var (
	modelRegexp = regexp.MustCompile(ModelPattern)
	// 오퍼레이터가 "<이름>-download-<8자>" Job 을 만든다. Job 이름이 63자를 넘으면 만들지 못한다
	servedNameMaxLength  = 45
	servedNameNotAllowed = regexp.MustCompile(`[^a-z0-9]+`)
	kubernetesName       = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)
)

// ServedModelName 은 org/name 의 name 을 쿠버네티스 이름으로 줄인다. 오퍼레이터가 같은 이름의 Service 도 만들어 숫자로 시작할 수 없다
// (Kotlin ServedModelName.of).
func ServedModelName(model string) string {
	name := model
	if i := strings.Index(model, "/"); i >= 0 {
		name = model[i+1:]
	}
	name = strings.Trim(servedNameNotAllowed.ReplaceAllString(strings.ToLower(name), "-"), "-")
	if name != "" && name[0] >= '0' && name[0] <= '9' {
		name = "m-" + name
	}
	if len(name) > servedNameMaxLength {
		name = name[:servedNameMaxLength]
	}
	return strings.TrimRight(name, "-")
}

// ValidServedName 은 쿠버네티스 이름인지다 (Kotlin ServedModelName.valid).
func ValidServedName(name string) bool { return kubernetesName.MatchString(name) }

// ValidModel 은 허깅페이스 org/name 모양인지다 (Kotlin ServedModelName.validModel).
func ValidModel(model string) bool { return modelRegexp.MatchString(model) }
