import * as vscode from 'vscode';
import { probeCLI, readSettings, runCLI, workspaceRoot } from './cli';
import { editorContext, withContext, type PromptContext } from './context';
import { renderMarkdown } from './markdown';

type Role = 'user' | 'agent' | 'status' | 'error' | 'report';
/** An entry carries pre-rendered HTML for agent answers; other roles stay verbatim. */
type Entry = { role: Role; text: string; html?: string };
type WebviewMessage =
  | { type: 'ask'; prompt: string; includeContext: boolean }
  | { type: 'cancel' }
  | { type: 'clear' }
  | { type: 'checkCLI' }
  | { type: 'openReport' }
  | { type: 'ready' };

export class ChatViewProvider implements vscode.WebviewViewProvider, vscode.Disposable {
  static readonly viewId = 'kodingin.chatView';

  private view?: vscode.WebviewView;
  private source?: vscode.CancellationTokenSource;
  private transcript: Entry[] = [];
  private lastReport?: string;
  private readonly disposables: vscode.Disposable[] = [];
  private viewDisposables: vscode.Disposable[] = [];
  private busy = false;

  constructor(private readonly extensionUri: vscode.Uri) {}

  resolveWebviewView(
    webviewView: vscode.WebviewView,
    _context: vscode.WebviewViewResolveContext,
    _token: vscode.CancellationToken,
  ): void {
    this.view = webviewView;
    webviewView.webview.options = {
      enableScripts: true,
      localResourceRoots: [vscode.Uri.joinPath(this.extensionUri, 'media')],
    };
    webviewView.webview.html = this.html(webviewView.webview);
    webviewView.webview.onDidReceiveMessage(
      (message: WebviewMessage) => void this.onMessage(message),
      undefined,
      this.disposables,
    );
    webviewView.onDidDispose(() => {
      this.view = undefined;
      for (const d of this.viewDisposables) {
        d.dispose();
      }
      this.viewDisposables = [];
    });
  }

  dispose(): void {
    this.source?.cancel();
    for (const d of [...this.disposables, ...this.viewDisposables]) {
      d.dispose();
    }
  }

  /** Runs a prompt from a command (context menu, palette, or chat handoff). */
  async ask(prompt: string, context?: PromptContext): Promise<void> {
    if (this.busy) {
      void vscode.window.showWarningMessage('kodingin is already running a prompt. Cancel it first.');
      return;
    }
    await this.execute(prompt, context, true);
  }

  /** Cancels the active run. execute() owns finalization, so this only signals. */
  cancel(): void {
    if (!this.source) {
      return;
    }
    this.source.cancel();
    this.post({ type: 'cancelling' });
  }

  clear(): void {
    this.transcript = [];
    this.lastReport = undefined;
    this.post({ type: 'reset' });
  }

  private async onMessage(message: WebviewMessage): Promise<void> {
    switch (message.type) {
      case 'ready':
        this.post({ type: 'init', transcript: this.transcript, busy: this.busy, harness: readSettings().harness });
        break;
      case 'ask':
        await this.execute(
          message.prompt,
          message.includeContext ? editorContext(true) : undefined,
          true,
        );
        break;
      case 'cancel':
        this.cancel();
        break;
      case 'clear':
        this.clear();
        break;
      case 'checkCLI':
        await this.checkCLI();
        break;
      case 'openReport':
        await this.openReport();
        break;
    }
  }

