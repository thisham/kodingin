# Changelog (VS Code extension)

Versions follow Semantic Versioning. This version is independent of the kodingin CLI version.

## 0.1.0

- Chat webview (activity bar) that streams `kodingin -p` output, with prompt history in the transcript.
- Editor context (active file, language, selection) included with prompts; context menu entry for selections.
- Cancel/timeout handling that kills the process group (SIGTERM then SIGKILL) with a bounded grace period, plus `kodingin: Check CLI`.
- Harness mode (`-harness`) with a JSON trace viewable as an untitled document.
- Optional `go_check` VS Code task after successful runs.
- Settings for CLI path, model, auto-approve, timeout, harness, and go check.
