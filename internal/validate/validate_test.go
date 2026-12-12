package validate

import (
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestChecks(t *testing.T) {
	assert.Equal(t, Check("must not be blank"), NotBlank(" \t\n"))
	assert.Equal(t, Check(""), NotBlank(" "), "NBSP 는 Java trim 이 지우지 않는다")
	assert.Equal(t, Check("size must be between 0 and 50"), Size(strings.Repeat("가", 51), 0, 50))
	assert.Equal(t, Check(""), Size(strings.Repeat("가", 50), 0, 50))
	assert.Equal(t, Check("size must be between 0 and 3"), Size("😀😀", 0, 3), "이모지는 UTF-16 두 단위")
	assert.Equal(t, Check(""), SizePtr(nil, 1, 2))
	assert.Equal(t, Check("x"), Matches("ab", regexp.MustCompile(`a`), "x"), "전체가 맞아야 한다")
	assert.Equal(t, Check("must be greater than 0"), Positive(0))
	assert.Equal(t, Check("must be true"), AssertTrue(false))
	// Hibernate Validator 9.1.0 으로 직접 돌려 본 결과 (OK = 통과)
	golden := map[string]bool{
		"": true, "bob@example.com": true, "a@b": true, "first.last+tag@sub.example.co.kr": true, "한글@example.com": true,
		"not-an-email": false, "@example.com": false, "bob@": false, "a b@example.com": false, "bob@exa mple.com": false,
		"a..b@example.com": false, " bob@example.com ": false, "bob@-example.com": false, "bob@example-.com": false,
		"bob@ex--ample.com": true, `"a b"@example.com`: true, "bob@[127.0.0.1]": true, "bob@example.com.": false,
		"bob.@example.com": false, ".bob@example.com": false, "Bob@Example.COM": true, "a@b@c.com": false,
		"bob@😀.com": false, "😀@example.com": false, "bob@exa_mple.com": true,
		"x@" + strings.Repeat("a", 64) + ".com": false, strings.Repeat("a", 65) + "@x.com": false,
	}
	for in, ok := range golden {
		want := Check("must be a well-formed email address")
		if ok {
			want = ""
		}
		assert.Equal(t, want, Email(in), in)
	}
	err := First(NotBlank("x"), Size("xyz", 0, 2), NotBlank(""))
	assert.EqualError(t, err, "BAD_REQUEST: size must be between 0 and 2")
	assert.NoError(t, First(NotBlank("x")))
}
