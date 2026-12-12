package hosting

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

// StateStore 는 배포기가 상태 파일을 적는 버킷이다. 서버는 읽기만 한다 (Kotlin HostingStateStore).
type StateStore interface {
	// List 는 prefix 아래의 키를 이름순으로 준다.
	List(ctx context.Context, prefix string) ([]string, error)
	// ListFolders 는 prefix 바로 아래의 폴더(/ 로 끝남)를 이름순으로 준다.
	ListFolders(ctx context.Context, prefix string) ([]string, error)
	// ListBetween 은 prefix 아래에서 startAfter 보다 뒤이고 until 이하인 키를 이름순으로 준다.
	ListBetween(ctx context.Context, prefix, startAfter, until string) ([]string, error)
	// Read 는 파일이 없으면 (nil, nil) 이다.
	Read(ctx context.Context, key string) (*string, error)
	// ReadTail 은 파일의 끝 bytes 바이트만. 없으면 (nil, nil).
	ReadTail(ctx context.Context, key string, bytes int) (*string, error)
	// PresignGet 은 브라우저가 서버를 거치지 않고 받을 주소다. filename 으로 저장된다.
	PresignGet(ctx context.Context, key string, ttl time.Duration, filename string) (string, error)
}

// UploadStore 는 에이전트가 올리는 폴더(상태 버킷의 uploads/)다 (Kotlin HostingUploadStore).
type UploadStore interface {
	// PresignPut 은 bytes 와 다른 크기는 S3 가 거부하도록 Content-Length 를 서명한다.
	PresignPut(ctx context.Context, key string, bytes int64, ttl time.Duration) (string, error)
	// Size 는 올라온 파일의 크기다. 없으면 nil.
	Size(ctx context.Context, key string) (*int64, error)
}

// CommandQueue 는 배포기가 명령을 꺼내 가는 큐다 (Kotlin HostingCommandQueue).
type CommandQueue interface {
	Send(ctx context.Context, c HostingCommand) error
}

// uploadContentType 은 Kotlin S3HostingUploadStore.CONTENT_TYPE 이다.
const uploadContentType = "application/gzip"

// apiCallTimeout 은 Kotlin 의 apiCallTimeout(10초)이다.
const apiCallTimeout = 10 * time.Second

// AWSConfig 는 S3·SQS 를 부를 설정이다.
type AWSConfig struct {
	Region, Bucket, QueueURL string
	// S3Endpoint·SQSEndpoint 가 있으면 그 주소를 부른다 (시험·비교의 가짜). S3 는 경로 방식으로 부른다.
	S3Endpoint, SQSEndpoint string
}

// AWS 는 S3 상태 버킷과 SQS 명령 큐다 (Kotlin S3HostingStateStore·S3HostingUploadStore·SqsHostingCommandQueue).
type AWS struct {
	s3      *s3.Client
	presign *s3.PresignClient
	sqs     *sqs.Client
	bucket  string
	queue   string
	logger  *slog.Logger
}

// NewAWS 를 만든다. 자격 증명은 SDK 기본 순서(IRSA·환경 변수)로 찾는다.
func NewAWS(ctx context.Context, c AWSConfig, logger *slog.Logger) (*AWS, error) {
	cfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(c.Region))
	if err != nil {
		return nil, err
	}
	s3Client := s3.NewFromConfig(cfg, func(o *s3.Options) {
		// 배포기가 체크섬 없이 올린 파일마다 "검증하지 않음" 로그를 남기지 않는다
		o.DisableLogOutputChecksumValidationSkipped = true
		if c.S3Endpoint != "" {
			o.BaseEndpoint = aws.String(c.S3Endpoint)
			o.UsePathStyle = true
		}
	})
	sqsClient := sqs.NewFromConfig(cfg, func(o *sqs.Options) {
		if c.SQSEndpoint != "" {
			o.BaseEndpoint = aws.String(c.SQSEndpoint)
		}
	})
	return &AWS{s3: s3Client, presign: s3.NewPresignClient(s3Client), sqs: sqsClient, bucket: c.Bucket, queue: c.QueueURL, logger: logger}, nil
}

// call 은 SDK 오류를 502 HOSTING_UNAVAILABLE 로 바꾼다 (Kotlin call).
func (a *AWS) call(err error, what string) error {
	if err == nil {
		return nil
	}
	a.logger.Warn(what, "error", err)
	return ErrUnavailable
}

func notFound(err error) bool {
	var noKey *s3types.NoSuchKey
	var notFound *s3types.NotFound
	var resp *smithyhttp.ResponseError
	return errors.As(err, &noKey) || errors.As(err, &notFound) || (errors.As(err, &resp) && resp.HTTPStatusCode() == http.StatusNotFound)
}

// List 는 ListObjectsV2 의 모든 쪽을 읽는다.
func (a *AWS) List(ctx context.Context, prefix string) ([]string, error) {
	return a.listBetween(ctx, prefix, "", "")
}

