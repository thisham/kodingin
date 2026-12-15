// API client for kodingin-serve. Same origin; the bearer token is the only
// credential and is sent as a header, never in a URL or cookie.

const KEY = 'kodingin.token';

export const auth = {
  get token() {
    return sessionStorage.getItem(KEY) || localStorage.getItem(KEY) || '';
  },
  save(token, remember) {
    this.clear();
    (remember ? localStorage : sessionStorage).setItem(KEY, token);
  },
  clear() {
    sessionStorage.removeItem(KEY);
    localStorage.removeItem(KEY);
  },
};

export class APIError extends Error {
  constructor(status, message) {
    super(message);
    this.status = status;
  }
}

let onUnauthorized = () => {};
export function setUnauthorizedHandler(fn) { onUnauthorized = fn; }

async function request(path, { method = 'GET', body, signal, raw = false, token } = {}) {
  const headers = { Authorization: 'Bearer ' + (token ?? auth.token) };
  if (body !== undefined) headers['Content-Type'] = 'application/json';
  const res = await fetch(path, {
    method, headers, signal, cache: 'no-store', credentials: 'same-origin',
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  if (res.status === 401) {
    if (!token) onUnauthorized();
    throw new APIError(401, 'The token was not accepted.');
  }
  if (!res.ok) {
    let msg = res.statusText;
    try { msg = (await res.json()).error || msg; } catch { /* not JSON */ }
    if (res.status === 429) msg = 'Too many failed sign-ins from this address. Try again later.';
    throw new APIError(res.status, msg);
  }
  return raw ? res : res.json();
}

export const api = {
  info: (token) => request('/v1/info', { token }),
  runs: () => request('/v1/runs?limit=50'),
  run: (id) => request(`/v1/runs/${encodeURIComponent(id)}`),
  start: (prompt, sessionId) => request('/v1/runs', { method: 'POST', body: { prompt, session_id: sessionId || undefined } }),
  cancel: (id) => request(`/v1/runs/${encodeURIComponent(id)}/cancel`, { method: 'POST' }),
  approve: (id, callId, allow, always = false) => request(`/v1/runs/${encodeURIComponent(id)}/approvals/${encodeURIComponent(callId)}`, { method: 'POST', body: { allow, always } }),
  autoApprove: (id, enabled) => request(`/v1/runs/${encodeURIComponent(id)}/auto-approve`, { method: 'POST', body: { enabled } }),
  files: (id) => request(`/v1/runs/${encodeURIComponent(id)}/files`),
  diff: (id, path) => request(`/v1/runs/${encodeURIComponent(id)}/diff?path=${encodeURIComponent(path)}`),
  preview: (path) => request('/v1/previews', { method: 'POST', body: { path } }),
  sessions: () => request('/v1/sessions?limit=100'),
  session: (id) => request(`/v1/sessions/${encodeURIComponent(id)}`),
  history: () => request('/v1/history?limit=100'),
  usage: () => request('/v1/usage'),
  credit: () => request('/v1/credit'),
  async fileBlob(path, type) {
    const res = await request(`/v1/files?path=${encodeURIComponent(path)}`, { raw: true });
    const buf = await res.arrayBuffer();
    return new Blob([buf], { type: type || 'application/octet-stream' });
  },
  async fileText(path) {
    try {
      return await (await this.fileBlob(path)).text();
    } catch (e) {
      if (e.status === 404) return null;
      throw e;
    }
  },
};

// streamEvents reads the run's SSE stream with fetch (EventSource cannot send
// the Authorization header). It reconnects with Last-Event-ID until the run
// ends or the signal aborts. onEvent receives parsed event objects in order.
export async function streamEvents(runId, onEvent, signal) {
  let lastId = null;
  let backoff = 500;
  while (!signal.aborted) {
    let ended = false;
    try {
      const headers = { Authorization: 'Bearer ' + auth.token, Accept: 'text/event-stream' };
      if (lastId !== null) headers['Last-Event-ID'] = String(lastId);
      const res = await fetch(`/v1/runs/${encodeURIComponent(runId)}/events`, { headers, signal, cache: 'no-store', credentials: 'same-origin' });
      if (res.status === 401) { onUnauthorized(); return; }
      if (!res.ok) throw new APIError(res.status, res.statusText);
      backoff = 500;
      const reader = res.body.pipeThrough(new TextDecoderStream()).getReader();
      let buf = '';
      for (;;) {
        const { value, done } = await reader.read();
        if (done) break;
        buf += value;
        let cut;
        while ((cut = buf.indexOf('\n\n')) >= 0) {
          const block = buf.slice(0, cut);
          buf = buf.slice(cut + 2);
          let id = null; let data = '';
          for (const line of block.split('\n')) {
            if (line.startsWith('id: ')) id = Number(line.slice(4));
            else if (line.startsWith('data: ')) data += line.slice(6);
          }
          if (!data) continue;
          if (id !== null) lastId = id;
          const ev = JSON.parse(data);
          onEvent(ev);
          if (ev.kind === 'status') ended = true;
        }
      }
      // The server closes the stream when the run is over.
      if (ended) return;
      const run = await api.run(runId).catch(() => null);
      if (!run || run.status !== 'running') return;
    } catch (e) {
      if (signal.aborted) return;
      if (e.status === 404) return;
    }
    await new Promise((r) => setTimeout(r, backoff));
    backoff = Math.min(backoff * 2, 8000);
  }
}
