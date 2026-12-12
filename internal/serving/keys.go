package serving

import (
	"context"
	"errors"
	"unicode/utf16"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/durokukie/kukie-api/internal/apperr"
	"github.com/durokukie/kukie-api/internal/jsontime"
	"github.com/durokukie/kukie-api/internal/store"
)

// 키 한도 (Kotlin IssueServingApiKeyService·ServingLimits)
const (
	maxKeys           = 5
	defaultExpiryDays = 90
	maxExpiryDays     = 365
)

// KeyResponse 는 Kotlin ServingApiKeyResponse 다.
type KeyResponse struct {
	ID        uuid.UUID          `json:"id"`
	AccessID  uuid.UUID          `json:"accessId"`
	Name      string             `json:"name"`
	Prefix    string             `json:"prefix"`
	CreatedAt jsontime.DateTime  `json:"createdAt"`
	ExpiresAt jsontime.DateTime  `json:"expiresAt"`
	RevokedAt *jsontime.DateTime `json:"revokedAt"`
}

// IssuedKey 는 Kotlin IssuedServingApiKeyResponse 다. token 은 이때 한 번만 보인다.
type IssuedKey struct {
	Key   KeyResponse `json:"key"`
	Token string      `json:"token"`
}

// KeyPage 는 Kotlin ServingApiKeyPageResponse 다.
type KeyPage struct {
	Content       []KeyResponse `json:"content"`
	Page          int           `json:"page"`
	Size          int           `json:"size"`
	TotalElements int64         `json:"totalElements"`
	TotalPages    int           `json:"totalPages"`
}

func keyResponse(k store.TblServingApiKey) KeyResponse {
	return KeyResponse{ID: k.ID, AccessID: k.AccessID, Name: k.Name, Prefix: k.Prefix, CreatedAt: jsontime.At(k.CreatedAt),
		ExpiresAt: jsontime.At(k.ExpiresAt), RevokedAt: jsontime.Ptr(k.RevokedAt)}
}

// IssueKey 는 내 ACTIVE 권한에 키를 만든다 (Kotlin IssueServingApiKeyService). 쓸 수 있는 키는 5개까지.
func (s *Service) IssueKey(ctx context.Context, accessID, userID uuid.UUID, name string, expiresInDays int) (IssuedKey, error) {
	if blank(name) || len(utf16.Encode([]rune(name))) > 80 || expiresInDays < 1 || expiresInDays > maxExpiryDays {
		return IssuedKey{}, apperr.BadRequest
	}
	var out IssuedKey
	err := s.tx(ctx, func(q *store.Queries) error {
		if _, err := lockAccess(ctx, q, accessID, nil); err != nil {
			return err
		}
		if _, err := requireActive(ctx, q, accessID, userID); err != nil {
			return err
		}
		now := s.now()
		n, err := q.CountUsableServingAPIKeys(ctx, store.CountUsableServingAPIKeysParams{AccessID: accessID, ExpiresAt: now})
		if err != nil {
			return err
		}
		if n >= maxKeys {
			return ErrKeyLimitReached
		}
		token := newKeyToken()
		k, err := q.InsertServingAPIKey(ctx, store.InsertServingAPIKeyParams{ID: uuid.Must(uuid.NewV7()), AccessID: accessID, Name: trim(name),
			TokenHash: hashToken(token), Prefix: token[:12], ExpiresAt: now.AddDate(0, 0, expiresInDays), CreatedAt: now})
		if err != nil {
			return err
		}
		out = IssuedKey{Key: keyResponse(k), Token: token}
		return nil
	})
	return out, err
}

// MyKeys 는 내 권한의 키 목록이다 (Kotlin GetMyServingApiKeysService). 권한 상태와 관계없이 내 것이면 본다.
func (s *Service) MyKeys(ctx context.Context, accessID, userID uuid.UUID, page, size int) (KeyPage, error) {
	limit, offset, err := pageArgs(page, size)
	if err != nil {
		return KeyPage{}, err
	}
	q := store.New(s.db)
	if _, err := requireOwner(ctx, q, accessID, userID); err != nil {
		return KeyPage{}, err
	}
	return s.keyPage(ctx, q, accessID, page, size, limit, offset)
}

