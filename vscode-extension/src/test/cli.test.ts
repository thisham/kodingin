import * as assert from 'node:assert/strict';
import { buildArgs, runCLI, probeCLI, type CLISettings } from '../cli';

const base: CLISettings = {
  cliPath: 'kodingin',
  model: '',
  autoApprove: false,
  timeoutSeconds: 600,
  harness: false,
};

/** Table-driven argv checks: only real CLI flags are produced. */
export function testBuildArgs(): void {
  const cases: { name: string; settings: CLISettings; prompt: string; timeout?: number; want: string[] }[] = [
    { name: 'defaults', settings: base, prompt: 'fix tests', want: ['-C', '/w', '-p', 'fix tests'] },
    {
      name: 'model and auto-approve',
      settings: { ...base, model: 'hy4', autoApprove: true },
      prompt: 'add a test',
      want: ['-C', '/w', '-model', 'hy4', '-yes', '-p', 'add a test'],
    },
    {
      name: 'harness with timeout, no -yes',
      settings: { ...base, harness: true, autoApprove: true, timeoutSeconds: 45 },
      prompt: 'evaluate',
      want: ['-C', '/w', '-harness', '-timeout', '45s', '-p', 'evaluate'],
    },
    {
      name: 'timeout override',
      settings: { ...base, harness: true },
      prompt: 'x',
      timeout: 12,
      want: ['-C', '/w', '-harness', '-timeout', '12s', '-p', 'x'],
    },
    { name: 'multiline prompt stays one arg', settings: base, prompt: 'a\nb', want: ['-C', '/w', '-p', 'a\nb'] },
  ];
  for (const tt of cases) {
    const got = buildArgs({ prompt: tt.prompt, cwd: '/w', settings: tt.settings, timeoutSeconds: tt.timeout });
    assert.deepEqual(got, tt.want, tt.name);
  }
}
