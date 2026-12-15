package main

import (
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// Prometheus metrics, scraped by kube-prometheus-stack through a ServiceMonitor.
var (
	httpRequests = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "opspulse_http_requests_total", Help: "HTTP requests by route and status code.",
	}, []string{"route", "code"})

	httpDuration = promauto.NewHistogramVec(prometheus.HistogramOpts{
		Name: "opspulse_http_request_duration_seconds", Help: "HTTP request latency by route.",
		Buckets: prometheus.DefBuckets,
	}, []string{"route"})

	checksTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "opspulse_checks_total", Help: "Uptime checks by service and result (up/down).",
	}, []string{"service", "result"})

	checkLatency = promauto.NewHistogramVec(prometheus.HistogramOpts{
		Name: "opspulse_check_latency_seconds", Help: "Uptime check latency by service.",
		Buckets: []float64{0.05, 0.1, 0.25, 0.5, 1, 2, 5, 10},
	}, []string{"service"})

	serviceUp = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "opspulse_service_up", Help: "1 if the last check of a service passed, 0 if it failed.",
	}, []string{"service"})

	deploysTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "opspulse_deploys_total", Help: "Deployments recorded by service and status.",
	}, []string{"service", "status"})

	incidentsOpen = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "opspulse_incidents_open", Help: "Number of open incidents.",
	})
)

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

// instrument records metrics and a log line for every request except probes.
func (a *App) instrument(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)

		route := r.Pattern // set by ServeMux, e.g. "GET /api/services/{id}/checks"
		if route == "" {
			route = "unmatched"
		}
		elapsed := time.Since(start)
		httpRequests.WithLabelValues(route, strconv.Itoa(rec.status)).Inc()
		httpDuration.WithLabelValues(route).Observe(elapsed.Seconds())

		switch r.URL.Path {
		case "/healthz", "/readyz", "/metrics":
		default:
			slog.Info("request", "method", r.Method, "path", r.URL.Path, "status", rec.status, "ms", elapsed.Milliseconds())
		}
	})
}
