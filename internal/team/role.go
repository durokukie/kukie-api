package team

// Role 은 팀에서의 역할이다 (Kotlin TeamRole). DB 와 JSON 에는 이름 그대로 들어간다.
type Role string

const (
	// RoleMember 는 팀·클러스터 관리 권한이 없다 (읽기 위주).
	RoleMember Role = "MEMBER"
	// RoleAdmin 은 팀·클러스터 관리와 모든 Kubernetes 작업 권한. 팀에 최소 1명은 있어야 한다.
	RoleAdmin Role = "ADMIN"
)

// level 이 높을수록 권한이 많다. "이 역할 이상"을 비교할 때 쓴다.
func (r Role) level() int {
	switch r {
	case RoleAdmin:
		return 2
	case RoleMember:
		return 1
	default:
		return 0
	}
}

// AtLeast 는 r 이 want 이상의 역할인지 본다.
func (r Role) AtLeast(want Role) bool { return r.level() >= want.level() }