// ListFolders 는 / 로 나눈 공통 접두어다.
func (a *AWS) ListFolders(ctx context.Context, prefix string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, apiCallTimeout)
	defer cancel()
	out := []string{}
	p := s3.NewListObjectsV2Paginator(a.s3, &s3.ListObjectsV2Input{Bucket: &a.bucket, Prefix: &prefix, Delimiter: aws.String("/")})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return nil, a.call(err, "호스팅 상태 버킷을 읽지 못했습니다")
		}
		for _, cp := range page.CommonPrefixes {
			out = append(out, aws.ToString(cp.Prefix))
		}
	}
	return out, nil
}

// ListBetween 은 쪽을 필요한 만큼만 받는다: 앱 로그는 한 달에 수만 개가 될 수 있다.
func (a *AWS) ListBetween(ctx context.Context, prefix, startAfter, until string) ([]string, error) {
	return a.listBetween(ctx, prefix, startAfter, until)
}

func (a *AWS) listBetween(ctx context.Context, prefix, startAfter, until string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, apiCallTimeout)
	defer cancel()
	in := &s3.ListObjectsV2Input{Bucket: &a.bucket, Prefix: &prefix}
	if startAfter != "" {
		in.StartAfter = &startAfter
	}
	out := []string{}
	p := s3.NewListObjectsV2Paginator(a.s3, in)
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return nil, a.call(err, "호스팅 상태 버킷을 읽지 못했습니다")
		}
		for _, o := range page.Contents {
			k := aws.ToString(o.Key)
			if until != "" && k > until {
				return out, nil
			}
			out = append(out, k)
		}
	}
	return out, nil
}

// Read 는 파일 전체다. ponytail: 빌드 로그(최대 10MB)를 통째로 메모리에 올린다 (Kotlin 과 같다).
func (a *AWS) Read(ctx context.Context, key string) (*string, error) {
	return a.get(ctx, key, nil)
}

// ReadTail 은 끝 bytes 바이트다. 앞쪽이 잘려 UTF-8 글자 중간에서 시작할 수 있어, 깨진 첫 글자는 대체 문자로 읽힌다.
func (a *AWS) ReadTail(ctx context.Context, key string, bytes int) (*string, error) {
	return a.get(ctx, key, aws.String("bytes=-"+itoa(bytes)))
}

func (a *AWS) get(ctx context.Context, key string, rng *string) (*string, error) {
	ctx, cancel := context.WithTimeout(ctx, apiCallTimeout)
	defer cancel()
	res, err := a.s3.GetObject(ctx, &s3.GetObjectInput{Bucket: &a.bucket, Key: &key, Range: rng})
	if err != nil {
		if notFound(err) {
			return nil, nil
		}
		return nil, a.call(err, "호스팅 상태 버킷을 읽지 못했습니다")
	}
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, a.call(err, "호스팅 상태 버킷을 읽지 못했습니다")
	}
	s := utf8String(raw)
	return &s, nil
}

// PresignGet 은 내려받기 주소다.
func (a *AWS) PresignGet(ctx context.Context, key string, ttl time.Duration, filename string) (string, error) {
	req, err := a.presign.PresignGetObject(ctx, &s3.GetObjectInput{Bucket: &a.bucket, Key: &key,
		ResponseContentDisposition: aws.String(`attachment; filename="` + filename + `"`)}, s3.WithPresignExpires(ttl))
	if err != nil {
		return "", a.call(err, "호스팅 상태 버킷을 읽지 못했습니다")
	}
	return req.URL, nil
}

// PresignPut 은 올릴 주소다.
func (a *AWS) PresignPut(ctx context.Context, key string, bytes int64, ttl time.Duration) (string, error) {
	req, err := a.presign.PresignPutObject(ctx, &s3.PutObjectInput{Bucket: &a.bucket, Key: &key, ContentLength: &bytes,
		ContentType: aws.String(uploadContentType)}, s3.WithPresignExpires(ttl))
	if err != nil {
		return "", a.call(err, "호스팅 업로드 버킷을 쓰지 못했습니다")
	}
	return req.URL, nil
}

// Size 는 HeadObject 다. HeadObject 는 본문이 없어 없는 키도 404 로만 온다.
func (a *AWS) Size(ctx context.Context, key string) (*int64, error) {
	ctx, cancel := context.WithTimeout(ctx, apiCallTimeout)
	defer cancel()
	res, err := a.s3.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &a.bucket, Key: &key})
	if err != nil {
		if notFound(err) {
			return nil, nil
		}
		return nil, a.call(err, "호스팅 업로드 버킷을 쓰지 못했습니다")
	}
	n := aws.ToInt64(res.ContentLength)
	return &n, nil
}

// Send 는 명령을 JSON 으로 큐에 넣는다.
func (a *AWS) Send(ctx context.Context, c HostingCommand) error {
	ctx, cancel := context.WithTimeout(ctx, apiCallTimeout)
	defer cancel()
	body, err := json.Marshal(c)
	if err != nil {
		return err
	}
	if _, err := a.sqs.SendMessage(ctx, &sqs.SendMessageInput{QueueUrl: &a.queue, MessageBody: aws.String(string(body))}); err != nil {
		a.logger.Warn("호스팅 명령을 보내지 못했습니다", "type", c.Type, "app", c.Team+"/"+c.Target(), "error", err)
		return ErrUnavailable
	}
	return nil
}
