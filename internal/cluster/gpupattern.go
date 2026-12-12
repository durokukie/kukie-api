package cluster

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/google/uuid"

	"github.com/durokukie/kukie-api/internal/apperr"
)

// gpuPatternMatches 는 템플릿 v6 의 GpuClusterPattern 에 클러스터 이름이 맞는지다 (Kotlin GpuClusterPattern.matches).
// IAM 이 ARN 을 맞출 때와 같이 *, ? 만 와일드카드이고 대소문자를 가린다. 정규식으로 바꾸면 * 가 많은 패턴에서
// 되돌아가기가 터지므로 직접 맞춘다.
func gpuPatternMatches(pattern, clusterName string) bool {
	if pattern == "" {
		return false
	}
	p, name := []rune(pattern), []rune(clusterName)
	patternAt, nameAt, lastAny, nameAtLastAny := 0, 0, -1, 0
	for nameAt < len(name) {
		switch {
		case patternAt < len(p) && p[patternAt] == '*':
			lastAny = patternAt
			patternAt++
			nameAtLastAny = nameAt
		case patternAt < len(p) && (p[patternAt] == '?' || p[patternAt] == name[nameAt]):
			patternAt++
			nameAt++
		case lastAny >= 0:
			patternAt = lastAny + 1
			nameAtLastAny++
			nameAt = nameAtLastAny
		default:
			return false
		}
	}
	for _, c := range p[patternAt:] {
		if c != '*' {
			return false
		}
	}
	return true
}

// GPUAuditLog 는 화면의 확인 창을 승인으로 보므로 누가 무엇을 했는지 서버 로그에 남긴다 (Kotlin GpuAuditLog).
// action 에는 검사를 마친 값만 넣는다.
type GPUAuditLog struct{ logger *slog.Logger }

// Record 는 fn 을 부르고 결과를 남긴다. 실패하면 오류 코드(apperr 가 아니면 오류 종류)만 남긴다 — 메시지에 토큰이 있을 수 있다.
func (a GPUAuditLog) Record(ctx context.Context, userID, clusterID uuid.UUID, action string, fn func() error) error {
	if err := fn(); err != nil {
		reason := fmt.Sprintf("%T", err)
		var appErr *apperr.Error
		if errors.As(err, &appErr) {
			reason = appErr.Code
		}
		a.logger.WarnContext(ctx, fmt.Sprintf("GPU 조작 실패: user=%s cluster=%s action=%s reason=%s", userID, clusterID, action, reason))
		return err
	}
	a.logger.InfoContext(ctx, fmt.Sprintf("GPU 조작 완료: user=%s cluster=%s action=%s", userID, clusterID, action))
	return nil
}

// Finished 는 시작한 뒤 다른 고루틴에서 끝나는 조작의 결과를 남긴다.
func (a GPUAuditLog) Finished(ctx context.Context, userID, clusterID uuid.UUID, action string) {
	a.logger.InfoContext(ctx, fmt.Sprintf("GPU 조작 끝: user=%s cluster=%s action=%s", userID, clusterID, action))
}
