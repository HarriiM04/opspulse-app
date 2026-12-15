import { useCallback, useEffect, useMemo, useState } from 'react';
import { api } from './api.js';

const POLL_MS = 15000;

// ---------- hooks & small helpers ----------

function usePoll(fetcher, deps = []) {
  const [data, setData] = useState(null);
  const [error, setError] = useState(null);
  // eslint-disable-next-line react-hooks/exhaustive-deps
  const load = useCallback(fetcher, deps);
  const reload = useCallback(async () => {
    try {
      setData(await load());
      setError(null);
    } catch (e) {
      setError(e.message);
    }
  }, [load]);
  useEffect(() => {
    reload();
    const t = setInterval(reload, POLL_MS);
    return () => clearInterval(t);
  }, [reload]);
  return { data, error, reload };
}

function useAi() {
  const [result, setResult] = useState(null);
  const run = async (fn) => {
    setResult({ loading: true });
    try {
      setResult(await fn());
    } catch (e) {
      setResult({ error: e.message });
    }
  };
  return [result, run];
}

function timeAgo(iso) {
  if (!iso) return '—';
  const s = Math.max(0, Math.round((Date.now() - new Date(iso).getTime()) / 1000));
  if (s < 60) return `${s}s ago`;
  if (s < 3600) return `${Math.round(s / 60)}m ago`;
  if (s < 86400) return `${Math.round(s / 3600)}h ago`;
  return `${Math.round(s / 86400)}d ago`;
}

const num = (v, digits = 1) => (v == null ? '—' : Number(v).toFixed(digits));

function duration(start, end) {
  const mins = Math.round(((end ? new Date(end) : new Date()) - new Date(start)) / 60000);
  return mins < 60 ? `${mins} min` : `${Math.floor(mins / 60)}h ${mins % 60}m`;
}

const Badge = ({ kind, children }) => <span className={`badge badge-${kind}`}>{children}</span>;

const Dot = ({ up }) => (
  <span className={`dot ${up == null ? 'dot-unknown' : up ? 'dot-up' : 'dot-down'}`} title={up == null ? 'not checked yet' : up ? 'up' : 'down'} />
);

const ErrorBox = ({ error }) => (error ? <div className="error">⚠ {error}</div> : null);

function AiBox({ result }) {
  if (!result) return null;
  const head = result.loading
    ? 'AI · thinking… (CPU inference can take up to a minute)'
    : result.error
      ? 'AI · error'
      : `AI · ${result.source === 'llm' ? result.model : 'rule-based fallback (Ollama not available)'}`;
  return (
    <div className="ai">
      <div className="ai-head">{head}</div>
      {result.error && <div className="error">{result.error}</div>}
      {result.text && <pre>{result.text}</pre>}
    </div>
  );
}

function Card({ label, value, hint, tone }) {
  return (
    <div className={`card ${tone ? `card-${tone}` : ''}`}>
      <div className="card-label">{label}</div>
      <div className="card-value">{value}</div>
      {hint && <div className="card-hint">{hint}</div>}
    </div>
  );
}

// ---------- pages ----------

