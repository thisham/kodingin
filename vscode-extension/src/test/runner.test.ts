import * as assert from 'node:assert/strict';
import * as fs from 'node:fs';
import * as os from 'node:os';
import * as path from 'node:path';
import { runCLI, probeCLI, type CLISettings } from '../cli';

/**
 * Integration test with a fake CLI shell script: verifies streaming, exit
 * codes, timeouts and cancellation without network or an API key.
 */
export async function testRunCLI(): Promise<void> {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'kodingin-vsix-'));
  const script = path.join(dir, 'fake-cli.sh');
  fs.writeFileSync(
    script,
    `#!/bin/sh
case "$1" in --version) echo "kodingin v0.6.0"; exit 0 ;; esac
prev=""
for arg in "$@"; do
  if [ "$prev" = "-p" ]; then prompt="$arg"; fi
  prev="$arg"
done
case "$prompt" in
  *fail*) echo "kodingin: something broke" >&2; exit 1 ;;
  *slow*) sleep 30 ;;
  *stream*) printf 'one\\ntwo\\n'; exit 0 ;;
esac
echo "ok"
`,
    { mode: 0o700 },
  );

  try {
    const probe = await probeCLI(script);
    assert.equal(probe.ok, true, 'probe');
    assert.match(probe.output, /kodingin v0\.6\.0/, 'probe output');

    const settings: CLISettings = {
      cliPath: script,
      model: '',
      autoApprove: false,
      timeoutSeconds: 20,
      harness: false,
    };
    const cases: {
      name: string;
      prompt: string;
      timeoutSeconds?: number;
      wantExit: number | null;
      wantStdout?: string;
      wantStderr?: string;
      wantTimedOut?: boolean;
    }[] = [
      { name: 'success', prompt: 'do it', wantExit: 0, wantStdout: 'ok\n' },
      { name: 'streaming', prompt: 'stream me', wantExit: 0, wantStdout: 'one\ntwo\n' },
      { name: 'fatal error', prompt: 'fail now', wantExit: 1, wantStderr: 'kodingin: something broke' },
      { name: 'timeout', prompt: 'slow', timeoutSeconds: 1, wantExit: null, wantTimedOut: true },
    ];
    for (const tt of cases) {
      const chunks: string[] = [];
      const result = await runCLI(
        { prompt: tt.prompt, cwd: dir, settings, timeoutSeconds: tt.timeoutSeconds },
        (stream, text) => {
          if (stream === 'stdout') {
            chunks.push(text);
          }
        },
      );
      assert.equal(result.exitCode, tt.wantExit, `${tt.name}: exit`);
      assert.equal(result.timedOut, tt.wantTimedOut ?? false, `${tt.name}: timedOut`);
      if (tt.wantStdout !== undefined) {
        assert.equal(result.stdout, tt.wantStdout, `${tt.name}: stdout`);
        assert.equal(chunks.join(''), tt.wantStdout, `${tt.name}: streamed chunks`);
      }
      if (tt.wantStderr !== undefined) {
        assert.ok(result.stderr.includes(tt.wantStderr), `${tt.name}: stderr`);
      }
    }

    // Cancellation: the token fires shortly after the process starts.
    let fire: () => void = () => {};
    const token = {
      onCancellationRequested: (fn: () => void) => {
        fire = fn;
        setTimeout(() => {
          if (fire === fn) {
            fn();
          }
        }, 100);
        return { dispose: () => {} };
      },
    } as never;
    const cancelled = await runCLI(
      { prompt: 'slow', cwd: dir, settings, timeoutSeconds: 20 },
      () => {},
      token,
    );
    assert.equal(cancelled.cancelled, true, 'cancelled flag');
    assert.equal(cancelled.timedOut, false, 'cancel is not a timeout');
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
}
