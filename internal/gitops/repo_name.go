package gitops

import (
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// RepoName 은 정규화한 GitHub 레포 이름(소문자 owner/repo)이다. 링크 모양이 달라도 같은 레포면 같은 값이다 (Kotlin RepoName).
type RepoName struct{ Owner, Name string }

// FullName 은 "owner/repo" 다.
func (r RepoName) FullName() string { return r.Owner + "/" + r.Name }

var (
	ownerPattern = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,38})$`)
	namePattern  = regexp.MustCompile(`^[a-z0-9._-]{1,100}$`)
	scpLike      = regexp.MustCompile(`^[^/@]+@([^:/]+):(.+)$`)
	schemePrefix = regexp.MustCompile(`^[a-z][a-z0-9+.-]*://`)
)

// ParseRepoName 은 https://github.com/o/r(.git), ssh://git@github.com/o/r.git, git@github.com:o/r.git, github.com/o/r, o/r 를 받는다.
// 브라우저 주소처럼 뒤에 경로(/tree/main/…)가 붙어 있으면 앞의 두 칸만 본다. GitHub 가 아니면 INVALID_REPO_URL.
func ParseRepoName(input string) (RepoName, error) {
	text := strings.ToLower(strings.TrimSpace(input))
	var (
		path string
		err  error
	)
	switch m := scpLike.FindStringSubmatch(text); {
	case m != nil:
		path, err = pathOn(m[1], m[2])
	case schemePrefix.MatchString(text):
		path, err = fromURL(text)
	default:
		path, err = fromBare(text)
	}
	if err != nil {
		return RepoName{}, err
	}
	var segments []string
	for _, s := range strings.Split(strings.Trim(path, "/"), "/") {
		if s != "" {
			segments = append(segments, s)
		}
	}
	if len(segments) < 2 {
		return RepoName{}, ErrInvalidRepoURL
	}
	owner, name := segments[0], strings.TrimSuffix(segments[1], ".git")
	if !ownerPattern.MatchString(owner) || !namePattern.MatchString(name) || name == "." || name == ".." {
		return RepoName{}, ErrInvalidRepoURL
	}
	return RepoName{Owner: owner, Name: name}, nil
}

func fromURL(text string) (string, error) {
	u, err := url.Parse(text)
	if err != nil || !slices.Contains([]string{"https", "http", "ssh", "git"}, u.Scheme) || u.Hostname() == "" {
		return "", ErrInvalidRepoURL
	}
	return pathOn(u.Hostname(), u.Path)
}

func fromBare(text string) (string, error) {
	first, rest, _ := strings.Cut(text, "/")
	if strings.Contains(first, ".") {
		return pathOn(first, rest)
	}
	return text, nil
}

func pathOn(host, path string) (string, error) {
	if strings.TrimPrefix(host, "www.") != "github.com" {
		return "", ErrInvalidRepoURL
	}
	return path, nil
}
