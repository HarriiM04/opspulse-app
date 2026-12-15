package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

type App struct {
	db  *pgxpool.Pool
	cfg Config
}

// ---------- models (field order matches SELECT column order) ----------

type Service struct {
	ID            int        `json:"id"`
	Name          string     `json:"name"`
	URL           string     `json:"url"`
	CreatedAt     time.Time  `json:"created_at"`
	Up            *bool      `json:"up"` // nil until the first check runs
	LastCheckedAt *time.Time `json:"last_checked_at"`
	LastLatencyMs *int       `json:"last_latency_ms"`
	LastError     *string    `json:"last_error"`
	Uptime24h     *float64   `json:"uptime_24h"`
}

type Check struct {
	ID         int64     `json:"id"`
	ServiceID  int       `json:"service_id"`
	OK         bool      `json:"ok"`
	StatusCode *int      `json:"status_code"`
	LatencyMs  int       `json:"latency_ms"`
	Error      *string   `json:"error"`
	CheckedAt  time.Time `json:"checked_at"`
}

type Deploy struct {
	ID          int       `json:"id"`
	Service     string    `json:"service"`
	Version     string    `json:"version"`
	CommitSHA   *string   `json:"commit_sha"`
	Environment string    `json:"environment"`
	Status      string    `json:"status"`
	Message     *string   `json:"message"`
	Actor       *string   `json:"actor"`
	DeployedAt  time.Time `json:"deployed_at"`
}

type Incident struct {
	ID          int        `json:"id"`
	ServiceID   *int       `json:"service_id"`
	ServiceName *string    `json:"service_name"`
	Title       string     `json:"title"`
	Severity    string     `json:"severity"`
	Status      string     `json:"status"`
	Source      string     `json:"source"`
	Notes       *string    `json:"notes"`
	StartedAt   time.Time  `json:"started_at"`
	ResolvedAt  *time.Time `json:"resolved_at"`
}

const (
	checkCols    = `id, service_id, ok, status_code, latency_ms, error, checked_at`
	deployCols   = `id, service, version, commit_sha, environment, status, message, actor, deployed_at`
	incidentCols = `i.id, i.service_id, s.name, i.title, i.severity, i.status, i.source, i.notes, i.started_at, i.resolved_at`
)

func (a *App) routes() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /healthz", a.healthz)
	mux.HandleFunc("GET /readyz", a.readyz)
	mux.Handle("GET /metrics", promhttp.Handler())

	// StatusPing
	mux.HandleFunc("GET /api/services", a.listServices)
	mux.HandleFunc("POST /api/services", a.createService)
	mux.HandleFunc("DELETE /api/services/{id}", a.deleteService)
	mux.HandleFunc("GET /api/services/{id}/checks", a.listChecks)

	// ShipLog
	mux.HandleFunc("GET /api/deploys", a.listDeploys)
	mux.HandleFunc("POST /api/deploys", a.requireToken(a.createDeploy))

	// IncidentBoard
	mux.HandleFunc("GET /api/incidents", a.listIncidents)
	mux.HandleFunc("POST /api/incidents", a.createIncident)
	mux.HandleFunc("GET /api/incidents/{id}", a.getIncident)
	mux.HandleFunc("POST /api/incidents/{id}/resolve", a.resolveIncident)

	// Overview: DORA-style numbers
	mux.HandleFunc("GET /api/stats", a.stats)

	return a.instrument(mux)
}

// ---------- probes ----------

func (a *App) healthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (a *App) readyz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := a.db.Ping(ctx); err != nil {
		writeError(w, http.StatusServiceUnavailable, "database not reachable")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
}

// ---------- services & checks ----------

const listServicesSQL = `
SELECT s.id, s.name, s.url, s.created_at,
       lc.ok, lc.checked_at, lc.latency_ms, lc.error,
       up.uptime
FROM services s
LEFT JOIN LATERAL (
  SELECT ok, checked_at, latency_ms, error FROM checks c
  WHERE c.service_id = s.id ORDER BY c.checked_at DESC LIMIT 1
) lc ON true
LEFT JOIN LATERAL (
  SELECT (100.0 * avg(CASE WHEN ok THEN 1 ELSE 0 END))::float8 AS uptime FROM checks c
  WHERE c.service_id = s.id AND c.checked_at > now() - interval '24 hours'
) up ON true
ORDER BY s.name`

