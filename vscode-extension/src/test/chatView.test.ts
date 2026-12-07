import * as assert from 'node:assert/strict';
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
