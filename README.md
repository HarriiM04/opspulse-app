# OpsPulse — Unified DevOps Control Plane

One compact, Kubernetes-ready app that combines three everyday DevOps tools in a single stack:

| Module | What it does |
|---|---|
| **ShipLog** (deploys) | CI posts every deployment. The app shows history, DORA-style stats, and AI release notes. |
| **StatusPing** (status) | The Go backend checks your URLs on an interval and tracks uptime, latency, and errors. |
| **IncidentBoard** (incidents) | After 3 failed checks in a row an incident opens automatically, and auto-resolves when the service recovers. Each incident lists deploys from the 2 hours before it, and the AI drafts a postmortem. |

---

## Architecture

```mermaid
flowchart LR
    UI["Frontend (React + Vite / Nginx)"] -->|"/api/*"| BE["Backend (Go + pgx + Prometheus)"]
    UI -->|"/api/ai/*"| AI["AI Service (Flask + Gunicorn)"]
    BE -->|"SQL + Advisory Locks"| PG[("PostgreSQL 16")]
    BE -->|"HTTP Health Checks (SSRF-guarded)"| TARGETS["Monitored URLs"]
    AI -->|"Reads Deploys & Incidents"| BE
    AI -->|"Optional LLM / Rule Fallback"| OLL["Ollama (llama3.2:1b)"]
```

## Services

| Folder | Stack | Port | Image |
|---|---|---|---|
| `frontend/` | React 19 + Vite, served by non-root Nginx | 8080 (compose: 3000) | `nginx-unprivileged` |
| `backend/` | Go 1.26, `pgx/v5`, Prometheus client | 8080 | distroless, non-root |
| `ai-service/` | Python Flask + Gunicorn, calls Ollama | 5000 | python slim, non-root |
| — | PostgreSQL 16 (RDS on AWS) | 5432 | `postgres:16-alpine` locally |
| — | Ollama `llama3.2:1b` (optional) | 11434 | `ollama/ollama` |

## Repository Structure

```text
opspulse-app/
├── backend/
│   ├── checker.go         # Interval uptime checker with link-local SSRF guard
│   ├── config.go          # Environment configuration & Postgres DSN builder
│   ├── db.go              # pgx pool, advisory locks, and schema bootstrap
│   ├── handlers.go        # REST API + bearer-authenticated deploy ingestion
│   ├── metrics.go         # Prometheus gauges/counters
│   ├── schema.sql         # PostgreSQL schema
│   ├── main_test.go       # Unit tests (config, SSRF guard)
│   └── Dockerfile         # Multi-stage distroless non-root Go build
├── ai-service/
│   ├── app.py             # Release notes, postmortem, and failure explainer API
│   ├── test_app.py        # Pytest suite
│   └── Dockerfile         # Non-root Python slim image
├── frontend/
│   ├── src/               # React UI (ShipLog, StatusPing, IncidentBoard)
│   ├── nginx/             # Reverse proxy config template
│   └── Dockerfile         # Non-root nginx-unprivileged build
└── docker-compose.yml     # Local orchestration with optional `ai` profile
```

## Run locally

```powershell
docker compose up --build
```

Open http://localhost:3000. Demo data is seeded, and `payments-api (broken on purpose)` opens an incident after about a minute.

To use the real LLM instead of the rule-based fallback (downloads ~1.3 GB):

```powershell
docker compose --profile ai up --build
```

Record a deployment the way CI will:

```powershell
curl.exe -X POST http://localhost:8080/api/deploys -H "Authorization: Bearer local-dev-token" -H "Content-Type: application/json" -d '{\"service\":\"backend\",\"version\":\"v1.2.0\",\"commit_sha\":\"abc1234\",\"status\":\"success\",\"message\":\"Add incident timeline\"}'
```

## API

| Method | Path | Notes |
|---|---|---|
| GET | `/healthz`, `/readyz`, `/metrics` | Liveness, readiness (DB ping), Prometheus |
| GET / POST | `/api/services` | List with status and 24h uptime / add `{name, url}` |
| DELETE | `/api/services/{id}` | Stop monitoring |
| GET | `/api/services/{id}/checks?limit=` | Check history |
| GET | `/api/deploys?service=&limit=` | Deployment history |
| POST | `/api/deploys` | **Bearer token required.** `{service, version, commit_sha, environment, status, message, actor}` |
| GET / POST | `/api/incidents?status=open\|resolved` | List / open `{title, severity, service_id, notes}` |
| GET | `/api/incidents/{id}` | Incident, suspect deploys, recent checks |
| POST | `/api/incidents/{id}/resolve` | Resolve |
| GET | `/api/stats` | Deploys/day, change failure rate, MTTR, open incidents |
| POST | `/api/ai/release-notes` | `{service}` optional |
| POST | `/api/ai/postmortem/{id}` | Postmortem draft |
| POST | `/api/ai/explain/{serviceId}` | Why a check is failing |

## Configuration

Backend (`backend/config.go`):

| Variable | Default | Notes |
|---|---|---|
| `DB_HOST`, `DB_PORT`, `DB_USER`, `DB_PASSWORD`, `DB_NAME` | localhost, 5432, opspulse, —, opspulse | On EKS, injected from Secrets Manager by External Secrets |
| `DB_SSLMODE` | `require` | Keep `require` for RDS; compose uses `disable` |
| `DATABASE_URL` | — | Full DSN, overrides the `DB_*` values |
| `DEPLOY_API_TOKEN` | — | Required for `POST /api/deploys`; store it in Secrets Manager |
| `CHECK_INTERVAL`, `CHECK_TIMEOUT` | `60s`, `10s` | Uptime checker |
| `FAIL_THRESHOLD` | `3` | Failed checks in a row before an incident opens |
| `SEED_DEMO` | `false` | Seed sample services and deploys into an empty DB |

AI service: `BACKEND_URL`, `OLLAMA_URL`, `OLLAMA_MODEL` (`llama3.2:1b`), `OLLAMA_TIMEOUT` (`120` s).

## Built for Kubernetes

- **Probes:** `/healthz` (liveness) and `/readyz` (readiness) on the backend; `/healthz` on the AI service and frontend.
- **Scaling:** the backend can run several replicas. Postgres advisory locks make sure only one replica migrates the schema and runs the checker.
- **Metrics:** `opspulse_service_up`, `opspulse_checks_total`, `opspulse_deploys_total`, `opspulse_incidents_open`, HTTP request rate/latency, and `opspulse_ai_requests_total` (llm vs fallback).
- **Security:** every container runs as non-root. The checker refuses link-local addresses such as `169.254.169.254`, so a user-added URL can't read EC2 instance metadata (SSRF guard).
- **Ingress paths:** `/` → frontend, `/api` → backend, `/api/ai` → ai-service.

## Tests

```powershell
cd backend; go test ./...
cd ai-service; python -m pytest
cd frontend; npm run build
```
