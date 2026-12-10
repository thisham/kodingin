# Changelog (VS Code extension)

Versions follow Semantic Versioning. This version is independent of the kodingin CLI version.

## 0.2.1 (2026-12-10)

- Fix: markdown answers and streaming output are now rendered in the extension host and sent to the webview as HTML. The previous webview script called `renderMarkdown` without loading the module, so agent answers failed with a `ReferenceError`.

## 0.2.0 (2026-12-08)

- Render assistant answers as markdown (headings, lists, quotes, tables, links, inline and fenced code).
- Show word-level change comparisons for code edits: red background for deleted text, green for inserted text, neutral for unchanged words.

## 0.1.0

- Chat webview (activity bar) that streams `kodingin -p` output, with prompt history in the transcript.
- Editor context (active file, language, selection) included with prompts; context menu entry for selections.
- Cancel/timeout handling that kills the process group (SIGTERM then SIGKILL) with a bounded grace period, plus `kodingin: Check CLI`.
- Harness mode (`-harness`) with a JSON trace viewable as an untitled document.
- Optional `go_check` VS Code task after successful runs.
- Settings for CLI path, model, auto-approve, timeout, harness, and go check.
