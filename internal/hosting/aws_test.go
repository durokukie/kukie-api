package hosting

import (
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/durokukie/kukie-api/internal/testsupport"
)

// 진짜 AWS SDK 호출을 가짜 S3·SQS(testsupport.FakeHostingAWS)로 보낸다. Kotlin 비교도 같은 가짜를 쓴다.
func TestAWSAgainstFake(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", "test")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "test")
	fake := testsupport.StartFakeHostingAWS()
	t.Cleanup(fake.Close)
	a, err := NewAWS(t.Context(), AWSConfig{Region: "ap-northeast-2", Bucket: "kukie-hosting-state", QueueURL: fake.QueueURL(),
		S3Endpoint: fake.URL, SQSEndpoint: fake.URL}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	require.NoError(t, err)

	fake.Put("apps/team/a.json", `{"version":1}`)
	fake.Put("apps/team/b.json", "x")
	fake.Put("deployments/team/a/g1/1.json", "1")
	fake.Put("deployments/team/b/g2/1.json", "1")
	fake.Put("logs/x/20260101T000000Z.log", "0123456789")

	keys, err := a.List(t.Context(), "apps/team/")
	require.NoError(t, err)
	assert.Equal(t, []string{"apps/team/a.json", "apps/team/b.json"}, keys)
	folders, err := a.ListFolders(t.Context(), "deployments/team/")
	require.NoError(t, err)
	assert.Equal(t, []string{"deployments/team/a/", "deployments/team/b/"}, folders)
	between, err := a.ListBetween(t.Context(), "apps/team/", "apps/team/a.json", "apps/team/b.json~")
	require.NoError(t, err)
	assert.Equal(t, []string{"apps/team/b.json"}, between)

	body, err := a.Read(t.Context(), "apps/team/a.json")
	require.NoError(t, err)
	assert.Equal(t, `{"version":1}`, *body)
	missing, err := a.Read(t.Context(), "nope")
	require.NoError(t, err)
	assert.Nil(t, missing)
	tail, err := a.ReadTail(t.Context(), "logs/x/20260101T000000Z.log", 3)
	require.NoError(t, err)
	assert.Equal(t, "789", *tail)

	size, err := a.Size(t.Context(), "logs/x/20260101T000000Z.log")
	require.NoError(t, err)
	assert.Equal(t, int64(10), *size)
	none, err := a.Size(t.Context(), "nope")
	require.NoError(t, err)
	assert.Nil(t, none)

	// 미리 서명한 주소로 올리고 받는다
	put, err := a.PresignPut(t.Context(), "uploads/team/a/x.tar.gz", 5, 10*time.Minute)
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(put, fake.URL+"/kukie-hosting-state/uploads/team/a/x.tar.gz?"), put)
	// Kotlin S3HostingUploadStoreTest: 크기와 형식을 서명해 다른 크기의 파일은 S3 가 거부한다
	assert.Contains(t, put, "X-Amz-SignedHeaders=content-length%3Bcontent-type%3Bhost", put)
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPut, put, strings.NewReader("hello"))
	req.Header.Set("Content-Type", uploadContentType)
	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	_ = res.Body.Close()
	get, err := a.PresignGet(t.Context(), "uploads/team/a/x.tar.gz", 10*time.Minute, "x.tar.gz")
	require.NoError(t, err)
	assert.Contains(t, get, "response-content-disposition=attachment")

	require.NoError(t, a.Send(t.Context(), joinCommand(Kukie([16]byte{1}))))
	msgs := fake.TakeMessages()
	require.Len(t, msgs, 1)
	assert.Equal(t, "join", msgs[0]["type"])

	fake.Do(func(f *testsupport.FakeHostingAWS) { f.FailS3, f.FailSQS = true, true })
	_, err = a.Read(t.Context(), "apps/team/a.json")
	assert.Equal(t, ErrUnavailable, err)
	assert.Equal(t, ErrUnavailable, a.Send(t.Context(), joinCommand(Kukie([16]byte{1}))))
}
