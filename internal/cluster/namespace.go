package cluster

import (
	"net/http"
	"regexp"
	"strings"

	"github.com/durokukie/kukie-api/internal/apperr"
)

// ErrInvalidNamespace 는 Kotlin ClusterErrorCode.INVALID_NAMESPACE 다.
var ErrInvalidNamespace = apperr.New(http.StatusBadRequest, "INVALID_NAMESPACE",
	"namespace 는 소문자·숫자·하이픈으로 된 63자 이하 이름이어야 하며 kube- 로 시작할 수 없습니다.")

var dnsLabel = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

// NamespaceAllowed 는 Kukie 가 쓸 수 있는 namespace 이름인지 본다 (Kotlin NamespaceName.isAllowed).
// DNS label 꼴이고 63자 이하이며, kube- 로 시작하는 시스템 namespace 는 안 된다.
func NamespaceAllowed(namespace string) bool {
	return len(namespace) <= 63 && dnsLabel.MatchString(namespace) && !strings.HasPrefix(namespace, "kube-")
}
