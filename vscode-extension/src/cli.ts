import { spawn } from 'node:child_process';
import * as vscode from 'vscode';

/** Settings that shape a single CLI invocation. */
export interface CLISettings {
  cliPath: string;
  model: string;
  autoApprove: boolean;
  timeoutSeconds: number;
  harness: boolean;
}

export interface RunOptions {
  prompt: string;
  cwd: string;
  settings: CLISettings;
  /** Extra context prepended to the prompt (editor selection, file path). */
  context?: string;
  /** Seconds override, e.g. a short check. */
  timeoutSeconds?: number;
}

export interface RunResult {
  stdout: string;
  stderr: string;
  exitCode: number | null;
  timedOut: boolean;
  cancelled: boolean;
}

/** Reads the kodingin extension settings. */
export function readSettings(): CLISettings {
  const c = vscode.workspace.getConfiguration('kodingin');
  return {
    cliPath: c.get<string>('cliPath', 'kodingin'),
    model: c.get<string>('model', ''),
    autoApprove: c.get<boolean>('autoApprove', false),
    timeoutSeconds: c.get<number>('timeoutSeconds', 600),
    harness: c.get<boolean>('harness', false),
  };
}

/** Resolves a workspace root. Falls back to the folder of the active file. */
export function workspaceRoot(): string | undefined {
  const folders = vscode.workspace.workspaceFolders;
  if (folders && folders.length > 0) {
    const folder = folders[0];
    if (folder) {
      return folder.uri.fsPath;
    }
  }
  const active = vscode.window.activeTextEditor?.document.uri;
  return active ? dirname(active.fsPath) : undefined;
}

function dirname(p: string): string {
  const i = p.lastIndexOf('/');
  return i > 0 ? p.slice(0, i) : p;
}

/** Builds the argv for one non-interactive run. Exported for tests. */
export function buildArgs(options: RunOptions): string[] {
  const { prompt, cwd, settings } = options;
  const args = ['-C', cwd];
  if (settings.model.trim() !== '') {
    args.push('-model', settings.model.trim());
  }
  if (settings.harness) {
    args.push('-harness', '-timeout', `${options.timeoutSeconds ?? settings.timeoutSeconds}s`);
    // Harness mode auto-approves in the CLI itself, so -yes is redundant there.
  } else if (settings.autoApprove) {
    args.push('-yes');
  }
  // Non-harness runs are bounded by this extension's SIGTERM/SIGKILL timeout
  // (the CLI's -timeout flag only applies to harness mode).
  args.push('-p', prompt);
  return args;
}

/**
 * Runs the CLI once. The child gets NO_COLOR/TERM=dumb so its plain-output path
 * is used (no ANSI). With autoApprove off, stdin is /dev/null: the CLI's
 * approval prompt reads EOF and denies writes/shell, giving a read-only run.
 */
export function runCLI(
  options: RunOptions,
  onChunk: (stream: 'stdout' | 'stderr', text: string) => void,
  token?: vscode.CancellationToken,
): Promise<RunResult> {
  const { settings } = options;
  const timeoutMs = Math.max(1, options.timeoutSeconds ?? settings.timeoutSeconds) * 1000;
  const env = { ...process.env, NO_COLOR: '1', TERM: 'dumb' };

  return new Promise<RunResult>((resolve) => {
    let settled = false;
    let timedOut = false;
    let cancelled = false;
    let stdout = '';
    let stderr = '';
    let child: ReturnType<typeof spawn> | undefined;
    let timer: ReturnType<typeof setTimeout> | undefined;
    let forceTimer: ReturnType<typeof setTimeout> | undefined;
    let sub: vscode.Disposable | undefined;

    const finish = (exitCode: number | null): void => {
      if (settled) {
        return;
      }
      settled = true;
      if (timer) {
        clearTimeout(timer);
      }
      if (forceTimer) {
        clearTimeout(forceTimer);
      }
      sub?.dispose();
      resolve({ stdout, stderr, exitCode, timedOut, cancelled });
    };

    // Terminate the whole process group: the CLI may have spawned `go test` or
    // a shell, and open pipes from those grandchildren would keep us waiting.
    const signalGroup = (sig: NodeJS.Signals): void => {
      if (!child || child.pid === undefined) {
        return;
      }
      try {
        process.kill(-child.pid, sig);
      } catch {
        child.kill(sig);
      }
    };

    const stop = (reason: 'timeout' | 'cancel'): void => {
      if (settled || timedOut || cancelled) {
        return;
      }
      timedOut = reason === 'timeout';
      cancelled = reason === 'cancel';
      signalGroup('SIGTERM');
      const escalate = setTimeout(() => signalGroup('SIGKILL'), 1500);
      escalate.unref();
      // Do not depend on the child's 'close' event: some grandchildren ignore
      // SIGTERM and keep stdio open. Cap the wait at a bounded grace period.
      forceTimer = setTimeout(() => finish(null), 2500);
    };

    try {
      child = spawn(settings.cliPath, buildArgs(options), {
        cwd: options.cwd,
        env,
        stdio: ['ignore', 'pipe', 'pipe'],
        detached: true,
      });
    } catch (err) {
      stderr = `kodingin: failed to start ${settings.cliPath}: ${String(err)}`;
      finish(null);
      return;
    }

    timer = setTimeout(() => stop('timeout'), timeoutMs);
    sub = token?.onCancellationRequested(() => stop('cancel'));

    child.stdout?.setEncoding('utf8');
    child.stderr?.setEncoding('utf8');
    child.stdout?.on('data', (text: string) => {
      stdout += text;
      onChunk('stdout', text);
    });
    child.stderr?.on('data', (text: string) => {
      stderr += text;
      onChunk('stderr', text);
    });
    child.on('error', (err: Error) => {
      const msg = `kodingin: ${err.message}\n`;
      stderr += msg;
      onChunk('stderr', msg);
    });
    child.on('close', (code: number | null) => {
      finish(code);
    });
  });
}

/** Runs a short, non-agent CLI command such as --version. */
export async function probeCLI(cliPath: string): Promise<{ ok: boolean; output: string }> {
  return new Promise((resolve) => {
    const child = spawn(cliPath, ['--version'], { stdio: ['ignore', 'pipe', 'pipe'] });
    let output = '';
    child.stdout?.setEncoding('utf8');
    child.stderr?.setEncoding('utf8');
    child.stdout?.on('data', (t: string) => (output += t));
    child.stderr?.on('data', (t: string) => (output += t));
    child.on('error', (err: Error) => resolve({ ok: false, output: err.message }));
    child.on('close', (code) => resolve({ ok: code === 0, output: output.trim() }));
  });
}
