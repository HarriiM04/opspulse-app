// Same-origin calls: Nginx (compose) or the ALB (EKS) routes /api and /api/ai.
async function request(path, { method = 'GET', body } = {}) {
  const res = await fetch(path, {
    method,
    headers: body ? { 'Content-Type': 'application/json' } : undefined,
    body: body ? JSON.stringify(body) : undefined,
  });
  const text = await res.text();
  let data = null;
  try {
    data = text ? JSON.parse(text) : null;
  } catch {
    data = null;
  }
  if (!res.ok) throw new Error(data?.error || `HTTP ${res.status}`);
  return data;
}

const qs = (params) => {
  const p = new URLSearchParams(Object.entries(params).filter(([, v]) => v !== '' && v != null));
  const s = p.toString();
  return s ? `?${s}` : '';
};

export const api = {
  stats: () => request('/api/stats'),

  services: () => request('/api/services'),
  addService: (body) => request('/api/services', { method: 'POST', body }),
  deleteService: (id) => request(`/api/services/${id}`, { method: 'DELETE' }),

  deploys: (limit = 200) => request(`/api/deploys${qs({ limit })}`),

  incidents: (status = '') => request(`/api/incidents${qs({ status, limit: 100 })}`),
  incident: (id) => request(`/api/incidents/${id}`),
  createIncident: (body) => request('/api/incidents', { method: 'POST', body }),
  resolveIncident: (id) => request(`/api/incidents/${id}/resolve`, { method: 'POST' }),

  aiReleaseNotes: (service = '') => request('/api/ai/release-notes', { method: 'POST', body: { service } }),
  aiPostmortem: (id) => request(`/api/ai/postmortem/${id}`, { method: 'POST' }),
  aiExplain: (serviceId) => request(`/api/ai/explain/${serviceId}`, { method: 'POST' }),
};