func (a *App) listServices(w http.ResponseWriter, r *http.Request) {
	rows, err := a.db.Query(r.Context(), listServicesSQL)
	if err != nil {
		dbError(w, err)
		return
	}
	services, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Service])
	if err != nil {
		dbError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, nonNil(services))
}

func (a *App) createService(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name string `json:"name"`
		URL  string `json:"url"`
	}
	if err := decodeJSON(w, r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	in.Name, in.URL = strings.TrimSpace(in.Name), strings.TrimSpace(in.URL)
	if in.Name == "" || len(in.Name) > 100 {
		writeError(w, http.StatusBadRequest, "name is required (max 100 characters)")
		return
	}
	if err := validateURL(in.URL); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	var s Service
	err := a.db.QueryRow(r.Context(),
		`INSERT INTO services (name, url) VALUES ($1, $2) RETURNING id, name, url, created_at`,
		in.Name, in.URL).Scan(&s.ID, &s.Name, &s.URL, &s.CreatedAt)
	if pgCode(err) == "23505" {
		writeError(w, http.StatusConflict, "a service with this name already exists")
		return
	}
	if err != nil {
		dbError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, s)
}

func (a *App) deleteService(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var name string
	err := a.db.QueryRow(r.Context(), `DELETE FROM services WHERE id = $1 RETURNING name`, id).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "service not found")
		return
	}
	if err != nil {
		dbError(w, err)
		return
	}
	serviceUp.DeleteLabelValues(name)
	w.WriteHeader(http.StatusNoContent)
}

func (a *App) listChecks(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	limit := queryInt(r, "limit", 50, 1, 500)
	rows, err := a.db.Query(r.Context(),
		`SELECT `+checkCols+` FROM checks WHERE service_id = $1 ORDER BY checked_at DESC LIMIT $2`, id, limit)
	if err != nil {
		dbError(w, err)
		return
	}
	checks, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Check])
	if err != nil {
		dbError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, nonNil(checks))
}

// ---------- deployments ----------

func (a *App) listDeploys(w http.ResponseWriter, r *http.Request) {
	limit := queryInt(r, "limit", 50, 1, 500)
	service := strings.TrimSpace(r.URL.Query().Get("service"))
	rows, err := a.db.Query(r.Context(),
		`SELECT `+deployCols+` FROM deployments
		 WHERE ($1 = '' OR service = $1) ORDER BY deployed_at DESC LIMIT $2`, service, limit)
	if err != nil {
		dbError(w, err)
		return
	}
	deploys, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Deploy])
	if err != nil {
		dbError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, nonNil(deploys))
}

func (a *App) createDeploy(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Service     string `json:"service"`
		Version     string `json:"version"`
		CommitSHA   string `json:"commit_sha"`
		Environment string `json:"environment"`
		Status      string `json:"status"`
		Message     string `json:"message"`
		Actor       string `json:"actor"`
	}
	if err := decodeJSON(w, r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if in.Service == "" || in.Version == "" || len(in.Service) > 100 || len(in.Version) > 100 {
		writeError(w, http.StatusBadRequest, "service and version are required (max 100 characters each)")
		return
	}
	if in.Environment == "" {
		in.Environment = "production"
	}
	if in.Status == "" {
		in.Status = "success"
	}
	if in.Status != "success" && in.Status != "failed" {
		writeError(w, http.StatusBadRequest, "status must be success or failed")
		return
	}
	if len(in.Message) > 2000 {
		in.Message = in.Message[:2000]
	}

	var d Deploy
	err := a.db.QueryRow(r.Context(), `
		INSERT INTO deployments (service, version, commit_sha, environment, status, message, actor)
		VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING `+deployCols,
		in.Service, in.Version, nullIfEmpty(in.CommitSHA), in.Environment, in.Status,
		nullIfEmpty(in.Message), nullIfEmpty(in.Actor),
	).Scan(&d.ID, &d.Service, &d.Version, &d.CommitSHA, &d.Environment, &d.Status, &d.Message, &d.Actor, &d.DeployedAt)
	if err != nil {
		dbError(w, err)
		return
	}
	deploysTotal.WithLabelValues(d.Service, d.Status).Inc()
	slog.Info("deployment recorded", "service", d.Service, "version", d.Version, "status", d.Status)
	writeJSON(w, http.StatusCreated, d)
}