  private async execute(prompt: string, context: PromptContext | undefined, autoResumeSession: boolean): Promise<void> {
    const text = prompt.trim();
    if (text === '') {
      return;
    }
    if (this.busy) {
      void vscode.window.showWarningMessage('kodingin is already running a prompt.');
      return;
    }
    const cwd = workspaceRoot();
    if (!cwd) {
      void vscode.window.showErrorMessage('kodingin needs an open folder or file. Open the Go project first.');
      return;
    }
    const settings = readSettings();
    this.busy = true;
    this.add('user', text, context?.label);
    this.post({ type: 'start', harness: settings.harness });

    const source = new vscode.CancellationTokenSource();
    this.source = source;
    let streamed = '';
    const result = await runCLI(
      { prompt: withContext(text, context), cwd, settings },
      (stream, chunk) => {
        if (stream !== 'stdout') {
          return;
        }
        streamed += chunk;
        // Keep an unterminated fence as plain code until its closing fence
        // arrives. Rendering here keeps the webview script self-contained.
        this.post({ type: 'stream', html: renderMarkdown(streamed, true) });
      },
      source.token,
    );
    this.source?.dispose();
    this.source = undefined;
    this.busy = false;

    if (result.cancelled) {
      this.add('status', 'Run cancelled.');
      this.post({ type: 'done', ok: false });
      return;
    }
    if (result.timedOut) {
      this.add('error', `Timed out after ${settings.timeoutSeconds}s.`);
      this.post({ type: 'done', ok: false });
      return;
    }
    // The CLI prints a harness JSON trace even when the harness itself fails
    // (exit 1), so capture it before deciding whether the run succeeded.
    if (settings.harness) {
      const report = this.harnessReport(streamed);
      if (report) {
        this.lastReport = report;
        this.add('report', this.harnessSummary(report));
      }
    } else {
      this.add('agent', this.cleanOutput(streamed));
    }

    if (result.exitCode !== 0 || !this.cliSucceeded(result.stderr)) {
      // Harness stdout is a JSON trace, not an error message; prefer stderr.
      const detail = result.stderr.trim() || (settings.harness ? '' : result.stdout.trim()) || `exit ${result.exitCode ?? 'unknown'}`;
      this.add('error', detail || 'The CLI exited without a result.');
      this.post({ type: 'done', ok: false });
      return;
    }
    if (result.stderr.trim() !== '') {
      this.add('status', result.stderr.trim());
    }
    if (autoResumeSession) {
      await this.runGoCheck(cwd);
    }
    this.post({ type: 'done', ok: true });
  }

  /** --version works without an API key; other CLI failures are surfaced verbatim. */
  cliSucceeded(stderr: string): boolean {
    // The CLI prefixes fatal errors with "kodingin:". Other stderr lines are
    // informational (go_check output, warnings), so they do not fail the run.
    return !/^kodingin:\s/m.test(stderr);
  }

  cleanOutput(stdout: string): string {
    // One-shot mode writes tool previews and the assistant text to stdout.
    // Fenced diff blocks carry -/+ lines: collapse blank lines only outside
    // fences so the comparison stays intact.
    const parts = stdout.split(/(```[\s\S]*?```|~~~[\s\S]*?~~~)/g);
    return parts
      .map((part, i) => (i % 2 === 1 ? part : part.replace(/\n{3,}/g, '\n\n')))
      .join('')
      .trim();
  }

  /** Returns the JSON trace from harness stdout, or undefined if there is none. */
  harnessReport(stdout: string): string | undefined {
    const text = stdout.trim();
    if (text === '' || !text.startsWith('{')) {
      return undefined;
    }
    try {
      JSON.parse(text);
      return text;
    } catch {
      return undefined;
    }
  }

  harnessSummary(json: string): string {
    try {
      const report = JSON.parse(json) as {
        success?: boolean;
        duration_ms?: number;
        tool_calls?: unknown[];
        error?: string;
      };
      const calls = report.tool_calls?.length ?? 0;
      const seconds = ((report.duration_ms ?? 0) / 1000).toFixed(1);
      return `Harness ${report.success ? 'succeeded' : 'failed'} in ${seconds}s · ${calls} tool calls${report.error ? ` · ${report.error}` : ''}.\nUse "kodingin: Open Last Harness Report" to inspect the JSON trace.`;
    } catch {
      return 'Harness finished, but the output was not valid JSON.';
    }
  }

