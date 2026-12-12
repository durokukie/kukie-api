package gitops

import (
	"crypto/x509"
	"encoding/pem"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/durokukie/kukie-api/internal/testsupport"
)

func newClient(t *testing.T, f *testsupport.FakeGitHub, key string) *GitHub {
	t.Helper()
	g, err := NewGitHub(GitHubConfig{AppID: f.AppID, PrivateKey: key, APIURL: f.URL, WebURL: f.URL, ClientID: "cid", ClientSecret: "cs"},
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	require.NoError(t, err)
	return g
}

// Kotlin GitHubAppCredentialsTest
func TestAppJWT(t *testing.T) {
	f := testsupport.NewFakeGitHub(t)
	g := newClient(t, f, f.PEM)
	start := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	now := start
	g.now = func() time.Time { return now }

	// GitHub 가 준 PKCS#1 키로 App ID 를 발급자로 한 10분짜리 RS256 JWT
	value, err := g.AppJWT()
	require.NoError(t, err)
	var c jwt.RegisteredClaims
	_, err = jwt.ParseWithClaims(value, &c, func(*jwt.Token) (any, error) { return &g.key.PublicKey, nil },
		jwt.WithValidMethods([]string{"RS256"}), jwt.WithTimeFunc(func() time.Time { return now }))
	require.NoError(t, err)
	assert.Equal(t, strconv.FormatInt(f.AppID, 10), c.Issuer)
	assert.True(t, start.Add(-time.Minute).Equal(c.IssuedAt.Time), "시계가 어긋나도 받게 1분 당긴다")
	assert.Equal(t, 10*time.Minute, c.ExpiresAt.Sub(c.IssuedAt.Time))

	// 만료 1분 전까지 다시 쓰고 그 뒤에는 새로 서명한다
	now = start.Add(8*time.Minute - time.Second)
	again, _ := g.AppJWT()
	assert.Equal(t, value, again)
	now = start.Add(8 * time.Minute)
	renewed, _ := g.AppJWT()
	assert.NotEqual(t, value, renewed)

	// 줄바꿈이 글자로 들어온 PKCS#8 키도 읽는다
	der, err := x509.MarshalPKCS8PrivateKey(g.key)
	require.NoError(t, err)
	pkcs8 := strings.ReplaceAll(string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})), "\n", `\n`)
	assert.Equal(t, g.key.N, newClient(t, f, pkcs8).key.N)
	_, err = NewGitHub(GitHubConfig{AppID: 1, PrivateKey: "not a key"}, nil)
	assert.Error(t, err)
}

