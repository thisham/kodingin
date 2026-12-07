/**
 * Minimal `vscode` module shim for the Node test runner. The pure helpers and
 * the CLI runner only use these pieces; the real host supplies them in VS Code.
 */
type Disposable = { dispose(): void };

const noop = (): Disposable => ({ dispose() {} });

const shim = {
  workspace: {
    getConfiguration: () => ({
      get: <T>(_key: string, defaultValue: T): T => defaultValue,
      update: async () => undefined,
    }),
    workspaceFolders: undefined,
    asRelativePath: (uri: { fsPath: string }) => uri.fsPath,
    openTextDocument: async () => ({}),
  },
  window: {
    activeTextEditor: undefined,
    showInputBox: async () => undefined,
    showInformationMessage: () => undefined,
    showWarningMessage: async () => 'Cancel',
    showErrorMessage: () => undefined,
    showTextDocument: async () => undefined,
    registerWebviewViewProvider: noop,
  },
  commands: { registerCommand: noop, executeCommand: async () => undefined },
  tasks: { executeTask: async () => ({}), onDidEndTaskProcess: noop },
  Uri: { joinPath: (...parts: string[]) => ({ fsPath: parts.join('/') }), parse: (s: string) => ({ fsPath: s }) },
  Task: class {},
  TaskScope: { Workspace: 1 },
  ShellExecution: class {},
  ConfigurationTarget: { Workspace: 2 },
  CancellationTokenSource: class {
    token = {};
    cancel(): void {}
    dispose(): void {}
  },
};

// `module.constructor` is the CommonJS Module class at runtime; patching its
// prototype's _load intercepts `require("vscode")` from the compiled sources.
// eslint-disable-next-line @typescript-eslint/no-explicit-any
const ModuleClass = (module as unknown as { constructor: any }).constructor;
const originalLoad = ModuleClass._load;
ModuleClass._load = function (request: string, ...rest: unknown[]): unknown {
  if (request === 'vscode') {
    return shim;
  }
  return originalLoad.call(this, request, ...rest);
};

export {};
