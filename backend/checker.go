package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"syscall"
	"time"
)

type target struct {
	ID   int
	Name string
	URL  string
}

// runChecker checks every service on a fixed interval. A Postgres advisory
// lock makes sure only one backend replica runs a round at a time.
func (a *App) runChecker(ctx context.Context) {
	client := newCheckClient(a.cfg.CheckTimeout)
	ticker := time.NewTicker(a.cfg.CheckInterval)
	defer ticker.Stop()

	slog.Info("uptime checker started", "interval", a.cfg.CheckInterval.String(), "fail_threshold", a.cfg.FailThreshold)
	a.checkRound(ctx, client)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			a.checkRound(ctx, client)
		}
	}
}

func (a *App) checkRound(ctx context.Context, client *http.Client) {
	conn, err := a.db.Acquire(ctx)
	if err != nil {
		slog.Error("checker: acquire connection", "err", err)
		return
	}
	defer conn.Release()

	var locked bool
	if err := conn.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", checkerLockID).Scan(&locked); err != nil {
		slog.Error("checker: advisory lock", "err", err)
		return
	}
	if !locked {
		return // another replica is the active checker
	}
	defer conn.Exec(context.Background(), "SELECT pg_advisory_unlock($1)", checkerLockID) //nolint:errcheck

	rows, err := a.db.Query(ctx, "SELECT id, name, url FROM services ORDER BY id")
	if err != nil {
		slog.Error("checker: load services", "err", err)
		return
	}
	var targets []target
	for rows.Next() {
		var t target
		if err := rows.Scan(&t.ID, &t.Name, &t.URL); err != nil {
			rows.Close()
			slog.Error("checker: scan service", "err", err)
			return
		}
		targets = append(targets, t)
	}
	rows.Close()

	var wg sync.WaitGroup
	sem := make(chan struct{}, 10) // at most 10 checks in parallel
	for _, t := range targets {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			a.checkService(ctx, client, t)
		}()
	}
	wg.Wait()

	// Keep the checks table small: 7 days of history is enough for the dashboard.
	if _, err := a.db.Exec(ctx, "DELETE FROM checks WHERE checked_at < now() - interval '7 days'"); err != nil {
		slog.Warn("checker: prune old checks", "err", err)
	}
	a.refreshOpenIncidents(ctx)
}

func (a *App) checkService(ctx context.Context, client *http.Client, t target) {
	start := time.Now()
	ok, code, errMsg := probe(ctx, client, t.URL)
	latency := time.Since(start)

	_, err := a.db.Exec(ctx,
		`INSERT INTO checks (service_id, ok, status_code, latency_ms, error) VALUES ($1, $2, $3, $4, $5)`,
		t.ID, ok, code, int(latency.Milliseconds()), errMsg)
	if err != nil {
		slog.Error("checker: save check", "service", t.Name, "err", err)
		return
	}

	result := "up"
	upValue := 1.0
	if !ok {
		result, upValue = "down", 0
	}
	checksTotal.WithLabelValues(t.Name, result).Inc()
	checkLatency.WithLabelValues(t.Name).Observe(latency.Seconds())
	serviceUp.WithLabelValues(t.Name).Set(upValue)

	a.evaluateIncident(ctx, t, ok, errMsg)
}

func probe(ctx context.Context, client *http.Client, url string) (ok bool, code *int, errMsg *string) {
	fail := func(msg string) (bool, *int, *string) { return false, code, &msg }

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return fail(err.Error())
	}
	req.Header.Set("User-Agent", "OpsPulse-Checker/1.0")
	resp, err := client.Do(req)
	if err != nil {
		return fail(err.Error())
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))

	c := resp.StatusCode
	code = &c
	if c >= 400 {
		return fail(fmt.Sprintf("HTTP %d", c))
	}
	return true, code, nil
}

// evaluateIncident opens an incident after N failed checks in a row and
// auto-resolves it when the service answers again.
func (a *App) evaluateIncident(ctx context.Context, t target, ok bool, errMsg *string) {
	if ok {
		tag, err := a.db.Exec(ctx, `
			UPDATE incidents SET status = 'resolved', resolved_at = now(),
			       notes = concat_ws(E'\n', notes, 'Auto-resolved: service is responding again.')
			WHERE service_id = $1 AND status = 'open' AND source = 'auto'`, t.ID)
		if err != nil {
			slog.Error("checker: auto-resolve", "service", t.Name, "err", err)
		} else if tag.RowsAffected() > 0 {
			slog.Info("incident auto-resolved", "service", t.Name)
		}
		return
	}

	var failed, total int
	err := a.db.QueryRow(ctx, `
		SELECT count(*) FILTER (WHERE NOT ok), count(*)
		FROM (SELECT ok FROM checks WHERE service_id = $1 ORDER BY checked_at DESC LIMIT $2) recent`,
		t.ID, a.cfg.FailThreshold).Scan(&failed, &total)
	if err != nil || total < a.cfg.FailThreshold || failed < a.cfg.FailThreshold {
		return
	}

	lastErr := "unknown"
	if errMsg != nil {
		lastErr = *errMsg
	}
	tag, err := a.db.Exec(ctx, `
		INSERT INTO incidents (service_id, title, severity, source, notes)
		SELECT $1::int, $2::text, 'high', 'auto', $3::text
		WHERE NOT EXISTS (SELECT 1 FROM incidents WHERE service_id = $1::int AND status = 'open')`,
		t.ID, t.Name+" is down",
		fmt.Sprintf("Opened automatically after %d failed checks in a row. Last error: %s", a.cfg.FailThreshold, lastErr))
	if err != nil {
		slog.Error("checker: open incident", "service", t.Name, "err", err)
		return
	}
	if tag.RowsAffected() > 0 {
		slog.Warn("incident opened", "service", t.Name, "error", lastErr)
	}
}

func (a *App) refreshOpenIncidents(ctx context.Context) {
	var n int
	if err := a.db.QueryRow(ctx, "SELECT count(*) FROM incidents WHERE status = 'open'").Scan(&n); err == nil {
		incidentsOpen.Set(float64(n))
	}
}

// newCheckClient refuses link-local addresses such as 169.254.169.254, so a
// user-added URL cannot read the EC2 instance metadata service (SSRF guard).
// The check runs after DNS resolution, so DNS tricks don't bypass it.
func newCheckClient(timeout time.Duration) *http.Client {
	dialer := &net.Dialer{Timeout: 5 * time.Second, Control: blockLinkLocal}
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			Proxy:               http.ProxyFromEnvironment,
			DialContext:         dialer.DialContext,
			TLSHandshakeTimeout: 5 * time.Second,
			MaxIdleConns:        20,
			IdleConnTimeout:     30 * time.Second,
		},
	}
}

func blockLinkLocal(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	if ip := net.ParseIP(host); ip != nil && (ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast()) {
		return errors.New("blocked: link-local address (cloud metadata) is not allowed")
	}
	return nil
}
