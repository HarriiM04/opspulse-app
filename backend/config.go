package main

import (
	"log/slog"
	"net"
	"net/url"
	"os"
	"strconv"
	"time"
)

// Config comes from environment variables. In Kubernetes the DB_* values are
// injected from a Secret that External Secrets Operator syncs from AWS Secrets Manager.
type Config struct {
	Port string

	DatabaseURLRaw string // optional: full DSN overrides the DB_* fields
	DBHost         string
	DBPort         string
	DBUser         string
	DBPassword     string
	DBName         string
	DBSSLMode      string

	DeployToken   string // bearer token CI uses for POST /api/deploys
	CheckInterval time.Duration
	CheckTimeout  time.Duration
	FailThreshold int // failed checks in a row before an incident opens
	SeedDemo      bool
}

func loadConfig() Config {
	return Config{
		Port:           env("PORT", "8080"),
		DatabaseURLRaw: os.Getenv("DATABASE_URL"),
		DBHost:         env("DB_HOST", "localhost"),
		DBPort:         env("DB_PORT", "5432"),
		DBUser:         env("DB_USER", "opspulse"),
		DBPassword:     os.Getenv("DB_PASSWORD"),
		DBName:         env("DB_NAME", "opspulse"),
		DBSSLMode:      env("DB_SSLMODE", "require"), // RDS: require; local compose: disable
		DeployToken:    os.Getenv("DEPLOY_API_TOKEN"),
		CheckInterval:  envDuration("CHECK_INTERVAL", 60*time.Second),
		CheckTimeout:   envDuration("CHECK_TIMEOUT", 10*time.Second),
		FailThreshold:  envInt("FAIL_THRESHOLD", 3),
		SeedDemo:       os.Getenv("SEED_DEMO") == "true",
	}
}

// DatabaseURL builds a DSN with the password safely escaped.
func (c Config) DatabaseURL() string {
	if c.DatabaseURLRaw != "" {
		return c.DatabaseURLRaw
	}
	u := url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword(c.DBUser, c.DBPassword),
		Host:     net.JoinHostPort(c.DBHost, c.DBPort),
		Path:     "/" + c.DBName,
		RawQuery: url.Values{"sslmode": {c.DBSSLMode}}.Encode(),
	}
	return u.String()
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func envDuration(key string, def time.Duration) time.Duration {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		slog.Warn("invalid duration, using default", "key", key, "value", v, "default", def)
		return def
	}
	return d
}

func envInt(key string, def int) int {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		slog.Warn("invalid integer, using default", "key", key, "value", v, "default", def)
		return def
	}
	return n
}
