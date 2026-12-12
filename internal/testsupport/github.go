package testsupport

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// FakeGitHub 은 GitOps 시험용 가짜 GitHub API 다. Kukie GitHub App 이 부르는 주소만 흉내 낸다.
type FakeGitHub struct {
	*httptest.Server
	AppID int64
	PEM   string // GitHub 이 주는 모양(PKCS#1)의 App 개인키

	mu            sync.Mutex
	installations map[int64]*FakeInstallation
	tokens        map[string]int64 // 설치 토큰 → 설치 id
	userCodes     map[string][]int64
	nextID        int64
	Calls         int      // 받은 요청 수
	Revoked       []string // 거둔 설치 토큰
	RevokedUsers  int      // 거둔 사용자 토큰 수
	TokenRequests []string // 설치 토큰 요청 본문
}

// FakeInstallation 은 설치 하나다.
type FakeInstallation struct {
	ID        int64
	AppID     int64
	Account   string
	CreatedAt time.Time
	Suspended bool
	Repos     []FakeRepo
}

// FakeRepo 는 레포 하나다. FullName 은 GitHub 처럼 대소문자가 섞일 수 있다.
type FakeRepo struct {
	ID       int64
	FullName string
}

// NewFakeGitHub 을 띄운다. 시험이 끝나면 닫힌다.
func NewFakeGitHub(t *testing.T) *FakeGitHub {
	t.Helper()
	f, err := StartFakeGitHub()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Close)
	return f
}

// StartFakeGitHub 은 시험 밖(비교 도구)에서 띄운다. 다 쓰면 Close 를 부른다.
func StartFakeGitHub() (*FakeGitHub, error) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, err
	}
	f := &FakeGitHub{AppID: 42, installations: map[int64]*FakeInstallation{}, tokens: map[string]int64{},
		userCodes: map[string][]int64{}, nextID: 1000,
		PEM: string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	return f, nil
}

// Install 은 우리 앱의 설치를 만들거나 레포 목록을 바꾼다. createdAt 이 0 이면 지금(이미 있으면 그대로). 계정은 마지막 레포의 owner.
func (f *FakeGitHub) Install(id int64, createdAt time.Time, repos ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if old, ok := f.installations[id]; ok && createdAt.IsZero() {
		createdAt = old.CreatedAt // 레포 목록만 바꾼다
	}
	if createdAt.IsZero() {
		createdAt = time.Now().UTC()
	}
	in := &FakeInstallation{ID: id, AppID: f.AppID, CreatedAt: createdAt}
	for _, r := range repos {
		f.nextID++
		in.Repos = append(in.Repos, FakeRepo{ID: f.nextID, FullName: r})
		in.Account = strings.Split(r, "/")[0]
	}
	f.installations[id] = in
}

// Other 은 다른 앱의 설치를 만든다.
func (f *FakeGitHub) Other(id int64, repos ...string) {
	f.Install(id, time.Time{}, repos...)
	f.mu.Lock()
	f.installations[id].AppID = 99
	f.mu.Unlock()
}

// Suspend 는 설치를 정지한다.
func (f *FakeGitHub) Suspend(id int64) {
	f.mu.Lock()
	f.installations[id].Suspended = true
	f.mu.Unlock()
}

// UserCode 는 설치 화면의 사용자 인증 code 와 그 사용자가 접근할 수 있는 설치를 정한다.
func (f *FakeGitHub) UserCode(code string, installationIDs ...int64) {
	f.mu.Lock()
	f.userCodes[code] = installationIDs
	f.mu.Unlock()
}

// RepoID 는 설치의 레포 id 다.
func (f *FakeGitHub) RepoID(installationID int64, fullName string) int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range f.installations[installationID].Repos {
		if strings.EqualFold(r.FullName, fullName) {
			return r.ID
		}
	}
	return 0
}

// Count 는 지금까지 받은 요청 수다.
func (f *FakeGitHub) Count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Calls
}

func (f *FakeGitHub) installationJSON(in *FakeInstallation) map[string]any {
	var suspended any
	if in.Suspended {
		suspended = "2026-12-01T00:00:00Z"
	}
	return map[string]any{"id": in.ID, "app_id": in.AppID, "account": map[string]any{"login": in.Account, "type": "Organization"},
		"repository_selection": "selected", "suspended_at": suspended, "created_at": in.CreatedAt.Format(time.RFC3339)}
}

