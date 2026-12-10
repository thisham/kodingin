import * as assert from 'node:assert/strict';
import * as fs from 'node:fs';
import * as os from 'node:os';
import * as path from 'node:path';
import * as vscode from 'vscode';
import { ChatViewProvider } from '../chatView';

/** Pure helpers are exercised without a webview or VS Code host. */
function provider(): ChatViewProvider {
  return new ChatViewProvider({ fsPath: '/ext', path: '/ext' } as never);
}

export function testHarnessSummary(): void {
  const cases: { name: string; json: string; want: string[] }[] = [
    {
      name: 'success',
      json: '{"success":true,"duration_ms":1234,"tool_calls":[]}',
      want: ['Harness succeeded', '1.2s', '0 tool calls'],
    },
    {
      name: 'failure with calls',
      json: '{"success":false,"duration_ms":500,"tool_calls":[{"name":"go_test"}],"error":"max steps reached"}',
      want: ['Harness failed', '0.5s', '1 tool calls', 'max steps reached'],
    },
    { name: 'invalid json', json: 'not json', want: ['not valid JSON'] },
  ];
  for (const tt of cases) {
    const got = provider().harnessSummary(tt.json);
    for (const want of tt.want) {
      assert.ok(got.includes(want), `${tt.name}: missing ${want} in ${got}`);
    }
  }
}

export function testHarnessReport(): void {
  const cases: { name: string; stdout: string; want: string | undefined }[] = [
    { name: 'valid json', stdout: '{"success":false,"error":"max steps"}', want: '{"success":false,"error":"max steps"}' },
    { name: 'json with surrounding space', stdout: '\n  {"success":true}  \n', want: '{"success":true}' },
    { name: 'empty', stdout: '', want: undefined },
    { name: 'plain text', stdout: 'kodingin: no api key', want: undefined },
    { name: 'truncated json', stdout: '{"success":', want: undefined },
    { name: 'json plus prose', stdout: '{"success":true}\nwarning', want: undefined },
  ];
  for (const tt of cases) {
    assert.equal(provider().harnessReport(tt.stdout), tt.want, tt.name);
  }
}

export function testCleanOutput(): void {
  const cases: { name: string; input: string; want: string }[] = [
    { name: 'trim', input: '  hello  ', want: 'hello' },
    { name: 'collapse blank lines', input: 'a\n\n\n\nb', want: 'a\n\nb' },
    { name: 'empty', input: '\n\n', want: '' },
    { name: 'preserve diff fence', input: 'before\n\n```diff\n-old\n\n+new\n```\n\nafter', want: 'before\n\n```diff\n-old\n\n+new\n```\n\nafter' },
    { name: 'collapse outside fence', input: 'a\n\n\n\n```go\nx\n```\n\n\n\nb', want: 'a\n\n```go\nx\n```\n\nb' },
  ];
  for (const tt of cases) {
    assert.equal(provider().cleanOutput(tt.input), tt.want, tt.name);
  }
}

export function testCLISucceeded(): void {
  const cases: { name: string; stderr: string; want: boolean }[] = [
    { name: 'empty', stderr: '', want: true },
    { name: 'warning', stderr: 'note: usage history not saved\n', want: true },
    { name: 'fatal', stderr: 'kodingin: KODINGIN_API_KEY is not set\n', want: false },
    { name: 'go output', stderr: 'go: downloading x\n', want: true },
  ];
  for (const tt of cases) {
    assert.equal(provider().cliSucceeded(tt.stderr), tt.want, tt.name);
  }
}

