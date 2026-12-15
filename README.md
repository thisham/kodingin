# kodingin

CLI coding agent for Go/DDD projects, backed by the Helipod AI Gateway at `https://ai.helipod.io/v1` (OpenAI-compatible `/chat/completions` + tool calling). The default model is `hy4`.

## Setup
    go build -o kodingin ./cmd/kodingin
    mkdir -p ~/.config/kodingin && echo 'KODINGIN_API_KEY=hel_ai_...' > ~/.config/kodingin/env
    # optional: KODINGIN_MODEL=hy4, KODINGIN_BASE_URL=https://ai.helipod.io/v1

Create the AI key (`hel_ai_...`) in the Helipod dashboard: open a project → AI Gateway → API keys. `/model` lists the models your key can use.

## Use
    ./kodingin -C /path/to/project            # interactive REPL
    ./kodingin -C . -p "add a User aggregate"  # one shot
    ./kodingin -yes ...                        # auto-approve writes/shell
    ./kodingin -harness -p "fix the failing tests" # autonomous JSON trace for CI/evaluation

REPL: `/help`, `/status`, `/resume [n]`, `/compact [focus]`, `/history [n]`, `/usage`, `/usage-credit [login|logout]`, `/version`, `/agents [id]`, `/model [id]`, `/setup`, `/api-key`, `/api-key-set`, `/clear`, `/yolo`, `/unlisteps-on`, `/unlisteps-off`, `/exit`. In interactive terminals, Enter submits and Alt+Enter or Ctrl-J inserts a newline; Esc cancels a turn. `/setup` modifies the saved endpoint and model in `~/.config/kodingin/env`; restart to apply. `/clear` resets conversation and session usage.

`/agents` lists the active agent (model, step limit, tools, approval mode) and the agent backends available through the gateway; `/agents <id>` switches backend. `/model` is an alias. Each turn is normally capped at 50 model/tool steps. `/unlisteps-on` removes that cap for the current session and `/unlisteps-off` restores it; `/status` and `/agents` show the effective limit. With no cap a turn is bounded only by its context — press Esc to cancel a runaway turn. The setting is session-only and does not persist; `-harness` runs are unaffected unless the same agent is toggled.

In an interactive terminal, the REPL opens a full-screen transcript with the input pinned at the bottom. Scroll the output with the mouse wheel, Page Up/Page Down, Shift+↑/↓ (or ↑/↓ while the input is empty), and Ctrl+Home for the top; Esc or Ctrl+End jumps back to the latest output. While scrolled up, the divider shows how many lines are below. Mouse capture takes over click-and-drag selection (hold Option in iTerm2 or Fn in Terminal.app to select), and `KODINGIN_NO_MOUSE=1` turns it off. Ctrl-D on an empty prompt exits. Tool approvals and hidden API-key entry appear on the bottom row. Piped input, redirected output, and `TERM=dumb` use the line-based REPL.

The welcome screen shows the version, model, workspace, approval mode, and effective step limit. Each turn reports elapsed time, token usage, and session totals. Assistant answers are rendered as markdown (headings, lists, quotes, tables, inline code, fenced code). Tool output uses compact previews. Approval requires `y` (once), `n` (deny, the default), or `a` (auto-approve for the session).

Write and edit previews show a word-level comparison: deleted words have a red background and inserted words a green one; shared words keep the default background. Fenced `` ```diff `` blocks in answers get the same treatment. When stdout is redirected or unstyled, tool previews are emitted as fenced `` ```diff `` blocks for the VS Code extension to render.

`delegate_task` runs up to four independent investigations in parallel child agents. Each task needs a complete, self-contained `prompt` (children get a fresh conversation) and an optional `label`; results come back as one report with an answer and step count per task. Children are read-only (`read_file`, `list_dir`, `grep`), cannot write, run shell commands or delegate again, are capped at 10 model/tool steps each, and share the parent's context so Esc cancels the whole fan-out. A child's failure is reported in its own section without discarding the others. Use it for exploration; the parent agent does the edits.

Use `./kodingin --version` to check the version without an API key. Redirected output has no ANSI styling. Set `NO_COLOR=1` to disable colour in a terminal; assistant answers stay the raw model text.

A VS Code extension that drives the CLI lives in [vscode-extension/](vscode-extension/README.md); build the installable VSIX with `cd vscode-extension && npm install && npm run package`.

