package testsupport

import (
	"crypto/md5" //nolint:gosec // SQS 가 답에 넣는 본문 확인값이 MD5 다
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// FakeHostingAWS 는 호스팅 상태 버킷(S3)과 명령 큐(SQS) 흉내다.
// 서버의 AWS_ENDPOINT_URL_S3·AWS_ENDPOINT_URL_SQS 를 이 주소(127.0.0.1)로 두면 두 서버(Kotlin·Go)가 같은 가짜를 부른다.
// 주소가 IP 라 두 SDK 모두 S3 를 경로 방식(/<버킷>/<키>)으로 부른다. SQS 는 JSON(AmazonSQS.SendMessage)과 옛 Query 방식을 받는다.
type FakeHostingAWS struct {
	*httptest.Server

	mu sync.Mutex
	// Objects 는 버킷 안의 파일이다 (키 → 본문). 버킷 이름은 보지 않는다.
	Objects map[string]string
	// Messages 는 큐에 들어온 메시지 본문이다 (들어온 순서).
	Messages []string
	// FailS3·FailSQS 면 그 서비스가 500 으로 답한다 (버킷·큐를 읽지 못하는 경우).
	FailS3, FailSQS bool
	// Puts 는 받은 PUT 의 키와 Content-Length 다 (미리 서명한 업로드 주소 시험용).
	Puts []string
}

// StartFakeHostingAWS 를 띄운다. 끝나면 Close 한다.
func StartFakeHostingAWS() *FakeHostingAWS {
	f := &FakeHostingAWS{Objects: map[string]string{}}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	return f
}

// QueueURL 은 이 가짜의 명령 큐 주소다.
func (f *FakeHostingAWS) QueueURL() string { return f.URL + "/000000000000/kukie-hosting-commands" }

// Do 는 잠근 채로 fn 을 부른다.
func (f *FakeHostingAWS) Do(fn func(f *FakeHostingAWS)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

// Put 은 파일 하나를 넣는다. v 가 문자열이 아니면 JSON 으로 쓴다.
func (f *FakeHostingAWS) Put(key string, v any) {
	body, ok := v.(string)
	if !ok {
		raw, err := json.Marshal(v)
		if err != nil {
			panic(err)
		}
		body = string(raw)
	}
	f.Do(func(f *FakeHostingAWS) { f.Objects[key] = body })
}

// Delete 는 파일을 지운다.
func (f *FakeHostingAWS) Delete(key string) { f.Do(func(f *FakeHostingAWS) { delete(f.Objects, key) }) }

// TakeMessages 는 지금까지 큐에 들어온 메시지를 JSON 으로 읽어 주고 비운다.
func (f *FakeHostingAWS) TakeMessages() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]map[string]any, 0, len(f.Messages))
	for _, m := range f.Messages {
		var v map[string]any
		_ = json.Unmarshal([]byte(m), &v)
		out = append(out, v)
	}
	f.Messages = nil
	return out
}

func (f *FakeHostingAWS) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	raw, _ := io.ReadAll(r.Body)
	if target := r.Header.Get("X-Amz-Target"); strings.HasPrefix(target, "AmazonSQS.") {
		f.sqsJSON(w, strings.TrimPrefix(target, "AmazonSQS."), raw)
		return
	}
	if form, err := url.ParseQuery(string(raw)); err == nil && r.Method == http.MethodPost && form.Get("Action") != "" {
		f.sqsQuery(w, form)
		return
	}
	f.s3(w, r, raw)
}

func (f *FakeHostingAWS) sqsJSON(w http.ResponseWriter, action string, raw []byte) {
	w.Header().Set("Content-Type", "application/x-amz-json-1.0")
	if f.FailSQS || action != "SendMessage" {
		w.Header().Set("x-amzn-query-error", "AWS.SimpleQueueService.InternalError;Receiver")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = fmt.Fprint(w, `{"__type":"com.amazonaws.sqs#InternalError","message":"fake failure"}`)
		return
	}
	var in struct{ MessageBody string }
	_ = json.Unmarshal(raw, &in)
	f.Messages = append(f.Messages, in.MessageBody)
	_ = json.NewEncoder(w).Encode(map[string]string{"MessageId": fmt.Sprintf("m-%d", len(f.Messages)), "MD5OfMessageBody": md5Hex(in.MessageBody)})
}

