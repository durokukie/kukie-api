package cluster

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
)

// Kotlin GpuClusterPatternTest 를 옮긴 것이다 (parse 는 연결 저장 쪽 gpuClusterPatternAllowed 가 맡는다).
func TestGPUPattern(t *testing.T) {
	cases := []struct {
		pattern, name string
		want          bool
	}{
		{"kukie-gpu", "kukie-gpu", true},
		{"*", "kukie-gpu", true}, {"kukie-*", "kukie-gpu", true}, {"kukie-*", "kukie-", true}, {"*-gpu", "kukie-gpu", true},
		{"k*-*u", "kukie-gpu", true}, {"**", "kukie-gpu", true},
		{"gpu-?", "gpu-1", true}, {"gpu-?", "gpu-", false}, {"gpu-?", "gpu-12", false},
		{"*ab", "aab", true}, {"a*b*c", "axbxbxc", true}, {"a*b*c", "axbxbx", false},
		{"kukie-*", "other-gpu", false}, {"kukie", "kukie-gpu", false}, {"kukie-gpu", "kukie", false},
		{"Kukie-*", "kukie-gpu", false},           // IAM 처럼 대소문자를 가린다
		{"", "kukie-gpu", false}, {"", "", false}, // 빈 패턴은 어느 이름에도 맞지 않는다
		{"a.c", "abc", false}, // 정규식 글자는 글자 그대로 본다
	}
	for _, c := range cases {
		assert.Equal(t, c.want, gpuPatternMatches(c.pattern, c.name), "%q %q", c.pattern, c.name)
	}
	t.Run("별표가 많은 패턴도 금방 끝난다", func(t *testing.T) {
		start := time.Now()
		assert.False(t, gpuPatternMatches(strings.Repeat("*a", 50), strings.Repeat("a", 100)+"b"))
		assert.Less(t, time.Since(start), time.Second)
	})
	t.Run("고객이 알려 준 값은 템플릿 규칙에 맞을 때만 받는다", func(t *testing.T) {
		for _, ok := range []string{"kukie-*_?1", strings.Repeat("a", 100)} {
			assert.True(t, gpuClusterPatternAllowed.MatchString(ok))
		}
		for _, bad := range []string{"", "a/b", "$pattern", strings.Repeat("a", 101)} {
			assert.False(t, gpuClusterPatternAllowed.MatchString(bad))
		}
	})
}

// Kotlin GpuAuditLogTest 를 옮긴 것이다.
func TestGPUAuditLog(t *testing.T) {
	userID, clusterID := uuid.New(), uuid.New()
	capture := func() (GPUAuditLog, *bytes.Buffer) {
		var buf bytes.Buffer
		return GPUAuditLog{logger: slog.New(slog.NewTextHandler(&buf, nil))}, &buf
	}
	t.Run("성공하면 사용자와 클러스터와 동작을 남긴다", func(t *testing.T) {
		log, buf := capture()
		assert.NoError(t, log.Record(context.Background(), userID, clusterID, "scale-node-group name=gpu desired=1", func() error { return nil }))
		assert.Contains(t, buf.String(), "level=INFO")
		assert.Contains(t, buf.String(), `"GPU 조작 완료: user=`+userID.String()+" cluster="+clusterID.String()+` action=scale-node-group name=gpu desired=1"`)
	})
	t.Run("실패해도 오류 코드만 남기고 오류는 그대로 돌려준다", func(t *testing.T) {
		log, buf := capture()
		err := log.Record(context.Background(), userID, clusterID, "scale-node-group name=gpu desired=1", func() error { return ErrNodeGroupBusy })
		assert.ErrorIs(t, err, ErrNodeGroupBusy)
		assert.Contains(t, buf.String(), "level=WARN")
		assert.Contains(t, buf.String(), "action=scale-node-group name=gpu desired=1 reason=NODE_GROUP_BUSY")
	})
	t.Run("apperr 가 아니면 메시지를 빼고 오류 종류만 남긴다", func(t *testing.T) {
		log, buf := capture()
		_ = log.Record(context.Background(), userID, clusterID, "stop-model", func() error { return errors.New("k8s-aws-v1.secret-token") })
		assert.Contains(t, buf.String(), "action=stop-model reason=*errors.errorString")
		assert.NotContains(t, buf.String(), "secret-token")
	})
}