  private async runGoCheck(cwd: string): Promise<void> {
    const enabled = vscode.workspace.getConfiguration('kodingin').get<boolean>('runGoCheck', true);
    if (!enabled) {
      return;
    }
    try {
      // A ShellExecution is a shell command; it is unrelated to the task
      // definition registered in package.json (which is for tasks.json users).
      const task = new vscode.Task(
        { type: 'shell' },
        vscode.TaskScope.Workspace,
        'go check',
        'kodingin',
        new vscode.ShellExecution('gofmt -l -w . && go vet ./... && go build ./...', { cwd }),
        ['$go'],
      );
      const execution = await vscode.tasks.executeTask(task);
      this.post({ type: 'taskStarted' });
      const listener = vscode.tasks.onDidEndTaskProcess((event) => {
        if (event.execution !== execution) {
          return;
        }
        listener.dispose();
        this.add('status', event.exitCode === 0 ? 'go check passed.' : `go check failed (exit ${event.exitCode}).`);
      });
      this.viewDisposables.push(listener);
    } catch (err) {
      this.add('status', `go check not started: ${String(err)}`);
    }
  }

  async checkCLI(): Promise<void> {
    const settings = readSettings();
    const result = await probeCLI(settings.cliPath);
    if (result.ok) {
      this.add('status', `CLI ready: ${result.output}`);
      void vscode.window.showInformationMessage(`kodingin: ${result.output}`);
    } else {
      this.add('error', `CLI check failed: ${result.output}`);
      void vscode.window.showErrorMessage(
        `kodingin CLI not found at "${settings.cliPath}". Build it with 'go install github.com/thisham/kodingin/cmd/kodingin@v0.9.0' or set kodingin.cliPath.`,
      );
    }
  }

  async openReport(): Promise<void> {
    if (!this.lastReport) {
      void vscode.window.showInformationMessage('No harness report yet. Enable kodingin.harness and run a prompt.');
      return;
    }
    const doc = await vscode.workspace.openTextDocument({ content: this.lastReport, language: 'json' });
    await vscode.window.showTextDocument(doc, { preview: true });
  }

  private add(role: Role, text: string, label?: string): void {
    const body = label ? `${label}\n${text}` : text;
    const entry: Entry = { role, text: body };
    if (role === 'agent') {
      entry.html = renderMarkdown(body);
    }
    this.transcript.push(entry);
    this.post({ type: 'entry', entry });
  }

  private post(message: unknown): void {
    void this.view?.webview.postMessage(message);
  }

  /** Exposed for tests so the generated webview can be checked without a host. */
  webviewHTML(): string {
    return this.html({ cspSource: 'vscode-resource:' } as vscode.Webview);
  }