// ---------- incidents ----------

func (a *App) listIncidents(w http.ResponseWriter, r *http.Request) {
	status := r.URL.Query().Get("status")
	if status != "" && status != "open" && status != "resolved" {
		writeError(w, http.StatusBadRequest, "status must be open or resolved")
		return
	}
	limit := queryInt(r, "limit", 50, 1, 500)
	rows, err := a.db.Query(r.Context(),
		`SELECT `+incidentCols+` FROM incidents i LEFT JOIN services s ON s.id = i.service_id
		 WHERE ($1 = '' OR i.status = $1) ORDER BY i.started_at DESC LIMIT $2`, status, limit)
	if err != nil {
		dbError(w, err)
		return
	}
	incidents, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Incident])
	if err != nil {
		dbError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, nonNil(incidents))
}

func (a *App) createIncident(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Title     string `json:"title"`
		Severity  string `json:"severity"`
		ServiceID *int   `json:"service_id"`
		Notes     string `json:"notes"`
	}
	if err := decodeJSON(w, r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	in.Title = strings.TrimSpace(in.Title)
	if in.Title == "" || len(in.Title) > 200 {
		writeError(w, http.StatusBadRequest, "title is required (max 200 characters)")
		return
	}
	if in.Severity == "" {
		in.Severity = "medium"
	}
	switch in.Severity {
	case "low", "medium", "high", "critical":
	default:
		writeError(w, http.StatusBadRequest, "severity must be low, medium, high or critical")
		return
	}

	var id int
	err := a.db.QueryRow(r.Context(),
		`INSERT INTO incidents (service_id, title, severity, notes) VALUES ($1, $2, $3, $4) RETURNING id`,
		in.ServiceID, in.Title, in.Severity, nullIfEmpty(in.Notes)).Scan(&id)
	if pgCode(err) == "23503" {
		writeError(w, http.StatusBadRequest, "service_id does not exist")
		return
	}
	if err != nil {
		dbError(w, err)
		return
	}
	a.refreshOpenIncidents(r.Context())

	inc, err := a.incidentByID(r.Context(), id)
	if err != nil {
		dbError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, inc)
}

// getIncident returns the incident plus the context a responder needs:
// deploys in the 2 hours before it started, and the latest checks of its service.
func (a *App) getIncident(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	inc, err := a.incidentByID(r.Context(), id)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "incident not found")
		return
	}
	if err != nil {
		dbError(w, err)
		return
	}

	rows, err := a.db.Query(r.Context(),
		`SELECT `+deployCols+` FROM deployments
		 WHERE deployed_at BETWEEN $1::timestamptz - interval '2 hours' AND $1::timestamptz
		 ORDER BY deployed_at DESC`, inc.StartedAt)
	if err != nil {
		dbError(w, err)
		return
	}
	suspects, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Deploy])
	if err != nil {
		dbError(w, err)
		return
	}

	checks := []Check{}
	if inc.ServiceID != nil {
		rows, err := a.db.Query(r.Context(),
			`SELECT `+checkCols+` FROM checks
			 WHERE service_id = $1 AND checked_at <= $2::timestamptz + interval '10 minutes'
			 ORDER BY checked_at DESC LIMIT 10`, *inc.ServiceID, inc.StartedAt)
		if err != nil {
			dbError(w, err)
			return
		}
		if checks, err = pgx.CollectRows(rows, pgx.RowToStructByPos[Check]); err != nil {
			dbError(w, err)
			return
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"incident":        inc,
		"suspect_deploys": nonNil(suspects),
		"recent_checks":   nonNil(checks),
	})
}