/** The embedded webview HTML/CSS must contain the markdown and diff hooks. */
export function testMarkdownWebView(): void {
  const html = provider().webviewHTML();
  for (const want of [
    'entry.html',
    'm.type === \'stream\'',
    '.diff-line.del',
    'rgba(255, 60, 60',
    '.diff-line.ins',
    'rgba(40, 200, 80',
    'h1, .entry .body h2',
    'code.open',
  ]) {
    assert.ok(html.includes(want), `webview missing ${want}`);
  }
  // The renderer lives in the extension host, not in the nonce-protected
  // script. A call here would be a ReferenceError in VS Code (CSP blocks eval).
  const script = html.slice(html.indexOf('<script'), html.indexOf('</script>'));
  assert.ok(!script.includes('renderMarkdown('), 'webview must not call renderMarkdown');
}

/** Agent entries are pre-rendered in the host so the webview needs no module. */
export function testAgentEntryHTML(): void {
  const providerInstance = provider();
  const posted: unknown[] = [];
  // A bare object is enough: add() only uses postMessage through post().
  (providerInstance as unknown as { view?: unknown }).view = { webview: { postMessage: (m: unknown) => posted.push(m) } };
  const add = (providerInstance as unknown as { add: (role: string, text: string) => void }).add.bind(providerInstance);
  add('agent', '# Heading\n\nUse `go test`.');
  const entry = posted.find((m) => (m as { type?: string }).type === 'entry') as
    | { entry: { html?: string; text: string } }
    | undefined;
  assert.ok(entry, 'no entry posted');
  assert.ok(entry!.entry.html?.includes('<h1>Heading</h1>'), `missing rendered markdown: ${entry!.entry.html}`);
  assert.ok(entry!.entry.html?.includes('<code>go test</code>'), 'missing inline code');
}

/** An end-to-end run must post rendered stream HTML, not raw chunks. */
export async function testStreamRendersMarkdown(): Promise<void> {
  const cwd = fs.mkdtempSync(path.join(os.tmpdir(), 'kodingin-chat-'));
  const cli = path.join(cwd, 'fake-cli.sh');
  fs.writeFileSync(cli, '#!/bin/sh\nprintf "# Heading\\n\\nUse `go test`.\\n"\n', { mode: 0o700 });
  // The shim has no workspace folder and ignores config updates, so point both
  // at the fake CLI for the duration of the test.
  const workspace = vscode.workspace as unknown as {
    getConfiguration: (section: string) => unknown;
    workspaceFolders: unknown;
  };
  const originalGet = workspace.getConfiguration;
  const originalFolders = workspace.workspaceFolders;
  // The shim's token is an empty object; runCLI needs a disposable subscription.
  // Patch the shim module itself (the namespace import is a read-only wrapper).
  const shim = require('vscode') as { CancellationTokenSource: unknown };
  const originalSource = shim.CancellationTokenSource;
  shim.CancellationTokenSource = class {
    token = { onCancellationRequested: () => ({ dispose: () => {} }) };
    cancel(): void {}
    dispose(): void {}
  };
  const posted: { type: string; html?: string }[] = [];
  const instance = provider();
  (instance as unknown as { view: unknown }).view = {
    webview: { postMessage: (m: { type: string }) => void posted.push(m) },
  };
  try {
    workspace.workspaceFolders = [{ uri: { fsPath: cwd } }];
    workspace.getConfiguration = () => ({
      get: <T>(key: string, def: T): T => {
        if (key === 'cliPath') return cli as unknown as T;
        if (key === 'runGoCheck') return false as unknown as T;
        if (key === 'timeoutSeconds') return 5 as unknown as T;
        return def;
      },
      update: async () => undefined,
    });
    await instance.ask('check this', undefined);
    const streams = posted.filter((m) => m.type === 'stream');
    assert.ok(streams.length > 0, 'no stream messages posted');
    assert.ok(streams.some((m) => m.html?.includes('<h1>Heading</h1>')), `markdown not rendered: ${JSON.stringify(streams)}`);
  } finally {
    workspace.getConfiguration = originalGet;
    workspace.workspaceFolders = originalFolders;
    shim.CancellationTokenSource = originalSource;
    fs.rmSync(cwd, { recursive: true, force: true });
  }
}