function Overview({ goTo }) {
  const stats = usePoll(api.stats);
  const services = usePoll(api.services);
  const incidents = usePoll(() => api.incidents('open'));
  const s = stats.data;

  return (
    <>
      <ErrorBox error={stats.error || services.error || incidents.error} />
      <div className="cards">
        <Card
          label="Services up"
          value={s ? `${s.services_total - s.services_down} / ${s.services_total}` : '—'}
          tone={s ? (s.services_down > 0 ? 'bad' : 'good') : undefined}
        />
        <Card label="Open incidents" value={s?.open_incidents ?? '—'} tone={s ? (s.open_incidents > 0 ? 'bad' : 'good') : undefined} />
        <Card label="Deploys · 7 days" value={s?.deploys_7d ?? '—'} hint={s ? `${num(s.deploy_frequency_per_day)} per day` : ''} />
        <Card label="Change failure rate" value={s?.change_failure_rate == null ? '—' : `${num(s.change_failure_rate)}%`} hint="failed deploys · 7 days" />
        <Card label="MTTR" value={s?.mttr_minutes == null ? '—' : `${num(s.mttr_minutes)} min`} hint="mean time to recover · 30 days" />
      </div>

      <div className="grid2">
        <section className="panel">
          <h2>
            Service status <button className="link" onClick={() => goTo('status')}>manage →</button>
          </h2>
          {services.data?.length === 0 && <p className="muted">No services yet.</p>}
          <ul className="list">
            {services.data?.map((svc) => (
              <li key={svc.id}>
                <Dot up={svc.up} /> <strong>{svc.name}</strong>
                <span className="muted right">{svc.uptime_24h == null ? '—' : `${num(svc.uptime_24h)}% · 24h`}</span>
              </li>
            ))}
          </ul>
        </section>

        <section className="panel">
          <h2>
            Open incidents <button className="link" onClick={() => goTo('incidents')}>all →</button>
          </h2>
          {incidents.data?.length === 0 && <p className="muted">All clear. No open incidents.</p>}
          <ul className="list">
            {incidents.data?.map((inc) => (
              <li key={inc.id}>
                <Badge kind={inc.severity}>{inc.severity}</Badge> {inc.title}
                <span className="muted right">{duration(inc.started_at)}</span>
              </li>
            ))}
          </ul>
        </section>
      </div>
    </>
  );
}

