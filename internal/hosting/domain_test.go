package hosting

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Kotlin HostingIdentityTest 를 옮겼다.
func TestIdentity(t *testing.T) {
	gh := IdentityOf(uuid.New(), ptr(int64(127021195)), ptr("Recklehs"))
	assert.Equal(t, Identity{ID: 127021195, Login: "Recklehs"}, gh)
	assert.Equal(t, "recklehs", gh.Team())
	assert.True(t, gh.GitHub())

	id := uuid.MustParse("019a8b3c-1d2e-7f00-8a1b-2c3d4e5f6a7b")
	k := IdentityOf(id, nil, nil)
	assert.Equal(t, Kukie(id), k)
	assert.False(t, k.GitHub())
	assert.Regexp(t, `^u-[0-9a-z]{10}$`, k.Login)
	assert.Equal(t, k.Login, k.Team())
	assert.Less(t, k.ID, int64(9_007_199_254_740_992))

	ids, teams := map[int64]bool{}, map[string]bool{}
	for range 1000 {
		i := Kukie(uuid.New())
		ids[i.ID], teams[i.Team()] = true, true
	}
	assert.Len(t, ids, 1000)
	assert.Len(t, teams, 1000)
}

func commandJSON(t *testing.T, c HostingCommand) map[string]any {
	t.Helper()
	raw, err := json.Marshal(c)
	require.NoError(t, err)
	var v map[string]any
	require.NoError(t, json.Unmarshal(raw, &v))
	return v
}

// Kotlin HostingCommandTest 를 옮겼다 (업로드 명령은 에이전트 배포와 함께).
func TestCommandShape(t *testing.T) {
	app := &HostingApp{Version: 1, Owner: HostingAccount{ID: 127021195, Login: ptr("Recklehs")}, Repo: &HostingRepo{ID: ptr(int64(1)), FullName: "Recklehs/shop"},
		Team: "recklehs", App: "shop", Generation: "20261101T031500Z"}
	del := commandJSON(t, commandOf(cmdDelete, app))
	assert.EqualValues(t, 1, del["version"])
	assert.Equal(t, "delete", del["type"])
	assert.EqualValues(t, 127021195, del["owner"].(map[string]any)["id"])
	assert.Equal(t, map[string]any{"id": nil, "fullName": "Recklehs/shop"}, del["repo"])
	assert.Equal(t, "recklehs", del["team"])
	assert.Equal(t, "shop", del["app"])
	assert.Equal(t, "20261101T031500Z", del["generation"])
	assert.NotContains(t, del, "target")
	assert.Regexp(t, `^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z$`, del["at"], "초까지만")

	account := Identity{ID: 127021195, Login: "Recklehs"}
	deploy := deployCommand(account, "Recklehs/Shop")
	dj := commandJSON(t, deploy)
	assert.Equal(t, "deploy", dj["type"])
	assert.Equal(t, "recklehs", dj["team"])
	assert.NotContains(t, dj, "app")
	assert.NotContains(t, dj, "generation")
	assert.Equal(t, "_new", deploy.Target())

	uploaded := &HostingApp{Version: 1, Owner: HostingAccount{ID: 127021195, Login: ptr("Recklehs")}, Source: &HostingSource{Type: "upload"}, Team: "recklehs",
		App: "my-shop", Generation: "20261113T021500Z"}
	assert.True(t, uploaded.Uploaded())
	cj := commandJSON(t, connectCommand(account, uploaded, "Recklehs/shop-frontend"))
	assert.Equal(t, "connect", cj["type"])
	assert.Equal(t, "Recklehs", cj["owner"].(map[string]any)["login"])
	assert.Equal(t, map[string]any{"id": nil, "fullName": "Recklehs/shop-frontend"}, cj["repo"])
	assert.Equal(t, "20261113T021500Z", cj["generation"])
	ud := commandJSON(t, commandOf(cmdDelete, uploaded))
	assert.NotContains(t, ud, "repo")
	assert.Equal(t, "20261113T021500Z", ud["generation"])

	join := commandJSON(t, joinCommand(account))
	assert.Equal(t, "join", join["type"])
	assert.Equal(t, map[string]any{"id": float64(127021195), "login": "Recklehs", "type": nil}, join["owner"])
	assert.NotContains(t, join, "app")
	assert.NotContains(t, join, "repo")

	export := dbExportCommand(account, time.Date(2026, 11, 20, 1, 2, 3, 400, time.UTC))
	assert.Regexp(t, `^20261120T010203Z-[0-9a-f]{8}$`, export.CommandID)
	assert.Equal(t, "2026-11-20T01:02:03Z", export.At.String())
}

func TestCodes(t *testing.T) {
	assert.Equal(t, "ABCDEFGH", normalizeCode("abcd-efgh "))
	assert.Equal(t, "ABCD-EFGH", displayCode("ABCDEFGH"))
	assert.Regexp(t, `^[A-HJ-NP-Z2-9]{8}$`, newCode())
}

// GetHostingRuntimeLogService 의 줄 시각 읽기.
func TestRuntimeLogLines(t *testing.T) {
	at, ok := stampOf("[web-1] 2026-11-20T01:02:03.5Z hello")
	require.True(t, ok)
	assert.Equal(t, time.Date(2026, 11, 20, 1, 2, 3, 5e8, time.UTC), at.UTC())
	_, ok = stampOf("2026-11-20T01:02:03Z")
	assert.True(t, ok)
	_, ok = stampOf("배포기 안내")
	assert.False(t, ok)
	_, ok = stampOf("[broken 2026-11-20T01:02:03Z")
	assert.False(t, ok)
	assert.Equal(t, []string{"a", "b", "c", ""}, splitLines("a\r\nb\rc\n"))
}

func TestDecodeLogin(t *testing.T) {
	id := uuid.New()
	l := agentLogin{Code: "ABCDEFGH", Status: loginApproved, RequestedAt: time.Date(2026, 11, 20, 1, 2, 3, 0, time.UTC), UserID: &id}
	assert.Equal(t, "APPROVED|ABCDEFGH|2026-11-20T01:02:03Z|"+id.String(), encodeLogin(l))
	back, err := decodeLogin(encodeLogin(l))
	require.NoError(t, err)
	assert.Equal(t, l.Code, back.Code)
	assert.Equal(t, id, *back.UserID)
}