func (a *App) resolveIncident(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	tag, err := a.db.Exec(r.Context(),
		`UPDATE incidents SET status = 'resolved', resolved_at = now() WHERE id = $1 AND status = 'open'`, id)
	if err != nil {
		dbError(w, err)
		return
	}
	if tag.RowsAffected() == 0 {
		writeError(w, http.StatusNotFound, "incident not found or already resolved")
		return
	}
	a.refreshOpenIncidents(r.Context())
	inc, err := a.incidentByID(r.Context(), id)
	if err != nil {
		dbError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, inc)
}

func (a *App) incidentByID(ctx context.Context, id int) (Incident, error) {
	rows, err := a.db.Query(ctx,
		`SELECT `+incidentCols+` FROM incidents i LEFT JOIN services s ON s.id = i.service_id WHERE i.id = $1`, id)
	if err != nil {
		return Incident{}, err
	}
	return pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[Incident])
}

// ---------- stats ----------

func (a *App) stats(w http.ResponseWriter, r *http.Request) {
	var (
		deploys7d, failed7d, openIncidents, servicesTotal, servicesDown int64
		mttr                                                            *float64
		lastDeploy                                                      *time.Time
	)
	err := a.db.QueryRow(r.Context(), `
		SELECT
		  (SELECT count(*) FROM deployments WHERE deployed_at > now() - interval '7 days'),
		  (SELECT count(*) FROM deployments WHERE deployed_at > now() - interval '7 days' AND status = 'failed'),
		  (SELECT (avg(extract(epoch FROM resolved_at - started_at)) / 60)::float8
		     FROM incidents WHERE status = 'resolved' AND resolved_at > now() - interval '30 days'),
		  (SELECT count(*) FROM incidents WHERE status = 'open'),
		  (SELECT count(*) FROM services),
		  (SELECT count(*) FROM services s WHERE
		     (SELECT ok FROM checks c WHERE c.service_id = s.id ORDER BY c.checked_at DESC LIMIT 1) = false),
		  (SELECT max(deployed_at) FROM deployments)`,
	).Scan(&deploys7d, &failed7d, &mttr, &openIncidents, &servicesTotal, &servicesDown, &lastDeploy)
	if err != nil {
		dbError(w, err)
		return
	}

	var changeFailureRate *float64
	if deploys7d > 0 {
		v := 100 * float64(failed7d) / float64(deploys7d)
		changeFailureRate = &v
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"deploys_7d":               deploys7d,
		"deploy_frequency_per_day": float64(deploys7d) / 7,
		"change_failure_rate":      changeFailureRate,
		"mttr_minutes":             mttr,
		"open_incidents":           openIncidents,
		"services_total":           servicesTotal,
		"services_down":            servicesDown,
		"last_deploy_at":           lastDeploy,
	})
}

// ---------- helpers ----------

// requireToken protects write endpoints that CI calls (bearer token, constant-time compare).
func (a *App) requireToken(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if a.cfg.DeployToken == "" {
			writeError(w, http.StatusServiceUnavailable, "DEPLOY_API_TOKEN is not configured")
			return
		}
		got, found := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !found || subtle.ConstantTimeCompare([]byte(got), []byte(a.cfg.DeployToken)) != 1 {
			writeError(w, http.StatusUnauthorized, "missing or invalid bearer token")
			return
		}
		next(w, r)
	}
}

func validateURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || len(raw) > 500 {
		return fmt.Errorf("url must be a valid http:// or https:// URL")
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func dbError(w http.ResponseWriter, err error) {
	slog.Error("database error", "err", err)
	writeError(w, http.StatusInternalServerError, "internal error")
}

func decodeJSON(w http.ResponseWriter, r *http.Request, v any) error {
	return json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(v)
}

func pathID(w http.ResponseWriter, r *http.Request) (int, bool) {
	id, err := strconv.Atoi(r.PathValue("id"))
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid id")
		return 0, false
	}
	return id, true
}

func queryInt(r *http.Request, key string, def, lo, hi int) int {
	v, err := strconv.Atoi(r.URL.Query().Get(key))
	if err != nil {
		return def
	}
	return min(max(v, lo), hi)
}

func pgCode(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code
	}
	return ""
}

func nullIfEmpty(s string) *string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return &s
}

// nonNil makes empty results encode as [] instead of null.
func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