function Status() {
  const services = usePoll(api.services);
  const [form, setForm] = useState({ name: '', url: '' });
  const [formError, setFormError] = useState(null);
  const [explaining, setExplaining] = useState(null);
  const [ai, runAi] = useAi();

  const add = async (e) => {
    e.preventDefault();
    try {
      await api.addService(form);
      setForm({ name: '', url: '' });
      setFormError(null);
      services.reload();
    } catch (err) {
      setFormError(err.message);
    }
  };

  const remove = async (svc) => {
    if (!window.confirm(`Stop monitoring ${svc.name}? Its check history is deleted too.`)) return;
    await api.deleteService(svc.id).catch((err) => setFormError(err.message));
    services.reload();
  };

  const explain = (svc) => {
    setExplaining(svc.name);
    runAi(() => api.aiExplain(svc.id));
  };

  return (
    <>
      <ErrorBox error={services.error} />
      <form className="panel form-row" onSubmit={add}>
        <input placeholder="Name, e.g. checkout-api" value={form.name} onChange={(e) => setForm({ ...form, name: e.target.value })} required />
        <input placeholder="https://example.com/health" value={form.url} onChange={(e) => setForm({ ...form, url: e.target.value })} required />
        <button type="submit">Add service</button>
      </form>
      <ErrorBox error={formError} />

      <section className="panel">
        <h2>Monitored services</h2>
        <table>
          <thead>
            <tr>
              <th></th><th>Service</th><th>Uptime 24h</th><th>Latency</th><th>Last check</th><th>Last error</th><th></th>
            </tr>
          </thead>
          <tbody>
            {services.data?.map((svc) => (
              <tr key={svc.id}>
                <td><Dot up={svc.up} /></td>
                <td>
                  <strong>{svc.name}</strong>
                  <div className="muted small">{svc.url}</div>
                </td>
                <td>{svc.uptime_24h == null ? '—' : `${num(svc.uptime_24h)}%`}</td>
                <td>{svc.last_latency_ms == null ? '—' : `${svc.last_latency_ms} ms`}</td>
                <td>{timeAgo(svc.last_checked_at)}</td>
                <td className="small err-text">{svc.last_error || ''}</td>
                <td className="actions">
                  {svc.up === false && <button onClick={() => explain(svc)}>Explain</button>}
                  <button className="ghost" onClick={() => remove(svc)}>Delete</button>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
        {services.data?.length === 0 && <p className="muted">No services yet. Add one above.</p>}
      </section>

      {ai && (
        <section className="panel">
          <h2>Why is {explaining} failing?</h2>
          <AiBox result={ai} />
        </section>
      )}
    </>
  );
}

function Deploys() {
  const deploys = usePoll(() => api.deploys(200));
  const [service, setService] = useState('');
  const [ai, runAi] = useAi();

  const serviceNames = useMemo(() => [...new Set((deploys.data || []).map((d) => d.service))].sort(), [deploys.data]);
  const rows = (deploys.data || []).filter((d) => !service || d.service === service);

  return (
    <>
      <ErrorBox error={deploys.error} />
      <section className="panel">
        <h2>
          Deployment history
          <span className="right toolbar">
            <select value={service} onChange={(e) => setService(e.target.value)}>
              <option value="">All services</option>
              {serviceNames.map((n) => <option key={n} value={n}>{n}</option>)}
            </select>
            <button onClick={() => runAi(() => api.aiReleaseNotes(service))}>Generate release notes</button>
          </span>
        </h2>
        <AiBox result={ai} />
        <table>
          <thead>
            <tr>
              <th>Service</th><th>Version</th><th>Commit</th><th>Env</th><th>Status</th><th>Message</th><th>When</th>
            </tr>
          </thead>
          <tbody>
            {rows.map((d) => (
              <tr key={d.id}>
                <td><strong>{d.service}</strong></td>
                <td><code>{d.version}</code></td>
                <td><code>{d.commit_sha ? d.commit_sha.slice(0, 7) : '—'}</code></td>
                <td>{d.environment}</td>
                <td><Badge kind={d.status}>{d.status}</Badge></td>
                <td className="small">{d.message || ''}</td>
                <td title={new Date(d.deployed_at).toLocaleString()}>{timeAgo(d.deployed_at)}</td>
              </tr>
            ))}
          </tbody>
        </table>
        {rows.length === 0 && (
          <p className="muted">No deployments yet. CI records them with <code>POST /api/deploys</code>.</p>
        )}
      </section>
    </>
  );
}

function IncidentDetail({ id, onChange }) {
  const detail = usePoll(() => api.incident(id), [id]);
  const [ai, runAi] = useAi();
  const [error, setError] = useState(null);
  const d = detail.data;

  const resolve = async () => {
    try {
      await api.resolveIncident(id);
      detail.reload();
      onChange();
    } catch (err) {
      setError(err.message);
    }
  };

  if (!d) return <section className="panel"><ErrorBox error={detail.error} />Loading…</section>;
  const inc = d.incident;

  return (
    <section className="panel">
      <h2>
        #{inc.id} {inc.title}
        <span className="right toolbar">
          {inc.status === 'open' && <button onClick={resolve}>Resolve</button>}
          <button onClick={() => runAi(() => api.aiPostmortem(id))}>Draft postmortem</button>
        </span>
      </h2>
      <ErrorBox error={error || detail.error} />
      <p>
        <Badge kind={inc.severity}>{inc.severity}</Badge> <Badge kind={inc.status}>{inc.status}</Badge>{' '}
        {inc.source === 'auto' && <Badge kind="auto">auto-detected</Badge>}{' '}
        <span className="muted">
          {inc.service_name || 'no service'} · started {timeAgo(inc.started_at)} · duration {duration(inc.started_at, inc.resolved_at)}
        </span>
      </p>
      {inc.notes && <pre className="notes">{inc.notes}</pre>}

      <h3>Deploys in the 2 hours before</h3>
      {d.suspect_deploys.length === 0 ? (
        <p className="muted">None. A deploy probably did not cause this.</p>
      ) : (
        <ul className="list">
          {d.suspect_deploys.map((dep) => (
            <li key={dep.id}>
              <Badge kind={dep.status}>{dep.status}</Badge> <strong>{dep.service}</strong> <code>{dep.version}</code>{' '}
              <span className="muted">{dep.message} · {timeAgo(dep.deployed_at)}</span>
            </li>
          ))}
        </ul>
      )}

      {d.recent_checks.length > 0 && (
        <>
          <h3>Recent checks</h3>
          <div className="checks">
            {d.recent_checks.map((c) => (
              <span key={c.id} className={`check ${c.ok ? 'check-ok' : 'check-fail'}`} title={`${new Date(c.checked_at).toLocaleTimeString()} · ${c.error || `HTTP ${c.status_code}`}`} />
            ))}
          </div>
        </>
      )}

      <AiBox result={ai} />
    </section>
  );
}

function Incidents() {
  const [filter, setFilter] = useState('open');
  const list = usePoll(() => api.incidents(filter), [filter]);
  const services = usePoll(api.services);
  const [selected, setSelected] = useState(null);
  const [form, setForm] = useState({ title: '', severity: 'medium', service_id: '', notes: '' });
  const [formError, setFormError] = useState(null);

  const create = async (e) => {
    e.preventDefault();
    try {
      const body = { title: form.title, severity: form.severity, notes: form.notes };
      if (form.service_id) body.service_id = Number(form.service_id);
      const inc = await api.createIncident(body);
      setForm({ title: '', severity: 'medium', service_id: '', notes: '' });
      setFormError(null);
      setFilter('open');
      list.reload();
      setSelected(inc.id);
    } catch (err) {
      setFormError(err.message);
    }
  };

  return (
    <>
      <form className="panel form-row" onSubmit={create}>
        <input placeholder="What is broken?" value={form.title} onChange={(e) => setForm({ ...form, title: e.target.value })} required />
        <select value={form.severity} onChange={(e) => setForm({ ...form, severity: e.target.value })}>
          {['low', 'medium', 'high', 'critical'].map((s) => <option key={s}>{s}</option>)}
        </select>
        <select value={form.service_id} onChange={(e) => setForm({ ...form, service_id: e.target.value })}>
          <option value="">No service</option>
          {services.data?.map((s) => <option key={s.id} value={s.id}>{s.name}</option>)}
        </select>
        <input placeholder="Notes (optional)" value={form.notes} onChange={(e) => setForm({ ...form, notes: e.target.value })} />
        <button type="submit">Open incident</button>
      </form>
      <ErrorBox error={formError || list.error} />

      <div className="grid2">
        <section className="panel">
          <h2>
            Incidents
            <span className="right toolbar">
              {['open', 'resolved', ''].map((f) => (
                <button key={f || 'all'} className={filter === f ? '' : 'ghost'} onClick={() => setFilter(f)}>
                  {f || 'all'}
                </button>
              ))}
            </span>
          </h2>
          {list.data?.length === 0 && <p className="muted">Nothing here.</p>}
          <ul className="list clickable">
            {list.data?.map((inc) => (
              <li key={inc.id} className={selected === inc.id ? 'selected' : ''} onClick={() => setSelected(inc.id)}>
                <Badge kind={inc.severity}>{inc.severity}</Badge> {inc.title}
                {inc.source === 'auto' && <span className="muted small"> · auto</span>}
                <span className="muted right">{timeAgo(inc.started_at)}</span>
              </li>
            ))}
          </ul>
        </section>
        {selected ? (
          <IncidentDetail key={selected} id={selected} onChange={list.reload} />
        ) : (
          <section className="panel muted">Select an incident to see suspect deploys, checks and an AI postmortem draft.</section>
        )}
      </div>
    </>
  );
}

// ---------- shell ----------

const TABS = [
  ['overview', 'Overview'],
  ['status', 'Status'],
  ['deploys', 'Deploys'],
  ['incidents', 'Incidents'],
];

export default function App() {
  const [tab, setTab] = useState('overview');
  return (
    <div className="app">
      <header>
        <div className="brand">
          <span className="logo">◉</span> OpsPulse
          <span className="tagline">deploys · status · incidents</span>
        </div>
        <nav>
          {TABS.map(([key, label]) => (
            <button key={key} className={tab === key ? 'active' : ''} onClick={() => setTab(key)}>
              {label}
            </button>
          ))}
        </nav>
      </header>
      <main>
        {tab === 'overview' && <Overview goTo={setTab} />}
        {tab === 'status' && <Status />}
        {tab === 'deploys' && <Deploys />}
        {tab === 'incidents' && <Incidents />}
      </main>
    </div>
  );
}