`cmd/kodingin-serve` is an opt-in remote endpoint that drives the agent over HTTP + SSE. It requires an explicit bind address (loopback by default) and a bearer token; terminate TLS with an SSH tunnel or reverse proxy:

```sh
go build -o kodingin-serve ./cmd/kodingin-serve
KODINGIN_SERVE_TOKEN=$(openssl rand -hex 24) ./kodingin-serve -addr 127.0.0.1:8080 -C /path/to/project
```

`POST /v1/runs` with `{"prompt":"...","session_id":"..."}` starts a turn and returns a run id; `GET /v1/runs/{id}/events` streams progress as SSE (replaying past events), `GET /v1/runs/{id}` reports status; `POST /v1/runs/{id}/approvals/{callID}` answers approval prompts and `POST /v1/runs/{id}/cancel` stops one run. Every request needs `Authorization: Bearer <token>`. Approvals are required unless `-yes` is set; a timeout or disconnect denies. Runs share the server's `-C` sandbox, are capped at 4 concurrent, and save to the same `~/.config/kodingin/sessions/` store so `/resume` works locally afterwards. See [docs/remote-sessions.md](docs/remote-sessions.md) for the design, bounds and known limitation (no session-file locking).

### Web client

`kodingin-serve` also serves a mobile-first web client at `/` (turn it off with `-no-ui`). Open the server's address in a phone or desktop browser and paste the token. From there you can:

