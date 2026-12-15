// kodingin web client: a phone-first UI for kodingin-serve.
import { h, put, clear, icon, toast, ago, compact, duration, shortPath } from './lib/dom.js';
import { api, auth, streamEvents, setUnauthorizedHandler } from './lib/api.js';
import { renderMarkdown } from './lib/md.js';
import { renderDiff, diffStats } from './lib/diff.js';

const app = document.getElementById('app');
const touch = matchMedia('(pointer: coarse)').matches;
let info = null;
let teardown = [];          // cleanups for the current view
const runsWatchers = new Set();
let runsCache = { runs: [], active: 0, max_active: 4 };

setUnauthorizedHandler(() => {
  auth.clear();
  if (!location.hash.startsWith('#/connect')) location.hash = '#/connect';
});

// ---------- routing

function parseHash() {
  const raw = location.hash.replace(/^#/, '') || '/';
  const [path, query = ''] = raw.split('?');
  return { parts: path.split('/').filter(Boolean).map(decodeURIComponent), params: new URLSearchParams(query) };
}

async function route() {
  for (const fn of teardown.splice(0)) fn();
  const { parts, params } = parseHash();
  if (!auth.token && parts[0] !== 'connect') { location.hash = '#/connect'; return; }
  if (parts[0] === 'connect') return connectView();
  if (!info) {
    try { info = await api.info(); } catch (e) { if (e.status !== 401) showFatal(e); return; }
  }
  startRunsPoll();
  const [a, b, c] = parts;
  if (!a) return homeView(params);
  if (a === 'run' && b && !c) return runView(b);
  if (a === 'run' && b && c === 'files') return filesView(b, params.get('path'), params.get('tab') || 'files');
  if (a === 'run' && b && c === 'preview') return previewView(b, params.get('path'));
  if (a === 'sessions' || a === 'history') return sessionsView(a);
  if (a === 'session' && b) return transcriptView(b);
  if (a === 'usage' || a === 'credit') return usageView(a);
  location.hash = '#/';
}

window.addEventListener('hashchange', route);
route(); // module scripts run after parsing

function onTeardown(fn) { teardown.push(fn); }

function showFatal(e) {
  mount(h('div', { class: 'center-msg' },
    h('h1', { text: 'Could not reach the server' }),
    h('p', { class: 'muted', text: e.message }),
    h('button', { class: 'btn', text: 'Retry', onclick: () => route() })));
}

function mount(node) {
  put(clear(app), node);
  window.scrollTo(0, 0);
}

// ---------- shared polling of /v1/runs

let pollTimer = null;
function startRunsPoll() {
  if (pollTimer) return;
  const tick = async () => {
    if (document.visibilityState === 'visible' && auth.token) {
      try {
        runsCache = await api.runs();
        for (const fn of runsWatchers) fn(runsCache);
      } catch { /* shown by views */ }
    }
    pollTimer = setTimeout(tick, 4000);
  };
  tick();
  document.addEventListener('visibilitychange', () => {
    if (document.visibilityState === 'visible') { clearTimeout(pollTimer); tick(); }
  });
}

function watchRuns(fn) {
  runsWatchers.add(fn);
  fn(runsCache);
  onTeardown(() => runsWatchers.delete(fn));
}

async function refreshRuns() {
  try {
    runsCache = await api.runs();
    for (const fn of runsWatchers) fn(runsCache);
  } catch { /* ignore */ }
}

// ---------- layout

function statusPill(run) {
  let label = run.status; let cls = run.status;
  if (run.status === 'running' && run.pending_approvals > 0) { label = 'Awaiting approval'; cls = 'waiting'; }
  const names = { running: 'Running', completed: 'Completed', failed: 'Failed', cancelled: 'Cancelled' };
  return h('span', { class: 'pill ' + cls, text: names[label] || label });
}

function runCard(run, current) {
  const meta = run.status === 'running'
    ? `${duration(Date.now() - new Date(run.started))} · ${compact(run.prompt_tokens)} in`
    : `${ago(run.finished || run.started)}${run.files_changed ? ` · ${run.files_changed} file${run.files_changed > 1 ? 's' : ''}` : ''}`;
  return h('a', { class: 'run-card' + (current ? ' current' : ''), href: `#/run/${encodeURIComponent(run.id)}` },
    h('span', { class: 'run-title', text: run.prompt || '(no prompt)' }),
    h('span', { class: 'run-meta' }, statusPill(run), h('span', { class: 'mono', text: meta })));
}

function approvalBanner(skipRunId) {
  const box = h('div', { class: 'banner-slot' });
  watchRuns((data) => {
    clear(box);
    const waiting = data.runs.filter((r) => r.status === 'running' && r.pending_approvals > 0 && r.id !== skipRunId);
    if (!waiting.length) return;
    const r = waiting[0];
    put(box, h('a', { class: 'banner', href: `#/run/${encodeURIComponent(r.id)}` },
      icon('warn', 20),
      h('span', { class: 'banner-text' },
        h('strong', { text: waiting.length > 1 ? `${waiting.length} runs need your approval` : 'A tool call needs your approval' }),
        h('span', { text: r.prompt })),
      h('span', { class: 'banner-cta', text: 'Review' })));
  });
  return box;
}

function shell(main, { active = 'runs', runId = null, title = null } = {}) {
  const sideRuns = h('div', { class: 'side-runs' });
  watchRuns((data) => {
    clear(sideRuns);
    const running = data.runs.filter((r) => r.status === 'running');
    const done = data.runs.filter((r) => r.status !== 'running');
    if (running.length) put(sideRuns, h('h2', { class: 'label', text: 'Active' }), running.map((r) => runCard(r, r.id === runId)));
    if (done.length) put(sideRuns, h('h2', { class: 'label', text: 'Recent runs' }), done.slice(0, 12).map((r) => runCard(r, r.id === runId)));
    if (!data.runs.length) put(sideRuns, h('p', { class: 'muted small', text: 'No runs yet on this server.' }));
  });
  const navLink = (key, href, ic, label) => h('a', { class: 'nav-link' + (active === key ? ' active' : ''), href, 'aria-current': active === key ? 'page' : undefined }, icon(ic, 16), label);
  const workspace = info.workdir.split('/').filter(Boolean).slice(-2).join('/');
  return h('div', { class: 'shell' },
    h('header', { class: 'topbar' },
      h('a', { class: 'brand', href: '#/', 'aria-label': 'kodingin home' }, 'kodingin', h('span', { class: 'accent', text: '_' })),
      h('span', { class: 'top-meta mono' }, h('span', { class: 'dot ok' }), `~/${workspace} · ${info.model}`),
      title ? h('span', { class: 'top-title', text: title }) : null,
      h('span', { class: 'grow' }),
      h('a', { class: 'icon-btn only-narrow', href: '#/sessions', 'aria-label': 'Sessions and history' }, icon('clock')),
      h('a', { class: 'icon-btn only-narrow', href: '#/usage', 'aria-label': 'Usage and credit' }, icon('chart')),
      h('button', { class: 'icon-btn', type: 'button', 'aria-label': 'Disconnect', title: 'Disconnect', onclick: () => { auth.clear(); info = null; location.hash = '#/connect'; } }, icon('logout'))),
    h('div', { class: 'layout' },
      h('aside', { class: 'side' },
        h('a', { class: 'btn primary block', href: '#/' }, icon('plus', 16), 'New run'),
        h('nav', { class: 'side-nav', 'aria-label': 'Sections' },
          navLink('runs', '#/', 'run', 'Runs'),
          navLink('sessions', '#/sessions', 'clock', 'Sessions & history'),
          navLink('usage', '#/usage', 'chart', 'Usage & credit')),
        sideRuns),
      h('main', { class: 'main', id: 'main' }, main)));
}

// ---------- connect

function connectView() {
  const input = h('input', { id: 'token', type: 'password', autocomplete: 'current-password', required: true, spellcheck: false, class: 'input mono', placeholder: 'KODINGIN_SERVE_TOKEN' });
  const remember = h('input', { id: 'remember', type: 'checkbox' });
  const err = h('p', { class: 'error', role: 'alert' });
  const btn = h('button', { class: 'btn primary block lg', type: 'submit', text: 'Connect' });
  const form = h('form', { class: 'connect-form', onsubmit: async (e) => {
    e.preventDefault();
    err.textContent = '';
    btn.disabled = true;
    try {
      const token = input.value.trim();
      info = await api.info(token);
      auth.save(token, remember.checked);
      location.hash = '#/';
    } catch (ex) {
      err.textContent = ex.status === 401 ? 'That token was not accepted.' : ex.message;
    } finally { btn.disabled = false; }
  } },
  h('div', { class: 'field' },
    h('label', { for: 'token', text: 'Access token' }),
    input,
    h('span', { class: 'hint' }, 'The value of ', h('code', { text: 'KODINGIN_SERVE_TOKEN' }), ' on the server.')),
  h('label', { class: 'check', for: 'remember' }, remember, 'Remember on this device'),
  err, btn);
  mount(h('div', { class: 'connect' },
    h('div', { class: 'connect-head' },
      h('div', { class: 'logo-tile mono', text: '>_' }),
      h('h1', { text: 'Connect to your agent' }),
      h('p', { class: 'muted' }, 'Signed in to ', h('span', { class: 'mono', text: location.host }), '. Prompts run on that machine, inside its workspace.')),
    form,
    h('div', { class: 'note' }, icon('lock', 18),
      h('p', { text: 'The token gives full control of the agent, including shell commands. Keep "Remember" off on shared devices.' }))));
  input.focus();
}

// ---------- composer

function composer({ placeholder, sessionId = '', onSent, withSessionPicker = false, disabledReason = '' }) {
  const ta = h('textarea', { class: 'input composer-input', rows: 2, placeholder, 'aria-label': 'Prompt', maxlength: 100000 });
  const select = withSessionPicker ? h('select', { class: 'input select', 'aria-label': 'Session' }, h('option', { value: '', text: 'New session' })) : null;
  if (select) {
    api.sessions().then(({ sessions }) => {
      for (const s of sessions.slice(0, 30)) put(select, h('option', { value: s.id, text: `↻ ${s.title}` }));
      if (sessionId) select.value = sessionId;
      if (sessionId && select.value !== sessionId) put(select, h('option', { value: sessionId, text: `↻ ${sessionId}`, selected: true }));
    }).catch(() => {});
  }
  const send = h('button', { class: 'btn primary', type: 'submit' }, 'Run', icon('send', 16));
  const form = h('form', { class: 'composer', onsubmit: async (e) => {
    e.preventDefault();
    const prompt = ta.value.trim();
    if (!prompt) return;
    send.disabled = true;
    try {
      const { id } = await api.start(prompt, select ? select.value : sessionId);
      ta.value = '';
      refreshRuns();
      onSent ? onSent(id) : (location.hash = `#/run/${encodeURIComponent(id)}`);
    } catch (ex) {
      toast(ex.status === 429 ? 'All run slots are busy. Wait for one to finish.' : ex.message);
    } finally { send.disabled = false; }
  } }, ta, h('div', { class: 'composer-row' }, select, h('span', { class: 'grow' }), send));
  ta.addEventListener('keydown', (e) => {
    if (e.key === 'Enter' && !e.shiftKey && !touch && !e.isComposing) { e.preventDefault(); form.requestSubmit(); }
  });
  ta.addEventListener('input', () => { ta.style.height = 'auto'; ta.style.height = Math.min(ta.scrollHeight, 220) + 'px'; });
  if (disabledReason) { ta.disabled = true; send.disabled = true; ta.placeholder = disabledReason; }
  form.setDisabled = (reason) => { ta.disabled = !!reason; send.disabled = !!reason; ta.placeholder = reason || placeholder; };
  return form;
}

// ---------- home

function homeView(params) {
  const list = h('div', { class: 'stack' });
  watchRuns((data) => {
    clear(list);
    const running = data.runs.filter((r) => r.status === 'running');
    const done = data.runs.filter((r) => r.status !== 'running');
    put(list, h('div', { class: 'section-head' }, h('h2', { class: 'label', text: 'Active' }), h('span', { class: 'mono small muted', text: `${data.active} of ${data.max_active} slots` })));
    put(list, running.length ? running.map((r) => runCard(r)) : h('p', { class: 'empty', text: 'Nothing running. Start a run below.' }));
    put(list, h('div', { class: 'section-head' }, h('h2', { class: 'label', text: 'Recent runs' }), h('a', { class: 'link', href: '#/sessions', text: 'All sessions' })));
    put(list, done.length ? done.slice(0, 20).map((r) => runCard(r)) : h('p', { class: 'empty', text: 'Finished runs from the last hour show here. Older work is under Sessions.' }));
  });
  const main = h('div', { class: 'page home' },
    approvalBanner(),
    h('div', { class: 'scroll' }, list),
    composer({ placeholder: 'Ask the agent… e.g. fix the failing tests', sessionId: params.get('session') || '', withSessionPicker: true }));
  mount(shell(main, { active: 'runs' }));
  // A prompt picked from history.
  const draft = sessionStorage.getItem('kodingin.draft');
  if (draft) {
    sessionStorage.removeItem('kodingin.draft');
    const ta = main.querySelector('.composer-input');
    ta.value = draft;
    ta.dispatchEvent(new Event('input'));
    ta.focus();
  }
}

// ---------- run

function argsOf(call) {
  try { return JSON.parse(call.Arguments || '{}'); } catch { return {}; }
}

function toolSummary(call) {
  const a = argsOf(call);
  if (a.path) return a.path;
  if (a.command) return a.command;
  if (a.pattern) return `"${a.pattern}"${a.path ? ' ' + a.path : ''}`;
  if (Array.isArray(a.tasks)) return `${a.tasks.length} read-only task${a.tasks.length > 1 ? 's' : ''}`;
  return call.Arguments && call.Arguments !== '{}' ? call.Arguments.slice(0, 120) : '';
}

function runView(id) {
  const ctrl = new AbortController();
  onTeardown(() => ctrl.abort());
  let run = null;
  const cards = new Map();
  const pending = new Map();
  let filesCount = 0;
  let tokens = { in: 0, out: 0 };

  const titleEl = h('h1', { class: 'run-h1', text: 'Loading…' });
  const metaEl = h('span', { class: 'run-sub mono' });
  const pillSlot = h('span');
  const autoBtn = h('button', { class: 'pill auto', type: 'button', hidden: true, title: 'Ask before every action again', 'aria-label': 'Auto-approve is on. Turn it off' },
    h('span', { text: 'Auto-approve on' }), h('span', { 'aria-hidden': 'true', text: '×' }));
  autoBtn.addEventListener('click', async () => {
    autoBtn.disabled = true;
    try {
      const r = await api.autoApprove(id, false);
      run = { ...run, auto_approve: r.auto_approve };
      updateHeader();
      toast('Auto-approve off: every action asks first again.');
    } catch (e) { toast(e.message); }
    autoBtn.disabled = false;
  });
  const filesBtn = h('a', { class: 'btn ghost small', href: `#/run/${encodeURIComponent(id)}/files`, 'aria-label': 'Artifacts' }, icon('file', 16), h('span', { class: 'mono', text: '0' }));
  const cancelBtn = h('button', { class: 'btn danger small', type: 'button', text: 'Cancel', onclick: async () => {
    cancelBtn.disabled = true;
    try { await api.cancel(id); toast('Cancelling…'); } catch (e) { toast(e.message); cancelBtn.disabled = false; }
  } });
  const log = h('div', { class: 'transcript', 'aria-live': 'polite' });
  const dock = h('aside', { class: 'dock', 'aria-label': 'Approval' });
  const follow = composer({ placeholder: 'Follow up in this session…', disabledReason: 'Wait for this turn to finish…', onSent: (nid) => { location.hash = `#/run/${encodeURIComponent(nid)}`; } });

  const updateHeader = () => {
    if (!run) return;
    titleEl.textContent = run.prompt;
    const elapsed = (run.finished ? new Date(run.finished) : Date.now()) - new Date(run.started);
    metaEl.textContent = `${duration(elapsed)} · in ${compact(Math.max(tokens.in, run.prompt_tokens))} · out ${compact(Math.max(tokens.out, run.completion_tokens))}`;
    put(clear(pillSlot), statusPill({ ...run, pending_approvals: pending.size }));
    autoBtn.hidden = !run.auto_approve;
    filesBtn.lastChild.textContent = String(Math.max(filesCount, run.files_changed || 0));
    cancelBtn.hidden = run.status !== 'running';
    follow.setDisabled(run.status === 'running' ? 'Wait for this turn to finish…' : '');
  };
  const clock = setInterval(updateHeader, 1000);
  onTeardown(() => clearInterval(clock));

  const atBottom = () => window.innerHeight + window.scrollY >= document.body.scrollHeight - 120 || log.scrollHeight - log.scrollTop - log.clientHeight < 120;
  const add = (node) => {
    const stick = atBottom();
    put(log, node);
    if (stick) node.scrollIntoView({ block: 'end' });
  };

  const renderDock = () => {
    clear(dock);
    dock.classList.toggle('open', pending.size > 0);
    document.body.classList.toggle('dock-open', pending.size > 0);
    if (!pending.size) return;
    const [callId, p] = pending.entries().next().value;
    put(dock, approvalCard(id, callId, p, pending.size, () => { pending.delete(callId); renderDock(); updateHeader(); }));
  };
  onTeardown(() => document.body.classList.remove('dock-open'));

  const onEvent = (ev) => {
    switch (ev.kind) {
      case 'assistant_text':
        if (ev.text) add(h('div', { class: 'msg assistant' }, renderMarkdown(ev.text)));
        break;
      case 'tool_call': {
        const out = h('pre', { class: 'tool-out', hidden: true });
        const state = h('span', { class: 'tool-state running', 'aria-label': 'running' });
        const head = h('button', { class: 'tool-head', type: 'button', 'aria-expanded': 'false', onclick: () => {
          out.hidden = !out.hidden;
          head.setAttribute('aria-expanded', String(!out.hidden));
        } }, state, h('span', { class: 'tool-name', text: ev.call.Name }), h('span', { class: 'tool-arg', text: toolSummary(ev.call) }));
        const card = h('div', { class: 'tool' }, head, out);
        cards.set(ev.call.ID, { card, out, state });
        add(card);
        break;
      }
      case 'tool_result': {
        const c = cards.get(ev.call?.ID);
        if (!c) break;
        c.state.className = 'tool-state ' + (ev.error ? 'err' : 'ok');
        c.state.setAttribute('aria-label', ev.error ? 'failed' : 'done');
        c.out.textContent = ev.error ? `error: ${ev.error}` : (ev.output || '(no output)');
        break;
      }
      case 'usage':
        if (ev.usage) { tokens.in += ev.usage.PromptTokens || 0; tokens.out += ev.usage.CompletionTokens || 0; }
        break;
      case 'approval_request':
        pending.set(ev.call.ID, { call: ev.call, deadline: ev.deadline ? new Date(ev.deadline) : new Date(Date.now() + 120000) });
        if (navigator.vibrate) navigator.vibrate(120);
        renderDock();
        break;
      case 'approval_closed': {
        pending.delete(ev.call?.ID);
        const c = cards.get(ev.call?.ID);
        if (c && !ev.allow) c.card.classList.add('denied');
        renderDock();
        break;
      }
      case 'auto_approve':
        if (run) run.auto_approve = !!ev.allow;
        add(h('div', { class: 'msg system', text: ev.allow
          ? 'Auto-approve on: actions in this session run without asking. Tap “Auto-approve on” to turn it off.'
          : 'Auto-approve off: every action asks first again.' }));
        break;
      case 'file_changed':
        filesCount++;
        add(h('a', { class: 'file-chip', href: `#/run/${encodeURIComponent(id)}/files?path=${encodeURIComponent(ev.file.path)}` },
          icon('file', 14), h('span', { class: 'mono', text: shortPath(ev.file.path) }), h('span', { class: 'muted', text: ev.file.created ? 'created' : 'modified' })));
        break;
      case 'session_saved':
        if (run) run.session_id = ev.text;
        break;
      case 'session_save_error':
        add(h('div', { class: 'msg system err', text: `Session not saved: ${ev.error}` }));
        break;
      case 'status':
        if (run) { run.status = ev.status; run.finished = ev.at; }
        if (ev.status !== 'completed') add(h('div', { class: 'msg system ' + (ev.status === 'failed' ? 'err' : ''), text: ev.status === 'cancelled' ? 'Run cancelled.' : `Run failed: ${ev.error || 'unknown error'}` }));
        pending.clear();
        renderDock();
        refreshRuns();
        break;
      default:
        break;
    }
    updateHeader();
  };

  const main = h('div', { class: 'page run' },
    h('div', { class: 'run-head' },
      h('a', { class: 'icon-btn', href: '#/', 'aria-label': 'Back to runs' }, icon('back', 22)),
      h('div', { class: 'run-titles' }, titleEl, h('span', { class: 'run-meta-line' }, pillSlot, autoBtn, metaEl)),
      filesBtn, cancelBtn),
    approvalBanner(id),
    h('div', { class: 'run-body' }, log, dock),
    follow);
  mount(shell(main, { active: 'runs', runId: id }));

  api.run(id).then((r) => {
    run = r;
    add(h('div', { class: 'msg user', text: r.prompt }));
    if (r.session_id) add(h('a', { class: 'link small center', href: `#/session/${encodeURIComponent(r.session_id)}`, text: 'Continues a saved session · view earlier turns' }));
    updateHeader();
    streamEvents(id, onEvent, ctrl.signal).then(() => { if (!ctrl.signal.aborted) api.run(id).then((x) => { run = { ...run, ...x }; updateHeader(); }).catch(() => {}); });
  }).catch((e) => {
    titleEl.textContent = e.status === 404 ? 'Run not found' : 'Could not load run';
    add(h('p', { class: 'empty', text: e.status === 404 ? 'Finished runs are kept for an hour. Find older work under Sessions.' : e.message }));
    follow.setDisabled('Start a new run from Runs');
  });
}

function approvalCard(runId, callId, p, total, done) {
  const { call, deadline } = p;
  const a = argsOf(call);
  const timer = h('span', { class: 'mono countdown' });
  const bar = h('div', { class: 'bar-fill' });
  const tick = () => {
    const left = deadline - Date.now();
    timer.textContent = left > 0 ? `denies in ${Math.floor(left / 60000)}:${String(Math.floor(left / 1000) % 60).padStart(2, '0')}` : 'denied (timed out)';
    bar.style.width = Math.max(0, Math.min(100, (left / 120000) * 100)) + '%';
  };
  tick();
  const iv = setInterval(tick, 1000);
  onTeardown(() => clearInterval(iv));

  const body = h('div', { class: 'approval-body' });
  if (call.Name === 'edit_file') {
    put(body, renderDiff(a.old_string || '', a.new_string || '', { context: 2 }));
  } else if (call.Name === 'write_file') {
    put(body, h('p', { class: 'muted small', text: 'Loading current file…' }));
    api.fileText(a.path).then((cur) => {
      clear(body);
      if (cur === null) put(body, h('p', { class: 'small muted', text: 'New file.' }));
      put(body, renderDiff(cur || '', a.content || '', { context: 2 }));
    }).catch(() => { put(clear(body), renderDiff('', a.content || '', { context: 2 })); });
  } else if (a.command) {
    put(body, h('pre', { class: 'code-block', text: '$ ' + a.command }));
  } else {
    put(body, h('pre', { class: 'code-block', text: JSON.stringify(a, null, 2) }));
  }
  const decide = async (allow, btn, always = false) => {
    btn.disabled = true;
    try {
      await api.approve(runId, callId, allow, always);
      clearInterval(iv);
      done();
    } catch (e) {
      toast(e.status === 404 ? 'This request already closed.' : e.message);
      if (e.status === 404) done();
      btn.disabled = false;
    }
  };
  const deny = h('button', { class: 'btn ghost lg', type: 'button', text: 'Deny' });
  const allow = h('button', { class: 'btn primary lg', type: 'button', text: 'Allow' });
  const always = h('button', { class: 'btn ghost block', type: 'button', text: 'Always allow in this session' });
  deny.addEventListener('click', () => decide(false, deny));
  allow.addEventListener('click', () => decide(true, allow));
  always.addEventListener('click', () => decide(true, always, true));
  return h('section', { class: 'approval' },
    h('div', { class: 'grip', 'aria-hidden': 'true' }),
    h('div', { class: 'approval-top' }, h('span', { class: 'eyebrow warn', text: total > 1 ? `Approval needed · 1 of ${total}` : 'Approval needed' }), timer),
    h('h2', { class: 'approval-title' }, 'Allow ', h('span', { class: 'mono', text: call.Name }), '?'),
    a.path ? h('span', { class: 'mono small muted', text: a.path }) : null,
    h('div', { class: 'bar' }, bar),
    body,
    h('div', { class: 'two' }, deny, allow),
    always,
    h('p', { class: 'small muted center', text: 'Nothing runs until you allow it. Waiting out the timer denies. “Always” stops asking for the rest of this session; you can turn it off from the run header.' }));
}

// ---------- artifacts

function download(blob, name) {
  const url = URL.createObjectURL(blob);
  const a = h('a', { href: url, download: name });
  document.body.appendChild(a);
  a.click();
  a.remove();
  setTimeout(() => URL.revokeObjectURL(url), 10000);
}

async function downloadPath(path) {
  try { download(await api.fileBlob(path), path.split('/').pop()); } catch (e) { toast(e.message); }
}

function filesView(runId, selected, tab) {
  const ctrl = { alive: true };
  onTeardown(() => { ctrl.alive = false; });
  const listEl = h('div', { class: 'file-list' });
  const detail = h('div', { class: 'file-detail' });
  const tabs = segmented([['files', 'Changed files'], ['previews', 'Previews']], tab, (t) => {
    location.hash = `#/run/${encodeURIComponent(runId)}/files?tab=${t}${selected ? '&path=' + encodeURIComponent(selected) : ''}`;
  });
  const titleEl = h('span', { class: 'run-sub', text: '' });
  const main = h('div', { class: 'page files' },
    h('div', { class: 'run-head' },
      h('a', { class: 'icon-btn', href: `#/run/${encodeURIComponent(runId)}`, 'aria-label': 'Back to the run' }, icon('back', 22)),
      h('div', { class: 'run-titles' }, h('h1', { class: 'run-h1', text: 'Artifacts' }), titleEl)),
    h('div', { class: 'pad' }, tabs),
    h('div', { class: 'files-body' }, listEl, detail));
  mount(shell(main, { active: 'runs', runId }));
  api.run(runId).then((r) => { titleEl.textContent = r.prompt; }).catch(() => {});

  const showDiff = async (f) => {
    put(clear(detail), h('p', { class: 'muted small', text: 'Loading…' }));
    try {
      const d = await api.diff(runId, f.path);
      if (!ctrl.alive) return;
      const actions = h('div', { class: 'row gap' },
        h('button', { class: 'btn ghost small', type: 'button', onclick: () => downloadPath(f.path) }, icon('download', 14), 'Download'),
        f.kind !== 'text' ? h('a', { class: 'btn small', href: `#/run/${encodeURIComponent(runId)}/preview?path=${encodeURIComponent(f.path)}` }, 'Preview') : null);
      put(clear(detail), 
        h('div', { class: 'detail-head' }, h('span', { class: 'mono strong ellipsis', text: f.path }), actions),
        d.binary ? h('p', { class: 'empty', text: 'Binary file: download it to view.' })
          : !d.exists ? h('p', { class: 'empty', text: 'This file was deleted after the run wrote it.' })
            : renderDiff(d.before, d.after),
        d.truncated ? h('p', { class: 'small muted', text: 'Only the first 1 MiB of each version is compared.' }) : null);
    } catch (e) {
      put(clear(detail), h('p', { class: 'error', text: e.message }));
    }
  };

  api.files(runId).then(({ files }) => {
    if (!ctrl.alive) return;
    if (!files.length) {
      put(listEl, h('p', { class: 'empty', text: 'This run has not written any files.' }));
      return;
    }
    if (tab === 'previews') {
      const prev = files.filter((f) => f.kind !== 'text');
      listEl.classList.add('grid');
      put(listEl, prev.length ? prev.map((f) => h('a', { class: 'preview-card', href: `#/run/${encodeURIComponent(runId)}/preview?path=${encodeURIComponent(f.path)}` },
        h('span', { class: 'kind ' + f.kind, text: f.kind === 'markdown' ? 'MD' : f.kind.toUpperCase() }),
        h('span', { class: 'mono ellipsis', text: f.path }))) : h('p', { class: 'empty', text: 'No HTML, Markdown, SVG or image files in this run.' }));
      detail.hidden = true;
      return;
    }
    const pick = (f) => {
      for (const b of listEl.querySelectorAll('.file-row')) b.classList.toggle('current', b.dataset.path === f.path);
      history.replaceState(null, '', `#/run/${encodeURIComponent(runId)}/files?path=${encodeURIComponent(f.path)}`);
      showDiff(f);
    };
    for (const f of files) {
      const stat = h('span', { class: 'mono small muted' });
      put(listEl, h('button', { class: 'file-row', type: 'button', dataset: { path: f.path }, onclick: () => pick(f) },
        h('span', { class: 'mono kind-letter ' + (f.created ? 'add' : 'mod'), text: f.created ? 'A' : 'M', 'aria-label': f.created ? 'added' : 'modified' }),
        h('span', { class: 'mono ellipsis grow', text: f.path }), stat));
      api.diff(runId, f.path).then((d) => {
        if (d.binary) { stat.textContent = 'binary'; return; }
        const s = diffStats(d.before, d.after);
        stat.textContent = `+${s.add} −${s.del}`;
      }).catch(() => {});
    }
    pick(files.find((f) => f.path === selected) || files[0]);
  }).catch((e) => put(listEl, h('p', { class: 'error', text: e.status === 404 ? 'This run is no longer kept on the server.' : e.message })));
}

function previewView(runId, path) {
  if (!path) { location.hash = `#/run/${encodeURIComponent(runId)}/files`; return; }
  const kind = (/\.(html?)$/i.test(path) && 'html') || (/\.(md|markdown)$/i.test(path) && 'markdown') || (/\.svg$/i.test(path) && 'svg') || (/\.(png|jpe?g|gif|webp|avif|ico)$/i.test(path) && 'image') || 'text';
  const stage = h('div', { class: 'stage' });
  const urls = [];
  onTeardown(() => urls.forEach((u) => URL.revokeObjectURL(u)));
  let mode = kind === 'text' ? 'code' : 'preview';
  let liveURL = null;
  const openBtn = h('button', { class: 'btn small', type: 'button', hidden: kind !== 'html', onclick: async () => {
    // Fresh ticket: opened in a new tab, it is still sandboxed by its CSP.
    try { const { url } = await api.preview(path); window.open(url, '_blank', 'noopener,noreferrer'); } catch (e) { toast(e.message); }
  } }, icon('external', 14), 'Full screen');

  const render = async () => {
    clear(stage);
    try {
      if (mode === 'code') {
        const text = await api.fileText(path);
        put(stage, h('pre', { class: 'code-view', text: text ?? '(file not found)' }));
        return;
      }
      if (kind === 'html') {
        if (!liveURL) liveURL = (await api.preview(path)).url;
        put(stage, h('iframe', {
          class: 'preview-frame', src: liveURL, title: `Preview of ${path}`,
          sandbox: 'allow-scripts allow-forms allow-modals allow-popups', referrerpolicy: 'no-referrer', loading: 'lazy',
        }));
      } else if (kind === 'markdown') {
        put(stage, h('div', { class: 'md-page' }, renderMarkdown(await api.fileText(path))));
      } else {
        const blob = await api.fileBlob(path, kind === 'svg' ? 'image/svg+xml' : undefined);
        const u = URL.createObjectURL(blob);
        urls.push(u);
        put(stage, h('div', { class: 'img-stage' }, h('img', { src: u, alt: path })));
      }
    } catch (e) {
      put(stage, h('p', { class: 'error', text: e.message }));
    }
  };
  const modes = kind === 'text' ? null : segmented([['preview', 'Preview'], ['code', 'Code']], mode, (m) => { mode = m; render(); });
  const main = h('div', { class: 'page preview' },
    h('div', { class: 'run-head' },
      h('a', { class: 'icon-btn', href: `#/run/${encodeURIComponent(runId)}/files?tab=previews`, 'aria-label': 'Back to artifacts' }, icon('back', 22)),
      h('span', { class: 'mono strong ellipsis grow', text: path }),
      modes),
    stage,
    h('div', { class: 'preview-foot' },
      h('span', { class: 'small muted row gap' }, icon('lock', 14), kind === 'html' ? 'Sandboxed · scripts on · network off' : 'Rendered locally as text and images only'),
      h('div', { class: 'row gap' },
        h('button', { class: 'btn ghost small', type: 'button', onclick: () => downloadPath(path) }, icon('download', 14), 'Download'),
        openBtn)));
  mount(shell(main, { active: 'runs', runId }));
  render();
}

function segmented(items, current, onPick) {
  const wrap = h('div', { class: 'segmented', role: 'tablist' });
  for (const [key, label] of items) {
    const b = h('button', { type: 'button', role: 'tab', class: key === current ? 'on' : '', 'aria-selected': String(key === current), text: label, onclick: () => {
      for (const x of wrap.children) { x.classList.remove('on'); x.setAttribute('aria-selected', 'false'); }
      b.classList.add('on'); b.setAttribute('aria-selected', 'true');
      onPick(key);
    } });
    put(wrap, b);
  }
  return wrap;
}

// ---------- sessions & history

function sessionsView(tab) {
  const search = h('input', { class: 'input', type: 'search', placeholder: tab === 'sessions' ? 'Search session titles' : 'Search your prompts', 'aria-label': 'Search' });
  const list = h('div', { class: 'stack' });
  let items = [];
  const draw = () => {
    clear(list);
    const q = search.value.trim().toLowerCase();
    const shown = items.filter((x) => !q || (x.title || x.prompt || '').toLowerCase().includes(q));
    if (!shown.length) { put(list, h('p', { class: 'empty', text: items.length ? 'No matches.' : 'Nothing saved yet.' })); return; }
    if (tab === 'sessions') {
      put(list, shown.map((s) => h('div', { class: 'card' },
        h('span', { class: 'run-title', text: s.title }),
        h('span', { class: 'mono small muted', text: `${ago(s.updated)} · ${s.turns} turn${s.turns === 1 ? '' : 's'} · ${s.model}` }),
        s.same_workdir ? null : h('span', { class: 'small warn-text', text: `Saved in ${s.workdir}. Resuming runs it in this server's workspace.` }),
        h('div', { class: 'row gap' },
          h('a', { class: 'btn grow', href: `#/?session=${encodeURIComponent(s.id)}`, text: 'Resume' }),
          h('a', { class: 'btn ghost', href: `#/session/${encodeURIComponent(s.id)}`, text: 'Transcript' })))));
    } else {
      put(list, h('div', { class: 'card list' }, shown.map((e, i) => h('button', { class: 'history-row', type: 'button', onclick: () => {
        sessionStorage.setItem('kodingin.draft', e.prompt);
        location.hash = '#/';
      } }, h('span', { class: 'mono small muted num', text: String(i + 1) }),
      h('span', { class: 'grow' }, h('span', { class: 'clamp', text: e.prompt }),
        h('span', { class: 'small muted', text: `${ago(e.time)}${e.workdir && e.workdir !== info.workdir ? ' · ' + e.workdir.split('/').pop() : ''}` }))))));
    }
  };
  search.addEventListener('input', draw);
  const main = h('div', { class: 'page' },
    h('div', { class: 'page-head' }, h('a', { class: 'icon-btn only-narrow', href: '#/', 'aria-label': 'Back to runs' }, icon('back', 22)), h('h1', { text: 'Sessions' })),
    h('div', { class: 'pad stack' },
      segmented([['sessions', 'Saved sessions'], ['history', 'Prompt history']], tab, (t) => { location.hash = '#/' + t; }),
      h('div', { class: 'search' }, icon('search', 18), search),
      tab === 'history' ? h('p', { class: 'small muted', text: 'Prompts you sent, newest first. Tap one to use it again.' }) : null,
      list));
  mount(shell(main, { active: 'sessions' }));
  (tab === 'sessions' ? api.sessions().then((d) => d.sessions) : api.history().then((d) => d.entries))
    .then((x) => { items = x; draw(); })
    .catch((e) => put(list, h('p', { class: 'error', text: e.message })));
}

function transcriptView(id) {
  const log = h('div', { class: 'transcript' });
  const titleEl = h('h1', { class: 'run-h1', text: 'Transcript' });
  const main = h('div', { class: 'page run' },
    h('div', { class: 'run-head' },
      h('a', { class: 'icon-btn', href: '#/sessions', 'aria-label': 'Back to sessions' }, icon('back', 22)),
      h('div', { class: 'run-titles' }, titleEl, h('span', { class: 'run-sub', text: 'Read-only' })),
      h('a', { class: 'btn small', href: `#/?session=${encodeURIComponent(id)}`, text: 'Resume' })),
    h('div', { class: 'run-body' }, log));
  mount(shell(main, { active: 'sessions' }));
  api.session(id).then(({ session, messages, truncated }) => {
    titleEl.textContent = session.title;
    if (truncated) put(log, h('p', { class: 'small muted center', text: 'Older messages are left out: the transcript is over 1 MiB.' }));
    const outputs = new Map(messages.filter((m) => m.role === 'tool').map((m) => [m.tool_call_id, m.content]));
    for (const m of messages) {
      if (m.role === 'user') put(log, h('div', { class: 'msg user', text: m.content }));
      else if (m.role === 'assistant') {
        if (m.content) put(log, h('div', { class: 'msg assistant' }, renderMarkdown(m.content)));
        for (const c of m.tool_calls || []) {
          const out = h('pre', { class: 'tool-out', hidden: true, text: outputs.get(c.ID) ?? '' });
          const head = h('button', { class: 'tool-head', type: 'button', onclick: () => { out.hidden = !out.hidden; } },
            h('span', { class: 'tool-state ok' }), h('span', { class: 'tool-name', text: c.Name }), h('span', { class: 'tool-arg', text: toolSummary(c) }));
          put(log, h('div', { class: 'tool' }, head, out));
        }
      }
    }
  }).catch((e) => put(log, h('p', { class: 'error', text: e.message })));
}

// ---------- usage

function usageView(tab) {
  const body = h('div', { class: 'stack' });
  const main = h('div', { class: 'page' },
    h('div', { class: 'page-head' }, h('a', { class: 'icon-btn only-narrow', href: '#/', 'aria-label': 'Back to runs' }, icon('back', 22)), h('h1', { text: 'Usage' })),
    h('div', { class: 'pad stack' }, segmented([['usage', 'Tokens'], ['credit', 'Helipod credit']], tab, (t) => { location.hash = '#/' + t; }), body));
  mount(shell(main, { active: 'usage' }));
  if (tab === 'usage') {
    api.usage().then((u) => {
      const labels = { today: 'Today', '7d': '7 days', '30d': '30 days' };
      put(body, h('div', { class: 'tiles' }, u.periods.map((p) => h('div', { class: 'tile' },
        h('span', { class: 'small muted', text: labels[p.period] }),
        h('span', { class: 'mono big', text: compact(p.prompt_tokens + p.completion_tokens) }),
        h('span', { class: 'small muted', text: `${p.calls} calls` })))));
      const max = Math.max(1, ...u.daily.map((d) => d.tokens));
      const chart = h('div', { class: 'bars', role: 'img', 'aria-label': 'Tokens per day for the last 7 days: ' + u.daily.map((d) => `${d.date} ${d.tokens}`).join(', ') });
      u.daily.forEach((d, i) => {
        const bar = h('div', { class: 'bar-col' + (i === u.daily.length - 1 ? ' today' : '') });
        bar.style.height = Math.max(2, (d.tokens / max) * 100) + '%';
        const day = i === u.daily.length - 1 ? 'Today' : new Date(d.date + 'T12:00:00').toLocaleDateString(undefined, { weekday: 'short' });
        put(chart, h('div', { class: 'bar-cell', title: `${d.date}: ${d.tokens} tokens` }, h('span', { class: 'bar-val mono', text: d.tokens ? compact(d.tokens) : '' }), bar, h('span', { class: 'small muted', text: day })));
      });
      put(body, h('section', { class: 'card' }, h('h2', { class: 'card-title', text: 'Last 7 days' }), chart));
      put(body, h('section', { class: 'card' }, h('h2', { class: 'card-title', text: 'By model, last 30 days' }),
        h('div', { class: 'table-wrap' }, h('table', { class: 'num-table' },
          h('thead', null, h('tr', null, ['Model', 'Input', 'Cached', 'Output'].map((x) => h('th', { scope: 'col', text: x })))),
          h('tbody', null, u.by_model_30d.length ? u.by_model_30d.map((m) => h('tr', null,
            h('td', { class: 'mono', text: m.model }), h('td', { text: compact(m.prompt_tokens) }), h('td', { text: compact(m.cached_tokens) }), h('td', { text: compact(m.completion_tokens) })))
            : h('tr', null, h('td', { colspan: 4, class: 'muted', text: 'No model calls in the last 30 days.' })))))));
      put(body, h('p', { class: 'small muted', text: "kodingin's own counts from usage.jsonl on the server: the local CLI and runs started here." }));
    }).catch((e) => put(body, h('p', { class: 'error', text: e.message })));
  } else {
    api.credit().then((c) => {
      const money = (v) => new Intl.NumberFormat(undefined, { style: 'currency', currency: c.currency || 'IDR', maximumFractionDigits: 0 }).format(v || 0);
      if (c.balance) {
        put(body, h('section', { class: 'card hero' },
          h('span', { class: 'small muted', text: 'Available' }),
          h('span', { class: 'mono huge', text: money(c.balance.available) }),
          h('div', { class: 'tiles three' },
            [['Free credit', c.balance.free_credit], ['Held', c.balance.held], ['Wallet', c.balance.wallet]].map(([l, v]) => h('div', null, h('span', { class: 'small muted block', text: l }), h('span', { class: 'mono', text: money(v) }))))));
      } else {
        put(body, h('p', { class: 'note-text', text: c.balance_note || 'The balance is not readable with this key.' }));
      }
      put(body, h('section', { class: 'card' },
        h('div', { class: 'section-head' }, h('h2', { class: 'card-title', text: 'This month' }), h('span', { class: 'mono', text: money(c.month_charge) })),
        (c.month_models || []).map((m) => h('div', { class: 'kv' }, h('span', { class: 'mono', text: m.Model }), h('span', { class: 'muted small', text: `${m.Requests} req` }), h('span', { class: 'mono', text: money(m.Charge) }))),
        c.month_saved ? h('span', { class: 'small ok-text', text: `Cache saved ${money(c.month_saved)} this month` }) : null));
      put(body, h('p', { class: 'small muted', text: 'Read from the Helipod Management API with the key stored on the server. This page never sees that key.' }));
    }).catch((e) => put(body, h('div', { class: 'note' }, icon('lock', 18), h('p', { text: e.status === 404 ? 'Credit is not set up on the server. Run /usage-credit login in kodingin on that machine, then restart kodingin-serve.' : e.message }))));
  }
}