func reply(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if body != nil {
		_ = json.NewEncoder(w).Encode(body)
	}
}

func (f *FakeGitHub) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Calls++
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	bearer := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	switch {
	case r.Method == http.MethodGet && len(parts) == 3 && parts[0] == "app" && parts[1] == "installations":
		id, _ := strconv.ParseInt(parts[2], 10, 64)
		if in, ok := f.installations[id]; ok {
			reply(w, 200, f.installationJSON(in))
			return
		}
		reply(w, 404, map[string]string{"message": "Not Found"})
	case r.Method == http.MethodPost && len(parts) == 4 && parts[3] == "access_tokens":
		id, _ := strconv.ParseInt(parts[2], 10, 64)
		f.accessToken(w, r, id)
	case r.Method == http.MethodGet && r.URL.Path == "/installation/repositories":
		in := f.installations[f.tokens[bearer]]
		if in == nil {
			reply(w, 401, nil)
			return
		}
		repos := []any{}
		if r.URL.Query().Get("page") == "1" {
			for _, repo := range in.Repos {
				repos = append(repos, map[string]any{"id": repo.ID, "full_name": repo.FullName})
			}
		}
		reply(w, 200, map[string]any{"repositories": repos})
	case r.Method == http.MethodDelete && r.URL.Path == "/installation/token":
		f.Revoked = append(f.Revoked, bearer)
		reply(w, 204, nil)
	case r.Method == http.MethodGet && len(parts) == 4 && parts[0] == "repos" && parts[3] == "installation":
		for _, in := range f.installations {
			for _, repo := range in.Repos {
				if strings.EqualFold(repo.FullName, parts[1]+"/"+parts[2]) {
					reply(w, 200, f.installationJSON(in))
					return
				}
			}
		}
		reply(w, 404, nil)
	case r.Method == http.MethodPost && r.URL.Path == "/login/oauth/access_token":
		_ = r.ParseForm()
		if _, ok := f.userCodes[r.PostForm.Get("code")]; ok {
			reply(w, 200, map[string]string{"access_token": "gho_" + r.PostForm.Get("code")})
			return
		}
		reply(w, 200, map[string]string{"error": "bad_verification_code"})
	case r.Method == http.MethodGet && r.URL.Path == "/user/installations":
		list := []any{}
		if r.URL.Query().Get("page") == "1" {
			for _, id := range f.userCodes[strings.TrimPrefix(bearer, "gho_")] {
				if in, ok := f.installations[id]; ok {
					list = append(list, f.installationJSON(in))
				}
			}
		}
		reply(w, 200, map[string]any{"installations": list})
	case r.Method == http.MethodDelete && len(parts) == 3 && parts[0] == "applications":
		f.RevokedUsers++
		reply(w, 204, nil)
	default:
		reply(w, 404, map[string]string{"message": "fake: " + r.Method + " " + r.URL.Path})
	}
}

func (f *FakeGitHub) accessToken(w http.ResponseWriter, r *http.Request, id int64) {
	in, ok := f.installations[id]
	if !ok || in.AppID != f.AppID {
		reply(w, 404, nil)
		return
	}
	if in.Suspended {
		reply(w, 403, nil)
		return
	}
	var body struct {
		Repositories  []string `json:"repositories"`
		RepositoryIDs []int64  `json:"repository_ids"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	raw, _ := json.Marshal(body)
	f.TokenRequests = append(f.TokenRequests, string(raw))
	var picked []any
	for _, repo := range in.Repos {
		name := strings.ToLower(strings.SplitN(repo.FullName, "/", 2)[1])
		if slices.Contains(body.Repositories, name) || slices.Contains(body.RepositoryIDs, repo.ID) {
			picked = append(picked, map[string]any{"id": repo.ID, "full_name": repo.FullName})
		}
	}
	if (len(body.Repositories) > 0 || len(body.RepositoryIDs) > 0) && len(picked) == 0 {
		reply(w, 422, nil)
		return
	}
	f.nextID++
	token := fmt.Sprintf("ghs_%d", f.nextID)
	f.tokens[token] = id
	out := map[string]any{"token": token, "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}
	if picked != nil {
		out["repositories"] = picked
	}
	reply(w, 201, out)
}
