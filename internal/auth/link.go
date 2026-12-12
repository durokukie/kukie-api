package auth

import (
	"context"
	"errors"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/durokukie/kukie-api/internal/apperr"
	"github.com/durokukie/kukie-api/internal/store"
)

// errUserNotFound 는 Kotlin UserErrorCode.USER_NOT_FOUND 다 (user 패키지의 것과 같은 값. user 가 auth 를 가져오므로 여기 따로 둔다).
var errUserNotFound = apperr.New(http.StatusNotFound, "USER_NOT_FOUND", "존재하지 않는 사용자입니다.")

// LinkGitHub 은 로그인한 회원에 GitHub 계정을 연결한다 (Kotlin LinkGitHubAccountService).
//
// GitHub 호출은 트랜잭션 밖에서 하고, 옮기기와 연결은 한 트랜잭션으로 묶어 실패하면 이전 연결이 그대로 남는다.
// 이 GitHub 계정의 주인임을 방금 증명했으므로, 다른 회원에 남아 있던 연결은 이 회원으로 옮긴다.
func (s *Service) LinkGitHub(ctx context.Context, userID uuid.UUID, code, redirectURI, codeVerifier string) (store.TblUser, error) {
	profile, err := s.github.FetchProfile(ctx, code, redirectURI, codeVerifier)
	if errors.Is(err, ErrOAuthLogInFailed) || (err == nil && profile.GitHubID <= 0) {
		return store.TblUser{}, ErrGitHubLinkFailed
	}
	if err != nil {
		return store.TblUser{}, err
	}

	var linked store.TblUser
	err = pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{}, func(tx pgx.Tx) error {
		q := store.New(tx)
		// 같은 회원의 연결 요청이 겹쳐도 나중 요청이 앞선 연결을 보고 거절되게 회원 행을 잠근다
		user, err := q.LockUserByID(ctx, userID)
		if errors.Is(err, pgx.ErrNoRows) {
			return errUserNotFound
		}
		if err != nil {
			return err
		}
		if user.GithubID != nil && *user.GithubID != profile.GitHubID {
			return ErrGitHubAlreadyLinked
		}
		if err := q.UnlinkGitHubFromOthers(ctx, store.UnlinkGitHubFromOthersParams{GithubID: &profile.GitHubID, ID: userID}); err != nil {
			return err
		}
		linked, err = q.LinkUserGitHub(ctx, store.LinkUserGitHubParams{
			ID: userID, GithubID: &profile.GitHubID, GithubLogin: ptr(truncate(profile.GitHubLogin, githubLoginMaxLength)),
			UpdatedAt: s.now().UTC(),
		})
		return err
	})
	if constraintOf(err) == githubIDUniqueConstraint {
		return store.TblUser{}, ErrGitHubAccountTaken
	}
	return linked, err
}

// UnlinkGitHub 은 회원의 GitHub 연결을 끊는다 (Kotlin UnlinkGitHubAccountService). 연결이 없으면 아무것도 쓰지 않는다.
func (s *Service) UnlinkGitHub(ctx context.Context, userID uuid.UUID) error {
	q := store.New(s.db)
	user, err := q.GetUserByID(ctx, userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return errUserNotFound
	}
	if err != nil || user.GithubID == nil {
		return err
	}
	return q.UnlinkUserGitHub(ctx, store.UnlinkUserGitHubParams{ID: userID, UpdatedAt: s.now().UTC()})
}