// AdminKeys 는 관리자가 보는 권한의 키 목록이다 (Kotlin GetAdminServingApiKeysService).
func (s *Service) AdminKeys(ctx context.Context, clusterID, accessID, userID uuid.UUID, page, size int) (KeyPage, error) {
	limit, offset, err := pageArgs(page, size)
	if err != nil {
		return KeyPage{}, err
	}
	q := store.New(s.db)
	if _, err := requireAccessAdmin(ctx, q, clusterID, accessID, userID); err != nil {
		return KeyPage{}, err
	}
	return s.keyPage(ctx, q, accessID, page, size, limit, offset)
}

func (s *Service) keyPage(ctx context.Context, q *store.Queries, accessID uuid.UUID, page, size int, limit, offset int32) (KeyPage, error) {
	rows, err := q.ListServingAPIKeys(ctx, store.ListServingAPIKeysParams{AccessID: accessID, Limit: limit, Offset: offset})
	if err != nil {
		return KeyPage{}, err
	}
	total, err := q.CountServingAPIKeys(ctx, accessID)
	if err != nil {
		return KeyPage{}, err
	}
	out := KeyPage{Content: make([]KeyResponse, 0, len(rows)), Page: page, Size: size, TotalElements: total, TotalPages: totalPages(total, size)}
	for _, k := range rows {
		out.Content = append(out.Content, keyResponse(k))
	}
	return out, nil
}

// RevokeMyKey 는 내 키를 폐기한다 (Kotlin RevokeMyServingApiKeyService). 이미 폐기한 키도 204.
func (s *Service) RevokeMyKey(ctx context.Context, accessID, userID, keyID uuid.UUID) error {
	return s.tx(ctx, func(q *store.Queries) error {
		if _, err := lockAccess(ctx, q, accessID, nil); err != nil {
			return err
		}
		if _, err := requireOwner(ctx, q, accessID, userID); err != nil {
			return err
		}
		return s.revokeKey(ctx, q, accessID, keyID)
	})
}

// RevokeAdminKey 는 관리자가 키를 폐기한다 (Kotlin RevokeAdminServingApiKeyService).
func (s *Service) RevokeAdminKey(ctx context.Context, clusterID, accessID, userID, keyID uuid.UUID) error {
	return s.tx(ctx, func(q *store.Queries) error {
		if _, err := lockAccess(ctx, q, accessID, &clusterID); err != nil {
			return err
		}
		if _, err := requireAccessAdmin(ctx, q, clusterID, accessID, userID); err != nil {
			return err
		}
		return s.revokeKey(ctx, q, accessID, keyID)
	})
}

func (s *Service) revokeKey(ctx context.Context, q *store.Queries, accessID, keyID uuid.UUID) error {
	k, err := q.GetServingAPIKeyInAccess(ctx, store.GetServingAPIKeyInAccessParams{ID: keyID, AccessID: accessID})
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrKeyNotFound
	} else if err != nil {
		return err
	}
	return q.RevokeServingAPIKey(ctx, store.RevokeServingAPIKeyParams{ID: k.ID, RevokedAt: ptr(s.now())})
}

// blank 은 Kotlin isBlank 다 (유니코드 공백).
func blank(s string) bool {
	for _, r := range s {
		if !isKotlinWhitespace(r) {
			return false
		}
	}
	return true
}

// trim 은 Kotlin String.trim() (Char.isWhitespace) 이다.
func trim(s string) string {
	runes := []rune(s)
	i, j := 0, len(runes)
	for i < j && isKotlinWhitespace(runes[i]) {
		i++
	}
	for j > i && isKotlinWhitespace(runes[j-1]) {
		j--
	}
	return string(runes[i:j])
}

func isKotlinWhitespace(r rune) bool {
	switch {
	case r == ' ' || (r >= '\t' && r <= '\r') || (r >= 0x1c && r <= 0x1f):
		return true
	case r == 0xa0 || r == 0x2007 || r == 0x202f:
		// Java Character.isWhitespace 는 줄바꿈 없는 공백을 빼지만 Kotlin isWhitespace 는 Character.isSpaceChar 도 본다
		return true
	case r == 0x1680 || (r >= 0x2000 && r <= 0x200a) || r == 0x2028 || r == 0x2029 || r == 0x205f || r == 0x3000:
		return true
	}
	return false
}

func ptr[T any](v T) *T { return &v }
