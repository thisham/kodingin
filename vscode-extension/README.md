# kodingin for VS Code

A thin VS Code front end for the [kodingin CLI](https://github.com/thisham/kodingin). It runs the CLI as a child process — there is no second agent implementation, no API key stored by the extension, and no Go code changed.

## Features

- **Chat view** in the activity bar (`kodingin`), or `Ctrl+Alt+K` / `Cmd+Alt+K`.
- **Editor context**: the active file, language, and selected lines are prepended to the prompt (toggle with the checkbox in the composer).
- **Streaming output**: stdout from `kodingin -p` is shown live; cancel with the Cancel button or `kodingin: Cancel Run`.
- **Markdown answers**: headings, lists, quotes, tables, links, inline code and fenced code blocks are rendered in the transcript (escaped, no remote scripts). The extension host renders the HTML and sends it to the webview, including live streaming output.
- **Code change comparisons**: `edit_file`/`write_file` previews and fenced `` ```diff `` blocks show the old and new text side by side. Deleted lines/words get a red background, inserted ones a green background, and unchanged words stay neutral.
- **Harness mode**: set `kodingin.harness` (or use `kodingin: Run Harness`) to run `-harness` and keep the JSON trace. `kodingin: Open Last Harness Report` opens it as a JSON document. Harness mode auto-approves tools by design — use an isolated workspace.
- **Verification**: after a successful run, a VS Code task runs `gofmt -l -w . && go vet ./... && go build ./...` (setting `kodingin.runGoCheck`).
- **One agent per run**: the CLI owns a single `Agent` and mutable conversation. Runs are serialized in the extension; the harness itself has no concurrency knob. To run N agents, launch N processes with separate `-C` workspaces. Each run starts a fresh CLI process (stateless here); the CLI's own `/resume` sessions live in `~/.config/kodingin/sessions/`.

## Prerequisites

1. Install the CLI, e.g.:

   ```sh
   go install github.com/thisham/kodingin/cmd/kodingin@v0.9.0
   ```

   Or build from this repo: `go build -o kodingin ./cmd/kodingin` and set `kodingin.cliPath` to that absolute path.

2. Configure the AI key as documented by the CLI — the extension inherits the environment or reads `~/.config/kodingin/env`:

   ```sh
   mkdir -p ~/.config/kodingin && echo 'KODINGIN_API_KEY=hel_ai_...' > ~/.config/kodingin/env
   ```

3. Open a Go project folder. `kodingin: Check CLI` verifies the binary with `--version` (which does not need a key).

## Settings

| Setting | Default | Purpose |
| --- | --- | --- |
| `kodingin.cliPath` | `kodingin` | Binary name on `PATH`, or an absolute path. |
| `kodingin.model` | `""` | Optional `-model`; empty uses the CLI default (`hy4`). |
| `kodingin.autoApprove` | `false` | Pass `-yes` for writes/shell. **Off** means the CLI's approval prompt reads EOF from `/dev/null` and denies dangerous tools, giving a read-only run. Review changes with Git. |
| `kodingin.timeoutSeconds` | `600` | Kills a run after this many seconds. |
| `kodingin.harness` | `false` | Emit JSON traces instead of the plain transcript. |
| `kodingin.runGoCheck` | `true` | Run the verification task after success. |

## Commands

`kodingin: Open Chat`, `Ask About This Workspace`, `Ask About Selection` (editor context menu), `Run Harness`, `Cancel Run`, `Clear Transcript`, `Open Last Harness Report`, `Check CLI`.

## Build and test the VSIX

Requires Node.js >= 22 (vsce 4 needs it):

```sh
cd vscode-extension
npm install
npm test            # table-driven unit tests + fake-CLI integration test
npm run package     # writes ../kodingin.vsix
```

Install it with `code --install-extension ../kodingin.vsix --force`.

## Notes

- The child process gets `NO_COLOR=1` and `TERM=dumb`, so the CLI's plain-output path is used. Stdin is closed; interactive slash commands (`/setup`, `/api-key-set`, `/usage-credit login`) still belong in the CLI's terminal REPL.
- Timeouts and Cancel kill the whole process group (SIGTERM, then SIGKILL after 1.5s), with a 2.5s grace period so grandchildren like `go test` cannot keep stdio open. Harness runs are also bounded by the CLI's own `-timeout`.
- Tools remain sandboxed to the CLI's `-C` directory, which the extension sets to the first workspace folder (or the active file's folder).
- The extension version is unrelated to the CLI version; both are shown by `Check CLI` and `--version` respectively.
