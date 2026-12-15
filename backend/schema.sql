CREATE TABLE IF NOT EXISTS services (
  id         SERIAL PRIMARY KEY,
  name       TEXT NOT NULL UNIQUE,
  url        TEXT NOT NULL,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS checks (
  id          BIGSERIAL PRIMARY KEY,
  service_id  INT NOT NULL REFERENCES services(id) ON DELETE CASCADE,
  ok          BOOLEAN NOT NULL,
  status_code INT,
  latency_ms  INT NOT NULL,
  error       TEXT,
  checked_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_checks_service_time ON checks (service_id, checked_at DESC);

CREATE TABLE IF NOT EXISTS deployments (
  id          SERIAL PRIMARY KEY,
  service     TEXT NOT NULL,
  version     TEXT NOT NULL,
  commit_sha  TEXT,
  environment TEXT NOT NULL DEFAULT 'production',
  status      TEXT NOT NULL DEFAULT 'success' CHECK (status IN ('success', 'failed')),
  message     TEXT,
  actor       TEXT,
  deployed_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_deployments_time ON deployments (deployed_at DESC);

CREATE TABLE IF NOT EXISTS incidents (
  id          SERIAL PRIMARY KEY,
  service_id  INT REFERENCES services(id) ON DELETE SET NULL,
  title       TEXT NOT NULL,
  severity    TEXT NOT NULL DEFAULT 'medium' CHECK (severity IN ('low', 'medium', 'high', 'critical')),
  status      TEXT NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'resolved')),
  source      TEXT NOT NULL DEFAULT 'manual' CHECK (source IN ('manual', 'auto')),
  notes       TEXT,
  started_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
  resolved_at TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS idx_incidents_status ON incidents (status, started_at DESC);