- start runs and watch them stream
- allow or deny tool calls from a bottom sheet with a word-level diff and the 2-minute countdown, or choose **Always allow in this session** (like the CLI's `[a]lways`); an "Auto-approve on" pill in the run header turns it off again
- cancel a run, or follow up in the same session
- browse saved sessions, prompt history, token usage and Helipod credit
- open a run's **artifacts**: every file it created or changed, as a before/after diff, with downloads and previews (Markdown, SVG and images rendered as text and images; HTML live in a sandboxed frame with no network access)

The client is plain HTML, CSS and JavaScript embedded in the binary: no Node build step. It works the same on loopback through an SSH tunnel (`ssh -L 8080:127.0.0.1:8080 host`) or on the internet behind a TLS reverse proxy; for the latter, follow [docs/deploy.md](docs/deploy.md). `-allow-ip` and `-trust-proxy` restrict who can connect; tokens must be at least 32 characters.

## Figma MCP server

`cmd/figma-mcp` is a standalone, read-only [MCP](https://modelcontextprotocol.io) server that exposes the Figma REST API to any MCP client (Claude Desktop, Claude Code, VS Code, Cursor, etc.). It uses stdio by default; `-http` serves MCP over streamable HTTP instead.

    go build -o figma-mcp ./cmd/figma-mcp
    export FIGMA_API_KEY=figd_...        # Figma Settings → Security → Personal access tokens
    ./figma-mcp --version                # works without a key

Add it to your MCP client's config (Claude Desktop: `claude_desktop_config.json`):

```json
{
  "mcpServers": {
    "figma": {
      "command": "/path/to/figma-mcp",
      "env": { "FIGMA_API_KEY": "figd_..." }
    }
  }
}
```

For a remote client, run `./figma-mcp -http 127.0.0.1:8080` and point the client at `http://127.0.0.1:8080/mcp`. The address must be explicit (not `:8080`); bind to loopback unless you have a real reason not to. `FIGMA_API_URL` overrides the API root for proxies or a stub server. `FIGMA_ACCESS_TOKEN` is accepted as an alias for `FIGMA_API_KEY`. PATs (`figd_...`) use `X-Figma-Token`; other tokens are sent as `Authorization: Bearer`.

Tools (all read-only):

| Tool | Figma endpoint | Returns |
| --- | --- | --- |
| `figma_get_file` | `GET /files/<key>` | Full document tree as JSON |
| `figma_get_nodes` | `GET /files/<key>/nodes` | Selected nodes as JSON |
| `figma_get_images` | `GET /images/<key>` | Rendered PNG/JPG image content, or SVG/PDF text |
| `figma_get_versions` | `GET /files/<key>/versions` | Version history as JSON |
| `figma_get_comments` | `GET /files/<key>/comments` | Comments as JSON |
| `figma_get_meta` | `GET /files/<key>/meta` | File metadata without the tree |

`file` accepts a bare file key or a `figma.com/file/…`, `/design/…`, or `/proto/…` URL. `figma_get_nodes` and `figma_get_images` take `ids` like `0:1` (the `node-id` in a Figma URL, with the hyphen written as a colon). Use `depth` and specific node ids for large files: JSON results are capped at 512 KiB, and the error suggests narrowing the request. `version` pins a historical version; `format` (`png`, `jpg`, `svg`, `pdf`) and `scale` (0.01–4) control exports. Missing/rejected tokens, 404s and rate limits are reported as tool errors with the Figma message.

Commit messages follow **Conventional Commits** and releases follow **Semantic Versioning**. See [CONTRIBUTING.md](CONTRIBUTING.md) for commit types and release steps, and [CHANGELOG.md](CHANGELOG.md) for version history.

## Layout (the agent's own code is DDD too)
    cmd/kodingin/                 composition root for the coding agent
    cmd/kodingin-serve/           composition root for the HTTP + SSE remote run server
    cmd/figma-mcp/                composition root for the Figma MCP server (stdio / streamable HTTP)
    internal/domain/conversation  Conversation aggregate, Message, ToolCall
    internal/domain/tool          Tool interface + Registry
    internal/domain/llm           llm.Client port
    internal/domain/figma         Figma value objects, queries, domain errors, Repository port
    internal/domain/agent         Delegation Request/Report value objects and Delegator port
    internal/domain/remote        Remote Run, Status, Event, Approval + domain errors
    internal/application          Agent use case (model ↔ tool loop), system prompt, FigmaService, DelegationService, SessionRunner
    internal/infrastructure/llm   OpenAI-compatible adapter (Helipod AI Gateway)
    internal/infrastructure/helipod  Helipod Management API client for /usage-credit
    internal/infrastructure/figma  Figma REST API adapter implementing the Repository port
    internal/infrastructure/tools read/write/edit/list/grep/shell/go_check/go_test (sandboxed to -C)
    internal/interfaces/cli       REPL, markdown rendering, diff previews, approval prompts, delegate_task tool
    internal/interfaces/remote    HTTP handler + SSE event stream for remote runs, guard, embedded web client (web/)
    internal/interfaces/mcp       MCP tool definitions and handlers for Figma

## Usage and credit

- `/usage` shows tokens for this session per model (input, cached, output), plus today / 7 days / 30 days from `~/.config/kodingin/usage.jsonl`. Every model call is appended there (mode 600). These are kodingin's own counts on this machine.
- `/usage-credit` shows the Helipod AI balance (available, free credit, held, wallet), this month's spend per model, and totals for the last 30 days, in Rupiah. The AI key (`hel_ai_...`) cannot read these; they come from the Helipod Management API (`https://api.helipod.io/api/ai`), which needs a Helipod API key (`hel_...`). Create one in the dashboard under Project → Settings → API keys with the **AI API** product ticked. Choose the whole account, because a key limited to one project shows usage but not the balance. Run `/usage-credit login` and paste it at the hidden prompt. It is saved as `KODINGIN_HELIPOD_API_KEY` in `~/.config/kodingin/env` only after Helipod accepts it. `/usage-credit logout` removes it.

## Prompt history

`/history` lists your 20 most recent prompts across sessions (`/history 50` for more), newest last with the latest numbered 1, showing when and, if different from the current one, in which workspace. Prompts sent to the model are appended to `~/.config/kodingin/history.jsonl` (mode 600). Slash commands, including `/api-key-set` and `/usage-credit`, are never recorded. Prompts are stored as typed, so avoid pasting secrets into them.

## Sessions

Every conversation is saved after each turn to `~/.config/kodingin/sessions/<id>.json` (mode 600).

- `/resume` lists recent sessions (title from the first prompt, when, turns, and the workspace if it differs). `/resume <n>` continues one and shows the last prompt and answer. `kodingin -continue` resumes the newest session at startup.
- `/clear` starts a new conversation; the previous one stays saved.
- `/compact [focus]` asks the model for handover notes (goals, decisions, files changed, current state, next steps) and replaces the history with them, freeing context. Add a focus to stress something, for example `/compact the failing tests`. If the summary is not smaller than the history, the history is kept.

A resumed session keeps working in the current `-C` folder and with the current model; kodingin notes when either differs from the original.

