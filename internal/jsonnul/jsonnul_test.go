package jsonnul

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestClean(t *testing.T) {
	raw := json.RawMessage(`{"a\u0000":["x\u0000y",12345678901234567890,true,null,{"b":"<&>"}]}`)
	got, err := Clean(raw)
	require.NoError(t, err)
	assert.JSONEq(t, `{"a�":["x�y",12345678901234567890,true,null,{"b":"<&>"}]}`, string(got))
	assert.Contains(t, string(got), "12345678901234567890", "큰 숫자도 글자 그대로")

	same := json.RawMessage(`{"a":1}`)
	got, err = Clean(same)
	require.NoError(t, err)
	assert.Equal(t, same, got)
}