func (f *FakeHostingAWS) sqsQuery(w http.ResponseWriter, form url.Values) {
	w.Header().Set("Content-Type", "text/xml")
	if f.FailSQS || form.Get("Action") != "SendMessage" {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = fmt.Fprint(w, `<ErrorResponse><Error><Type>Receiver</Type><Code>InternalError</Code><Message>fake failure</Message></Error></ErrorResponse>`)
		return
	}
	body := form.Get("MessageBody")
	f.Messages = append(f.Messages, body)
	_, _ = fmt.Fprintf(w, `<SendMessageResponse><SendMessageResult><MessageId>m-%d</MessageId><MD5OfMessageBody>%s</MD5OfMessageBody></SendMessageResult></SendMessageResponse>`,
		len(f.Messages), md5Hex(body))
}

func md5Hex(s string) string {
	sum := md5.Sum([]byte(s)) //nolint:gosec // 위와 같다
	return hex.EncodeToString(sum[:])
}

type s3Contents struct {
	Key  string `xml:"Key"`
	Size int    `xml:"Size"`
}

type s3Prefix struct {
	Prefix string `xml:"Prefix"`
}

type s3List struct {
	XMLName        xml.Name     `xml:"ListBucketResult"`
	Xmlns          string       `xml:"xmlns,attr"`
	Name           string       `xml:"Name"`
	Prefix         string       `xml:"Prefix"`
	KeyCount       int          `xml:"KeyCount"`
	MaxKeys        int          `xml:"MaxKeys"`
	IsTruncated    bool         `xml:"IsTruncated"`
	Contents       []s3Contents `xml:"Contents"`
	CommonPrefixes []s3Prefix   `xml:"CommonPrefixes"`
}

func (f *FakeHostingAWS) s3(w http.ResponseWriter, r *http.Request, raw []byte) {
	if f.FailS3 {
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = fmt.Fprint(w, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>InternalError</Code><Message>fake failure</Message></Error>`)
		return
	}
	bucket, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	switch {
	case r.Method == http.MethodGet && key == "":
		f.list(w, bucket, r.URL.Query())
	case r.Method == http.MethodPut:
		f.Objects[key] = string(raw)
		f.Puts = append(f.Puts, key+" "+strconv.Itoa(len(raw)))
		w.WriteHeader(http.StatusOK)
	case r.Method == http.MethodHead || r.Method == http.MethodGet:
		body, ok := f.Objects[key]
		if !ok {
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusNotFound)
			if r.Method == http.MethodGet {
				_, _ = fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>NoSuchKey</Code><Message>The specified key does not exist.</Message><Key>%s</Key></Error>`, key)
			}
			return
		}
		status := http.StatusOK
		if rng := r.Header.Get("Range"); strings.HasPrefix(rng, "bytes=-") {
			if n, err := strconv.Atoi(strings.TrimPrefix(rng, "bytes=-")); err == nil && n < len(body) {
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", len(body)-n, len(body)-1, len(body)))
				body = body[len(body)-n:]
				status = http.StatusPartialContent
			}
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		w.WriteHeader(status)
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, body)
		}
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// list 는 ListObjectsV2 다. 한 번에 다 준다 (IsTruncated false).
func (f *FakeHostingAWS) list(w http.ResponseWriter, bucket string, q url.Values) {
	prefix, delimiter, startAfter := q.Get("prefix"), q.Get("delimiter"), q.Get("start-after")
	keys := make([]string, 0, len(f.Objects))
	for k := range f.Objects {
		if strings.HasPrefix(k, prefix) && k > startAfter {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	out := s3List{Xmlns: "http://s3.amazonaws.com/doc/2006-03-01/", Name: bucket, Prefix: prefix, MaxKeys: 1000}
	seen := map[string]bool{}
	for _, k := range keys {
		if delimiter != "" {
			if i := strings.Index(k[len(prefix):], delimiter); i >= 0 {
				p := k[:len(prefix)+i+len(delimiter)]
				if !seen[p] {
					seen[p] = true
					out.CommonPrefixes = append(out.CommonPrefixes, s3Prefix{p})
				}
				continue
			}
		}
		out.Contents = append(out.Contents, s3Contents{Key: k, Size: len(f.Objects[k])})
	}
	out.KeyCount = len(out.Contents) + len(out.CommonPrefixes)
	w.Header().Set("Content-Type", "application/xml")
	_, _ = io.WriteString(w, xml.Header)
	_ = xml.NewEncoder(w).Encode(out)
}
