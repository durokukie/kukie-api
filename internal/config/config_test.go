package config

import (
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeEnv 는 map 을 getenv 함수처럼 쓰게 해 준다. 없는 키는 빈 문자열(= 설정 안 함)이다.
func fakeEnv(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestLoadDefaults(t *testing.T) {
	cfg, err := LoadFrom(fakeEnv(nil))
	require.NoError(t, err)

	assert.Equal(t, 8080, cfg.Port)
	assert.Equal(t, slog.LevelInfo, cfg.LogLevel)
	assert.Equal(t, "json", cfg.LogFormat)
	assert.Equal(t, 20*time.Second, cfg.ShutdownTimeout)
	assert.False(t, cfg.APIDocs)
	assert.Equal(t, "postgres://kukie:kukie@localhost:5432/kukie", cfg.Database.URL)
	assert.Equal(t, "localhost:6379", cfg.Redis.Addr)
}

func TestLoadSpringNames(t *testing.T) {
	cfg, err := LoadFrom(fakeEnv(map[string]string{
		"SERVER_PORT":                "9090",
		"SPRING_DATASOURCE_URL":      "jdbc:postgresql://db.internal:5433/kukie?sslmode=require",
		"SPRING_DATASOURCE_USERNAME": "app",
		"SPRING_DATASOURCE_PASSWORD": "p@ss word",
		"SPRING_DATA_REDIS_HOST":     "redis",
		"SPRING_DATA_REDIS_PASSWORD": "secret",
	}))
	require.NoError(t, err)

	assert.Equal(t, 9090, cfg.Port)
	assert.Equal(t, "postgres://app:p%40ss%20word@db.internal:5433/kukie?sslmode=require", cfg.Database.URL)
	assert.Equal(t, "db.internal:5433/kukie", cfg.Database.Host)
	assert.Equal(t, "redis:6379", cfg.Redis.Addr)
	assert.Equal(t, "secret", cfg.Redis.Password)
}

func TestDatabaseURLWins(t *testing.T) {
	cfg, err := LoadFrom(fakeEnv(map[string]string{
		"DATABASE_URL":          "postgres://u:p@h:5432/d",
		"SPRING_DATASOURCE_URL": "jdbc:postgresql://other:5432/x",
	}))
	require.NoError(t, err)
	assert.Equal(t, "postgres://u:p@h:5432/d", cfg.Database.URL)
}

func TestFromJDBC(t *testing.T) {
	// 표 주도 테스트(table-driven test): Go 에서 가장 흔한 테스트 모양이다.
	tests := []struct {
		name    string
		jdbc    string
		want    string
		ignored []string
		wantErr bool
	}{
		{name: "plain", jdbc: "jdbc:postgresql://h:5432/d", want: "postgres://u:p@h:5432/d"},
		{name: "ssl true", jdbc: "jdbc:postgresql://h/d?ssl=true", want: "postgres://u:p@h/d?sslmode=require"},
		{name: "jdbc only param", jdbc: "jdbc:postgresql://h/d?currentSchema=public", want: "postgres://u:p@h/d", ignored: []string{"currentSchema"}},
		{name: "not postgres", jdbc: "jdbc:mysql://h/d", wantErr: true},
		{name: "no jdbc prefix", jdbc: "postgresql://h/d", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := FromJDBC(tt.jdbc, "u", "p")
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got.URL)
			assert.Equal(t, tt.ignored, got.IgnoredParams)
		})
	}
}

func TestLoadCollectsAllErrors(t *testing.T) {
	_, err := LoadFrom(fakeEnv(map[string]string{
		"SERVER_PORT": "abc",
		"LOG_FORMAT":  "xml",
	}))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "SERVER_PORT")
	assert.Contains(t, err.Error(), "LOG_FORMAT")
}