// Kotlin RestGitHubAppGatewayTest
func TestGitHubClient(t *testing.T) {
	f := testsupport.NewFakeGitHub(t)
	g := newClient(t, f, f.PEM)
	ctx := t.Context()
	f.Install(7, time.Time{}, "Acme/Manifests", "acme/apps")
	repoID := f.RepoID(7, "acme/manifests")

	// 레포 id 로 범위를 좁힌 설치 토큰을 받고 남은 시간 동안 다시 쓴다
	first, err := g.IssueRepoTokenByID(ctx, 7, repoID)
	require.NoError(t, err)
	assert.Equal(t, "acme/manifests", first.Repository.FullName())
	assert.Equal(t, repoID, first.RepositoryID)
	again, err := g.IssueRepoTokenByID(ctx, 7, repoID)
	require.NoError(t, err)
	assert.Equal(t, first.Token, again.Token)
	assert.Len(t, f.TokenRequests, 1)
	// 남은 시간이 30분보다 짧으면 새로 받는다
	g.now = func() time.Time { return time.Now().Add(31 * time.Minute) }
	renewed, err := g.IssueRepoTokenByID(ctx, 7, repoID)
	require.NoError(t, err)
	assert.NotEqual(t, first.Token, renewed.Token)
	g.now = time.Now

	// 레포 이름으로 받을 때는 owner 를 뺀 이름만 보낸다
	apps := RepoName{"acme", "apps"}
	t2, err := g.IssueRepoTokenByName(ctx, 7, apps)
	require.NoError(t, err)
	assert.Equal(t, apps, t2.Repository)
	assert.Equal(t, `{"repositories":["apps"],"repository_ids":null}`, f.TokenRequests[len(f.TokenRequests)-1])

	// 설치가 레포를 볼 수 없으면 설치 안 됨, 정지된 설치는 정지됨
	_, err = g.IssueRepoTokenByName(ctx, 7, RepoName{"acme", "secret"})
	assert.ErrorIs(t, err, ErrAppNotInstalled)
	_, err = g.IssueRepoTokenByID(ctx, 404, 1)
	assert.ErrorIs(t, err, ErrAppNotInstalled)
	f.Install(9, time.Time{}, "acme/frozen")
	f.Suspend(9)
	_, err = g.IssueRepoTokenByID(ctx, 9, f.RepoID(9, "acme/frozen"))
	assert.ErrorIs(t, err, ErrAppSuspended)

	// 우리 앱의 설치면 계정과 레포 고르기 방식을 읽는다. 다른 앱의 설치이거나 없는 설치는 없는 것으로 본다
	info, err := g.FindInstallation(ctx, 7)
	require.NoError(t, err)
	assert.Equal(t, InstallationInfo{InstallationID: 7, AccountLogin: "acme", AccountType: "Organization",
		RepositorySelection: "selected", CreatedAt: info.CreatedAt}, *info)
	frozen, _ := g.FindInstallation(ctx, 9)
	assert.True(t, frozen.Suspended)
	f.Other(8, "other/repo")
	for _, id := range []int64{8, 404} {
		info, err = g.FindInstallation(ctx, id)
		assert.NoError(t, err)
		assert.Nil(t, info, id)
	}
	id, err := g.FindRepoInstallationID(ctx, RepoName{"acme", "apps"})
	assert.Equal(t, []any{int64(7), nil}, []any{id, err})
	id, _ = g.FindRepoInstallationID(ctx, RepoName{"other", "repo"})
	assert.Zero(t, id, "다른 앱의 설치")
	id, _ = g.FindRepoInstallationID(ctx, RepoName{"nobody", "repo"})
	assert.Zero(t, id)

	// 설치의 레포 목록: 잠깐 쓸 토큰으로 읽고 거둔다
	repos, err := g.InstallationRepositories(ctx, 7)
	require.NoError(t, err)
	assert.Equal(t, []RepoName{{"acme", "manifests"}, {"acme", "apps"}}, repos)

	// 연결을 끊으면 들고 있던 토큰을 그 토큰으로 거둔다 (없으면 아무것도 안 한다)
	revokedBefore := len(f.Revoked)
	g.RevokeRepoToken(ctx, 7, repoID)
	assert.Equal(t, renewed.Token, f.Revoked[len(f.Revoked)-1])
	g.RevokeRepoToken(ctx, 7, repoID)
	assert.Len(t, f.Revoked, revokedBefore+1)

	// 사용자 인증 code 로 그 사용자가 접근할 수 있는 우리 앱 설치를 찾고 사용자 토큰은 거둔다
	f.UserCode("good", 7, 8)
	ids, err := g.UserInstallationIDs(ctx, "good")
	require.NoError(t, err)
	assert.Equal(t, map[int64]bool{7: true}, ids, "다른 앱의 설치(8)는 뺀다")
	assert.Equal(t, 1, f.RevokedUsers)
	ids, err = g.UserInstallationIDs(ctx, "wrong")
	assert.NoError(t, err)
	assert.Empty(t, ids, "틀린 code 면 접근할 수 있는 설치가 없다")

	// GitHub 이 이상하면 502
	broken := newClient(t, f, f.PEM)
	broken.apiURL = "http://127.0.0.1:1"
	_, err = broken.FindInstallation(ctx, 7)
	assert.ErrorIs(t, err, ErrUnavailable)
}