  private html(webview: vscode.Webview): string {
    const nonce = Array.from({ length: 32 }, () => 'abcdefghijklmnopqrstuvwxyz0123456789'[Math.floor(Math.random() * 36)]).join('');
    const csp = `default-src 'none'; style-src ${webview.cspSource} 'unsafe-inline'; script-src 'nonce-${nonce}';`;
    return `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="UTF-8" />
<meta name="viewport" content="width=device-width, initial-scale=1.0" />
<meta http-equiv="Content-Security-Policy" content="${csp}" />
<title>kodingin</title>
<style>
  :root { font-family: var(--vscode-font-family); font-size: var(--vscode-font-size); color: var(--vscode-foreground); }
  body { margin: 0; display: flex; flex-direction: column; height: 100vh; }
  #log { flex: 1; overflow-y: auto; padding: 8px 10px; }
  .entry { margin: 0 0 10px; word-break: break-word; line-height: 1.45; }
  .entry .who { display: block; font-size: 0.85em; opacity: 0.7; margin-bottom: 2px; }
  .entry .body { display: block; }
  .entry .body > :first-child { margin-top: 0; }
  .entry .body > :last-child { margin-bottom: 0; }
  .entry .body p { margin: 0 0 8px; white-space: pre-wrap; }
  .entry .body h1, .entry .body h2, .entry .body h3,
  .entry .body h4, .entry .body h5, .entry .body h6 { margin: 8px 0 4px; font-size: 1.05em; }
  .entry .body ul, .entry .body ol { margin: 4px 0 8px; padding-left: 20px; }
  .entry .body li { margin: 2px 0; }
  .entry .body blockquote { margin: 6px 0; padding-left: 8px; border-left: 2px solid var(--vscode-panel-border); opacity: 0.85; }
  .entry .body hr { border: 0; border-top: 1px solid var(--vscode-panel-border); margin: 8px 0; }
  .entry .body code { font-family: var(--vscode-editor-font-family); background: var(--vscode-textCodeBlock-background); padding: 1px 3px; border-radius: 2px; }
  .entry .body .md-link { color: var(--vscode-textLink-foreground); }
  .entry .body .md-url { opacity: 0.65; }
  .entry .body .md-row { white-space: nowrap; overflow-x: auto; }
  .entry .body .md-sep { opacity: 0.45; padding: 0 6px; }
  .entry .body .code { margin: 6px 0; border: 1px solid var(--vscode-panel-border); border-radius: 3px; overflow: hidden; }
  .entry .body .code-label { display: block; font-size: 0.8em; opacity: 0.65; padding: 2px 6px; }
  .entry .body pre { margin: 0; padding: 6px; overflow-x: auto; }
  .entry .body pre code { background: none; padding: 0; }
  .entry .body .diff { margin: 6px 0; font-family: var(--vscode-editor-font-family); font-size: 0.92em; border: 1px solid var(--vscode-panel-border); border-radius: 3px; overflow-x: auto; }
  .entry .body .diff-line { display: flex; white-space: pre; min-height: 1.3em; }
  .entry .body .diff-line .sign { flex: 0 0 1.4em; text-align: center; opacity: 0.8; user-select: none; }
  .entry .body .diff-line .body { flex: 1; }
  .entry .body .diff-line.del, .entry .body .diff-line.del .sign { background: var(--vscode-diffEditor-removedTextBackground, rgba(255, 0, 0, 0.25)); }
  .entry .body .diff-line.ins, .entry .body .diff-line.ins .sign { background: var(--vscode-diffEditor-insertedTextBackground, rgba(0, 255, 0, 0.2)); }
  .entry .body .diff-line.del .del { background: rgba(255, 60, 60, 0.55); }
  .entry .body .diff-line.ins .ins { background: rgba(40, 200, 80, 0.5); }
  .entry .body .diff-line .same { background: transparent; }
  .entry .body .diff-line.meta { opacity: 0.8; color: var(--vscode-descriptionForeground); }
  .entry .body .diff-line.context { opacity: 0.7; }
  .user { border-left: 3px solid var(--vscode-charts-blue); padding-left: 8px; }
  .agent { border-left: 3px solid var(--vscode-charts-green); padding-left: 8px; }
  .status, .report { border-left: 3px solid var(--vscode-charts-yellow); padding-left: 8px; opacity: 0.9; }
  .error { border-left: 3px solid var(--vscode-charts-red); padding-left: 8px; }
  .stream { border-bottom: 1px dashed var(--vscode-panel-border); padding-bottom: 6px; }
  .entry .body .code.open { opacity: 0.8; }
  #foot { border-top: 1px solid var(--vscode-panel-border); padding: 8px 10px; }
  #prompt { width: 100%; box-sizing: border-box; resize: vertical; min-height: 54px; max-height: 180px;
    background: var(--vscode-input-background); color: var(--vscode-input-foreground);
    border: 1px solid var(--vscode-input-border); padding: 6px; font-family: inherit; }
  #row { display: flex; gap: 6px; align-items: center; margin-top: 6px; flex-wrap: wrap; }
  button { background: var(--vscode-button-background); color: var(--vscode-button-foreground);
    border: 0; padding: 4px 10px; cursor: pointer; }
  button.sec { background: var(--vscode-button-secondaryBackground); color: var(--vscode-button-secondaryForeground); }
  button:disabled { opacity: 0.5; cursor: default; }
  label { opacity: 0.85; font-size: 0.9em; display: flex; align-items: center; gap: 4px; }
  .hint { opacity: 0.65; font-size: 0.85em; margin-left: auto; }
</style>
</head>
<body>
<div id="log" aria-live="polite"></div>
<div id="foot">
  <textarea id="prompt" placeholder="Ask kodingin about this Go project…" rows="3"></textarea>
  <div id="row">
    <button id="send">Send</button>
    <button id="cancel" class="sec" disabled>Cancel</button>
    <button id="clear" class="sec">Clear</button>
    <label><input type="checkbox" id="context" checked /> include editor context</label>
    <span class="hint" id="hint">Enter sends · Shift+Enter newline</span>
  </div>
</div>
<script nonce="${nonce}">
  const api = acquireVsCodeApi();
  const log = document.getElementById('log');
  const prompt = document.getElementById('prompt');
  const send = document.getElementById('send');
  const cancel = document.getElementById('cancel');
  const clear = document.getElementById('clear');
  const contextBox = document.getElementById('context');
  const hint = document.getElementById('hint');
  let streamEl = null;

  function escapeHtml(s) {
    return s.replace(/[&<>"']/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
  }
  function append(entry) {
    const div = document.createElement('div');
    div.className = 'entry ' + entry.role;
    const names = { user: 'You', agent: 'kodingin', status: 'Note', error: 'Error', report: 'Harness' };
    // Agent answers carry safe HTML from the extension host; other roles stay verbatim.
    const body = entry.html !== undefined ? entry.html : escapeHtml(String(entry.text));
    div.innerHTML = '<span class="who">' + (names[entry.role] || entry.role) + '</span><span class="body">' + body + '</span>';
    log.appendChild(div);
    log.scrollTop = log.scrollHeight;
  }
  function setBusy(busy) {
    send.disabled = busy;
    cancel.disabled = !busy;
    prompt.disabled = busy;
    hint.textContent = busy ? 'working…' : (harness ? 'harness mode · Enter sends' : 'Enter sends · Shift+Enter newline');
  }
  let harness = false;

  window.addEventListener('message', event => {
    const m = event.data;
    if (m.type === 'init') {
      log.replaceChildren();
      m.transcript.forEach(append);
      harness = m.harness;
      setBusy(m.busy);
    } else if (m.type === 'reset') {
      log.replaceChildren();
      streamEl = null;
    } else if (m.type === 'start') {
      harness = m.harness;
      streamEl = document.createElement('div');
      streamEl.className = 'entry agent stream';
      log.appendChild(streamEl);
      setBusy(true);
    } else if (m.type === 'stream') {
      if (streamEl) {
        streamEl.innerHTML = m.html;
        log.scrollTop = log.scrollHeight;
      }
    } else if (m.type === 'taskStarted') {
      hint.textContent = 'working… · go check running';
    } else if (m.type === 'cancelling') {
      hint.textContent = 'cancelling…';
    } else if (m.type === 'entry') {
      if (streamEl) { streamEl.remove(); streamEl = null; }
      append(m.entry);
    } else if (m.type === 'done') {
      if (streamEl) { streamEl.remove(); streamEl = null; }
      append({ role: m.ok ? 'status' : 'error', text: m.ok ? 'Done.' : 'Stopped.' });
      setBusy(false);
      prompt.focus();
    }
  });

  function submit() {
    const text = prompt.value.trim();
    if (!text || send.disabled) return;
    api.postMessage({ type: 'ask', prompt: text, includeContext: contextBox.checked });
    prompt.value = '';
  }
  send.addEventListener('click', submit);
  cancel.addEventListener('click', () => api.postMessage({ type: 'cancel' }));
  clear.addEventListener('click', () => api.postMessage({ type: 'clear' }));
  prompt.addEventListener('keydown', e => {
    if (e.key === 'Enter' && !e.shiftKey) { e.preventDefault(); submit(); }
  });
  api.postMessage({ type: 'ready' });
</script>
</body>
</html>`;
  }
}
