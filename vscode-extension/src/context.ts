import * as vscode from 'vscode';

export interface PromptContext {
  /** Human-readable context prepended to the user's prompt. */
  text: string;
  /** Short label shown in the transcript. */
  label: string;
}

function relative(uri: vscode.Uri): string {
  const path = vscode.workspace.asRelativePath(uri, false);
  return path === uri.fsPath ? uri.fsPath.split('/').pop() ?? path : path;
}

/** Builds optional context from the active editor and selection. */
export function editorContext(includeSelection = true): PromptContext | undefined {
  const editor = vscode.window.activeTextEditor;
  if (!editor) {
    return undefined;
  }
  const doc = editor.document;
  const file = relative(doc.uri);
  const parts: string[] = [`Active file: ${file} (${doc.languageId})`];
  let label = file;

  if (includeSelection && !editor.selection.isEmpty) {
    const selection = doc.getText(editor.selection);
    const start = editor.selection.start.line + 1;
    const end = editor.selection.end.line + 1;
    parts.push(`Selected lines ${start}-${end}:\n\`\`\`\n${selection}\n\`\`\``);
    label = `${file}:${start}-${end}`;
  }
  return { text: parts.join('\n'), label };
}

/** Wraps a prompt with context so the CLI sees it in one -p argument. */
export function withContext(prompt: string, context?: PromptContext): string {
  if (!context) {
    return prompt;
  }
  return `${context.text}\n\nTask: ${prompt}`;
}
