package httpapi

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestRFDSafe(t *testing.T) {
	for path, safe := range map[string]bool{
		"/clusters/x/gpu/node-groups/gpu":      true,
		"/clusters/x/gpu/node-groups/bad.name": false,
		"/x/a..b":                              false,
		"/x/file.json":                         true,
		"/x/file.JSON":                         true,
		"/x/pic.png":                           true,
		"/x/a.":                                true,
		"/x/a;jsessionid=1.exe":                false,
		"/x/a.b/c":                             true,
		"/x/a%2Ename":                          false,
	} {
		assert.Equal(t, safe, rfdSafe(path), path)
	}
}
