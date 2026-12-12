// Package hosting 은 코딩 에이전트와 화면이 쓰는 앱 호스팅이다 (Kotlin com.duro.kukie.hosting).
//
// 서버는 배포기(kukie-hosting-platform)가 S3 상태 버킷에 적은 파일을 읽고, 배포기에 보낼 명령을 SQS 큐에 넣는다.
// 배포기는 누가 요청했는지 보지 않으므로, 앱의 주인인지·허용한 레포인지 같은 확인은 모두 이 서버가 큐에 넣기 전에 한다.
package hosting

import (
	"crypto/sha256"
	"encoding/binary"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Identity 는 호스팅에서 팀과 앱의 주인이다 (Kotlin HostingIdentity). GitHub 를 연결한 회원은 그 GitHub 계정, 아니면 회원 id 로 만든
// Kukie 계정이다. 배포기는 둘을 가리지 않는다: id 는 팀의 주인 표시, login 의 소문자가 팀 이름이다.
type Identity struct {
	ID    int64
	Login string
}

// GitHub 숫자 id 와 겹치지 않고, 화면이 숫자로 읽어도 정확한(2^53 미만) 범위다
const (
	kukieIDBase      = 1_000_000_000_000_000
	kukieBits        = 48
	kukieLoginPrefix = "u-"
)

// Team 은 팀 이름(login 의 소문자)이다. Kotlin lowercase() 처럼 유니코드 소문자로 바꾼다.
func (i Identity) Team() string { return strings.ToLower(i.Login) }

// GitHub 는 GitHub 계정인지다.
func (i Identity) GitHub() bool { return i.ID < kukieIDBase }

// IdentityOf 는 GitHub 를 연결했으면 그 계정, 아니면 Kukie 계정이다 (Kotlin HostingIdentity.of).
func IdentityOf(userID uuid.UUID, githubID *int64, githubLogin *string) Identity {
	if githubID != nil && githubLogin != nil {
		return Identity{ID: *githubID, Login: *githubLogin}
	}
	return Kukie(userID)
}

// Kukie 는 회원 id 의 SHA-256 앞 48비트로 만든 계정이다 (Kotlin HostingIdentity.kukie).
func Kukie(userID uuid.UUID) Identity {
	digest := sha256.Sum256([]byte(userID.String()))
	bits := int64(binary.BigEndian.Uint64(digest[:8]) >> (64 - kukieBits))
	login := strconv.FormatInt(bits, 36)
	if len(login) < 10 {
		login = strings.Repeat("0", 10-len(login)) + login
	}
	return Identity{ID: kukieIDBase + bits, Login: kukieLoginPrefix + login}
}

// 서비스 종료일 (Kotlin HostingTerms). 이날 앱과 데이터가 지워진다.
const closesOn = "2026-12-12"

// 시각 도장 yyyyMMdd'T'HHmmss'Z' (UTC). 배포 id·세대·로그 파일 이름이 이 모양으로 시작해 키 순서가 곧 시간 순서다.
const stampLayout = "20060102T150405Z"

func stamp(t time.Time) string { return t.UTC().Format(stampLayout) }
