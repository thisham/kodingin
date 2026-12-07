import * as vscode from 'vscode';
import { ChatViewProvider } from './chatView';
import { editorContext } from './context';

/** Composition root: registers the view and commands, then hands prompts to it. */
export function activate(context: vscode.ExtensionContext): void {
  const provider = new ChatViewProvider(context.extensionUri);
  context.subscriptions.push(provider);
  context.subscriptions.push(
    vscode.window.registerWebviewViewProvider(ChatViewProvider.viewId, provider, {
      webviewOptions: { retainContextWhenHidden: true },
    }),
  );

  const openChat = async (): Promise<void> => {
    await vscode.commands.executeCommand(`${ChatViewProvider.viewId}.focus`);
  };

  const askWithInput = async (placeHolder: string, includeSelection: boolean): Promise<void> => {
    const prompt = await vscode.window.showInputBox({
      placeHolder,
      prompt: 'kodingin will run this prompt against the current workspace.',
      ignoreFocusOut: true,
    });
    if (prompt === undefined || prompt.trim() === '') {
      return;
    }
    await openChat();
    await provider.ask(prompt.trim(), editorContext(includeSelection));
  };

  context.subscriptions.push(
    vscode.commands.registerCommand('kodingin.openChat', openChat),
    vscode.commands.registerCommand('kodingin.ask', () =>
      askWithInput('e.g. add a User aggregate with table-driven tests', true),
    ),
    vscode.commands.registerCommand('kodingin.askAboutSelection', () =>
      askWithInput('What should kodingin do with this selection?', true),
    ),
    vscode.commands.registerCommand('kodingin.harness', async () => {
      const config = vscode.workspace.getConfiguration('kodingin');
      const wasHarness = config.get<boolean>('harness', false);
      if (!wasHarness) {
        const answer = await vscode.window.showWarningMessage(
          'Harness mode is off. It auto-approves all tools and emits a JSON trace.',
          'Enable for this workspace',
          'Cancel',
        );
        if (answer !== 'Enable for this workspace') {
          return;
        }
        await config.update('harness', true, vscode.ConfigurationTarget.Workspace);
      }
      await askWithInput('e.g. fix the failing tests', true);
    }),
    vscode.commands.registerCommand('kodingin.cancel', () => provider.cancel()),
    vscode.commands.registerCommand('kodingin.clear', () => provider.clear()),
    vscode.commands.registerCommand('kodingin.openReport', () => provider.openReport()),
    vscode.commands.registerCommand('kodingin.checkCLI', () => provider.checkCLI()),
  );
}

export function deactivate(): void {
  // The provider cancels any run when VS Code disposes subscriptions.
}
