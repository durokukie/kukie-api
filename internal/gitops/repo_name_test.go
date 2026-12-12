package gitops

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// Kotlin RepoNameTest
func TestParseRepoName(t *testing.T) {
	for _, in := range []string{
		"https://github.com/Acme/Kukie-Manifest",
		"https://github.com/acme/kukie-manifest.git",
		"https://github.com/acme/kukie-manifest/",
		"http://www.github.com/acme/kukie-manifest",
		"https://github.com/acme/kukie-manifest/tree/main/envs/dev",
		"git@github.com:acme/kukie-manifest.git",
		"git@github.com:Acme/Kukie-Manifest",
		"ssh://git@github.com/acme/kukie-manifest.git",
		"github.com/acme/kukie-manifest",
		"  acme/kukie-manifest  ",
	} {
		r, err := ParseRepoName(in)
		assert.NoError(t, err, in)
		assert.Equal(t, "acme/kukie-manifest", r.FullName(), in)
	}
	for _, in := range []string{
		"", "acme", "https://gitlab.com/acme/kukie-manifest", "git@gitlab.com:acme/kukie-manifest.git",
		"https://github.com/acme", "https://charts.example.com/acme/stable", "ftp://github.com/acme/kukie-manifest",
		"acme/..", "-acme/kukie-manifest", "acme/kukie manifest",
	} {
		_, err := ParseRepoName(in)
		assert.ErrorIs(t, err, ErrInvalidRepoURL, in)
	}
}
