package main

import (
	"context"
	_ "embed"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed schema.sql
var schemaSQL string

// Postgres advisory lock IDs. They make sure only one replica migrates or
// runs the uptime checker at a time when the backend is scaled out.
const (
	migrationLockID = 727001
	checkerLockID   = 727002
)

func connectDB(ctx context.Context, dsn string) (*pgxpool.Pool, error) {
	poolCfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse database url: %w", err)
	}
	poolCfg.MaxConns = 10

	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		return nil, err
	}

	// Retry: the database may start after the backend (compose, or RDS still booting).
	for attempt := 1; ; attempt++ {
		pingCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		err = pool.Ping(pingCtx)
		cancel()
		if err == nil {
			return pool, nil
		}
		if attempt >= 30 {
			pool.Close()
			return nil, fmt.Errorf("database not reachable after %d attempts: %w", attempt, err)
		}
		slog.Warn("waiting for database", "attempt", attempt, "err", err)
		select {
		case <-ctx.Done():
			pool.Close()
			return nil, ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

// migrate applies schema.sql (idempotent) and optionally seeds demo data,
// holding an advisory lock so parallel replicas don't race.
func migrate(ctx context.Context, pool *pgxpool.Pool, seed bool) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit

	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", migrationLockID); err != nil {
		return err
	}
	for _, stmt := range strings.Split(schemaSQL, ";") {
		if strings.TrimSpace(stmt) == "" {
			continue
		}
		if _, err := tx.Exec(ctx, stmt); err != nil {
			return fmt.Errorf("apply schema: %w", err)
		}
	}
	if seed {
		if err := seedDemo(ctx, tx); err != nil {
			return fmt.Errorf("seed demo data: %w", err)
		}
	}
	return tx.Commit(ctx)
}

// seedDemo inserts sample data once, only when the database is empty.
func seedDemo(ctx context.Context, tx pgx.Tx) error {
	var n int
	if err := tx.QueryRow(ctx, "SELECT count(*) FROM services").Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return nil
	}

	services := []struct{ name, url string }{
		{"example-website", "https://example.com"},
		{"github-status", "https://www.githubstatus.com"},
		{"payments-api (broken on purpose)", "https://payments.opspulse.invalid/health"},
	}
	for _, s := range services {
		if _, err := tx.Exec(ctx, "INSERT INTO services (name, url) VALUES ($1, $2)", s.name, s.url); err != nil {
			return err
		}
	}

	deploys := []struct {
		service, version, sha, status, message string
		hoursAgo                               int
	}{
		{"backend", "v1.0.0", "a1b2c3d4", "success", "Initial release of deploy, status and incident APIs", 72},
		{"frontend", "v1.0.0", "e4f5a6b7", "success", "Dashboard with overview, status, deploys and incidents tabs", 70},
		{"ai-service", "v1.0.0", "c7d8e9f0", "success", "Release notes and postmortem drafts with Ollama", 48},
		{"backend", "v1.1.0", "0a1b2c3d", "failed", "Add 24h uptime percentage to services endpoint", 26},
		{"backend", "v1.1.1", "4d5e6f7a", "success", "Fix uptime query for services with no checks", 25},
	}
	for _, d := range deploys {
		_, err := tx.Exec(ctx, `
			INSERT INTO deployments (service, version, commit_sha, status, message, actor, deployed_at)
			VALUES ($1, $2, $3, $4, $5, 'demo-seed', now() - make_interval(hours => $6))`,
			d.service, d.version, d.sha, d.status, d.message, d.hoursAgo)
		if err != nil {
			return err
		}
	}
	slog.Info("demo data seeded")
	return nil
}
