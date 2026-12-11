// Package config 는 환경변수에서 서버 설정을 읽는다.
//
// 이름은 Kotlin 서버(kukie-server)가 쓰는 것을 그대로 받는다. 같은 쿠버네티스 시크릿(member-env)을
// 그대로 붙여도 뜨게 하려는 것이다. 예: SPRING_DATASOURCE_URL, SPRING_DATA_REDIS_HOST, SERVER_PORT.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config 는 서버 전체 설정이다. Load 가 한 번 만들고, 그 뒤에는 읽기만 한다.
type Config struct {
	// Port 는 HTTP 서버가 듣는 포트다 (SERVER_PORT, 기본 8080 — Spring 과 같다).
	Port int
	// LogLevel 은 slog 수준이다 (LOG_LEVEL: debug|info|warn|error, 기본 info).
	LogLevel slog.Level
	// LogFormat 은 json(기본, 운영) 또는 text(로컬에서 읽기 쉬움)다 (LOG_FORMAT).
	LogFormat string
	// ShutdownTimeout 은 종료 신호를 받은 뒤 처리 중인 요청을 기다리는 시간이다 (SHUTDOWN_TIMEOUT, 기본 20s).
	ShutdownTimeout time.Duration
	// APIDocs 가 true 면 /openapi.json·/openapi.yaml·/docs 를 연다 (API_DOCS_ENABLED, 기본 false).
	// Kotlin 서버처럼 dev·로컬에서만 켠다.
	APIDocs bool

	Database Database
	Redis    Redis
}

// Database 는 Postgres 접속 정보다.
type Database struct {
	// URL 은 pgx 가 읽는 postgres:// 주소다. 비밀번호가 들어 있으니 로그에 찍지 않는다.
	URL string
	// Host 는 로그용으로 남기는 host:port/db 다 (비밀번호 없음).
	Host string
	// IgnoredParams 는 JDBC 주소에 있었지만 pgx 에 넘기지 않은 쿼리 매개변수 이름이다.
	IgnoredParams []string
}

// Redis 는 Redis 접속 정보다.
type Redis struct {
	Addr     string
	Password string
	DB       int
}

// Load 는 실제 환경변수에서 읽는다.
func Load() (Config, error) {
	return LoadFrom(os.Getenv)
}

// LoadFrom 은 getenv 함수로 값을 읽는다. 테스트에서 가짜 환경을 넣으려고 함수로 받는다.
// (Go 에서는 이렇게 "함수를 값으로" 넘기는 일이 흔하다. 인터페이스를 따로 만들 필요가 없다.)
func LoadFrom(getenv func(string) string) (Config, error) {
	env := func(key, def string) string {
		if v := strings.TrimSpace(getenv(key)); v != "" {
			return v
		}
		return def
	}

	var cfg Config
	var errs []error

	port, err := strconv.Atoi(env("SERVER_PORT", "8080"))
	if err != nil || port <= 0 || port > 65535 {
		errs = append(errs, fmt.Errorf("SERVER_PORT 가 올바른 포트가 아닙니다: %q", getenv("SERVER_PORT")))
	}
	cfg.Port = port

	if err := cfg.LogLevel.UnmarshalText([]byte(env("LOG_LEVEL", "info"))); err != nil {
		errs = append(errs, fmt.Errorf("LOG_LEVEL: %w", err))
	}

	cfg.LogFormat = env("LOG_FORMAT", "json")
	if cfg.LogFormat != "json" && cfg.LogFormat != "text" {
		errs = append(errs, fmt.Errorf("LOG_FORMAT 은 json 또는 text 입니다: %q", cfg.LogFormat))
	}

	cfg.APIDocs, err = strconv.ParseBool(env("API_DOCS_ENABLED", "false"))
	if err != nil {
		errs = append(errs, fmt.Errorf("API_DOCS_ENABLED 는 true 또는 false 입니다: %w", err))
	}

	cfg.ShutdownTimeout, err = time.ParseDuration(env("SHUTDOWN_TIMEOUT", "20s"))
	if err != nil {
		errs = append(errs, fmt.Errorf("SHUTDOWN_TIMEOUT: %w", err))
	}

	// DATABASE_URL(postgres://…)이 있으면 그것을 쓰고, 없으면 Spring 의 세 값으로 만든다.
	// 기본값은 docker-compose.yaml 의 로컬 Postgres 다 (kukie-server 의 로컬 컴포즈와 같다).
	if raw := env("DATABASE_URL", ""); raw != "" {
		u, err := url.Parse(raw)
		if err != nil {
			errs = append(errs, fmt.Errorf("DATABASE_URL 을 읽지 못했습니다: %w", err))
		} else {
			cfg.Database = Database{URL: raw, Host: u.Host + u.Path}
		}
	} else {
		db, err := FromJDBC(
			env("SPRING_DATASOURCE_URL", "jdbc:postgresql://localhost:5432/kukie"),
			env("SPRING_DATASOURCE_USERNAME", "kukie"),
			env("SPRING_DATASOURCE_PASSWORD", "kukie"),
		)
		if err != nil {
			errs = append(errs, err)
		}
		cfg.Database = db
	}

	redisDB, err := strconv.Atoi(env("SPRING_DATA_REDIS_DATABASE", "0"))
	if err != nil {
		errs = append(errs, fmt.Errorf("SPRING_DATA_REDIS_DATABASE: %w", err))
	}
	cfg.Redis = Redis{
		Addr:     net.JoinHostPort(env("SPRING_DATA_REDIS_HOST", "localhost"), env("SPRING_DATA_REDIS_PORT", "6379")),
		Password: getenv("SPRING_DATA_REDIS_PASSWORD"),
		DB:       redisDB,
	}

	// errors.Join 은 여러 오류를 하나로 묶는다. 잘못된 값을 한 번에 다 보여 주려는 것이다.
	return cfg, errors.Join(errs...)
}

// FromJDBC 는 Spring 의 JDBC 주소(jdbc:postgresql://host:5432/db?…)를 pgx 가 읽는 postgres:// 주소로 바꾼다.
//
// JDBC 전용 매개변수는 pgx 가 모르는 이름이라 그대로 넘기면 서버 실행 매개변수로 보내져 접속이 실패한다.
// 그래서 sslmode 만 넘기고, ssl=true 는 sslmode=require 로 바꾸고, 나머지는 IgnoredParams 로 알린다.
func FromJDBC(jdbcURL, user, password string) (Database, error) {
	raw, ok := strings.CutPrefix(jdbcURL, "jdbc:")
	if !ok || !strings.HasPrefix(raw, "postgresql://") {
		return Database{}, fmt.Errorf("SPRING_DATASOURCE_URL 은 jdbc:postgresql:// 로 시작해야 합니다")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return Database{}, fmt.Errorf("SPRING_DATASOURCE_URL 을 읽지 못했습니다: %w", err)
	}

	in := u.Query()
	out := url.Values{}
	var ignored []string
	for key := range in {
		switch key {
		case "sslmode":
			out.Set("sslmode", in.Get(key))
		case "ssl":
			if in.Get(key) == "true" && in.Get("sslmode") == "" {
				out.Set("sslmode", "require")
			}
		default:
			ignored = append(ignored, key)
		}
	}

	u.Scheme = "postgres"
	u.User = url.UserPassword(user, password)
	u.RawQuery = out.Encode()

	return Database{URL: u.String(), Host: u.Host + u.Path, IgnoredParams: ignored}, nil
}
