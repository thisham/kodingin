# Changelog

Versions follow Semantic Versioning. Commit messages follow Conventional Commits.

## Unreleased

- Add `cmd/kodingin-serve`: an opt-in HTTP + SSE endpoint to drive the agent from another device. Requires an explicit bind address (loopback by default) and a bearer token; `POST /v1/runs` starts a turn, `GET /v1/runs/{id}/events` replays and streams observer events, `GET /v1/runs/{id}` reports status/usage, `POST /v1/runs/{id}/approvals/{callID}` answers approval prompts (default deny on timeout or disconnect), and `POST /v1/runs/{id}/cancel` stops one run. Bounded to 4 concurrent runs with per-run conversations, capped event payloads and no per-request workdir; saves to the local session store. See `docs/remote-sessions.md`. Known limitation: two runs reusing one `session_id` still race on the session file.
- Add "Always allow in this session" to remote approvals, like the CLI's `[a]lways`: `POST /v1/runs/{id}/approvals/{callID}` accepts `"always": true`, which allows the call, releases the run's other pending approvals and stops asking for the rest of that session, follow-ups included. `POST /v1/runs/{id}/auto-approve` turns it on or off; runs report `auto_approve` and the stream sends an `auto_approve` event. The choice lives only in memory, so a server restart asks again. The web client shows an "Always allow in this session" button and an "Auto-approve on" pill that turns it off.
- Add a mobile-first web client to `kodingin-serve`, served at `/` (static files embedded in the binary, strict CSP, no build step; `-no-ui` turns it off). It starts runs, streams them, answers approvals from a bottom sheet (side panel on wide screens) with word-level diffs and a countdown, cancels, follows up in the same session, browses saved sessions, prompt history, token usage and Helipod credit, and shows each run's artifacts: changed files with before/after diffs, downloads, and previews of Markdown, SVG and images, plus live HTML previews in a sandboxed iframe that cannot reach the network or the token.
- Add `/v1` endpoints for it: `GET /v1/info`, `GET /v1/runs`, `GET /v1/runs/{id}/files`, `GET /v1/runs/{id}/diff`, `GET /v1/files`, `POST /v1/previews`, `GET /v1/sessions`, `GET /v1/sessions/{id}`, `GET /v1/history`, `GET /v1/usage`, `GET /v1/credit`. Run status adds `prompt`, `session_id`, `finished`, `pending_approvals` and `files_changed`; events add `seq`, an approval `deadline`, `approval_closed` and `file_changed`; the SSE stream sends `id:` lines, honours `Last-Event-ID` and sends keep-alive comments.
- Harden `kodingin-serve` for use behind a reverse proxy: tokens shorter than 32 characters are refused, 10 failed sign-ins in 10 minutes lock an address out for 15 minutes, `-allow-ip` restricts client networks, `-trust-proxy` reads the client address from a loopback proxy's `X-Forwarded-For`, and every response carries security headers. Workspace reads for the web client refuse symlinks that lead outside `-C`. See `docs/deploy.md`.
- Remote runs now record their model calls in `usage.jsonl` and their prompts in `history.jsonl`, so `/usage`, `/history` and the web client see work started from either side.
- Fix remote event streams: a client subscribing to a run with more than 64 events was dropped part-way through the replay and never closed, live events could overtake replayed ones, and live subscribers missed the final `session_saved` and `status` events. Finished runs are now kept for at most an hour (32 at most) instead of for the server's lifetime.
- Add `delegate_task`: the parent agent can fan out up to four self-contained investigations to parallel read-only child agents (bounded steps, no writes, shell or recursion, cancellable via Esc) and receives one report per task.

## 0.10.0 (2026-12-10)

- Add `cmd/figma-mcp`: a read-only MCP server exposing the Figma REST API (`figma_get_file`, `figma_get_nodes`, `figma_get_images`, `figma_get_versions`, `figma_get_comments`, `figma_get_meta`) over stdio or streamable HTTP. An optional `-http` address must be explicit. Results are capped at 512 KiB; configure with `FIGMA_API_KEY` or `FIGMA_ACCESS_TOKEN`.
- Fix the VS Code webview's markdown rendering: agent answers and streaming output are now rendered in the extension host and delivered as HTML, since the webview script could not load the renderer module under its CSP.

## 0.9.0 (2026-12-08)

- Render assistant answers as markdown in the terminal REPL (headings, lists, quotes, tables, inline code, fenced code). The VS Code chat view renders the same markdown, including streaming output and fenced code blocks.
- Show word-level change comparisons in tool approval previews and fenced `` ```diff `` answers: red background for deleted text, green for inserted text, unchanged words neutral. Plain/redirected output emits fenced diff blocks so the VS Code extension can render the same comparison.

## 0.8.0 (2026-12-08)

- Add `/agents` to list all agents: the active agent's model, step limit, tools and approval mode, plus the agent backends available from the gateway. `/agents <id>` switches backend; `/model` remains an alias.
- Add `/unlisteps-on` and `/unlisteps-off` to toggle the per-turn 50-step cap for the session. `/status` and `/agents` show the effective limit; with no cap, a turn ends when the context is cancelled (Esc or Ctrl-C).
- Honour context cancellation at every agent step so unlimited turns can always be interrupted.

## 0.7.0 (2026-12-08)

- Add a VS Code extension under `vscode-extension/` that drives the CLI: chat webview, editor/selection context, streaming output, cancel and timeouts, harness JSON traces, and an optional go check task. Build the VSIX with `npm run package` in that directory. The extension has its own version (`0.1.0`), independent of the CLI version.

## 0.6.0 (2026-12-08)

- **Breaking:** switch the default provider from tokenizer.id to the Helipod AI Gateway: the default endpoint is `https://ai.helipod.io/v1` and the default model is `hy4`. Migration: set `KODINGIN_API_KEY` to a Helipod AI key (`hel_ai_...`). Saved `KODINGIN_BASE_URL` and `KODINGIN_MODEL` values still take precedence; to keep using tokenizer.id, save `KODINGIN_BASE_URL=https://tokenizer.id/v1` and your previous model.
- **Breaking:** `/usage-credit` reads the Helipod Management API instead of the tokenizer.id portal. Migration: `KODINGIN_PORTAL_COOKIE` is no longer read; run `/usage-credit login` with a Helipod API key (`hel_...`, whole account, AI API enabled), saved as `KODINGIN_HELIPOD_API_KEY`.
- `/usage-credit` shows the AI balance (available, free credit, held, wallet), this month's spend per model, and totals for the last 30 days, in Rupiah. A project-scoped key still shows usage but not the balance.

## 0.5.0 (2026-11-20)

- Style the pinned CLI composer like a chat input: rules above and below, one line that grows with the prompt, aligned continuation lines, and working status above the input.

## 0.5.0-rc.5 (2026-11-20)

- Style the pinned CLI composer like a chat input: rules above and below, one line that grows with the prompt, aligned continuation lines, and working status above the input.

## 0.5.0-rc.4 (2026-11-20)

- Keep the pinned CLI composer in a dedicated three-line area with status and footer separated from input.
- Use Esc to cancel a running turn; show the cancel hint and sovcore copyright in the footer.

## 0.5.0-rc.3 (2026-11-20)

- Navigate previously submitted prompts with ↑/↓ in the pinned CLI; restore the unsent draft after browsing history.
- Keep approval/input prompts active when a task completes and process queued work afterward.
- Show live token usage and elapsed time while agent tasks run.

## 0.5.0-rc.2 (2026-11-20)

- Bound retained conversation history to complete recent turns.
- Bound in-memory session usage records to the latest 1,000 model calls.
- Improve pinned CLI prompt wrapping and transcript navigation.

## 0.5.0-rc.1 (2026-11-20)

- Add an autonomous harness mode that emits JSON traces for CI and agent evaluation.
- Add configurable harness timeouts and bounded tool output in reports.

## 0.4.1 (2026-11-18)

- Release discarded conversation memory when clearing, compacting, restoring, or trimming interrupted tool calls.
- Bound terminal scrollback to 256 KiB while preserving UTF-8, terminal escape boundaries, and scroll position.
- Capture at most 64 KiB of command output, drain the remainder, and report truncation.
- Close HTTP response bodies on retry cancellation and skip the wait after the final attempt.

## 0.4.0 (2026-11-18)

- Scroll the output with the mouse wheel, Shift+↑/↓ (or ↑/↓ while the input is empty), Page Up/Down and Ctrl+Home. Esc or Ctrl+End jumps back to the latest output.
- While scrolled up, the divider shows how many lines are below; new output no longer pulls the view down.
- Mouse capture takes over click-and-drag selection (hold Option in iTerm2 or Fn in Terminal.app to select). Set `KODINGIN_NO_MOUSE=1` to turn it off.

## 0.3.0 (2026-11-18)

- Conversations are saved after each turn to `~/.config/kodingin/sessions/` (mode 600).
- `/resume` lists recent sessions; `/resume <n>` continues one and shows where you left off. `kodingin -continue` resumes the newest at startup.
- `/compact [focus]` replaces the history with model-written handover notes to free context. The history is kept if the summary fails or is not smaller.
- `/clear` starts a new session; the previous one stays saved.
- Resumed sessions with an interrupted tool call are trimmed so the model accepts them.

## 0.2.0 (2026-11-18)

- `/usage` shows tokens per model for this session (input, cached, output) and today / 7 days / 30 days from `~/.config/kodingin/usage.jsonl`.
- `/usage-credit` shows account spend, budget limits and the token package from the tokenizer.id portal. It needs a portal browser session: `/usage-credit login` saves the Cookie only after the portal accepts it, and `/usage-credit logout` removes it.
- `/history [n]` lists recent prompts across sessions from `~/.config/kodingin/history.jsonl`. Slash commands are never recorded.
- Cached prompt tokens are read from API responses.

## 0.1.1 (2026-11-18)

- Pinned full-screen terminal UI with scrollable transcript and a fixed input box.
- `/setup` to configure the saved endpoint and model.
- Enter submits the prompt. Alt+Enter or Ctrl-J inserts a newline. Previously Enter inserted a newline and only Ctrl-J submitted.

## 0.1.0

Initial versioned baseline. This entry does not imply a published release or tag.

- Go CLI coding agent with model switching, API-key management, tool previews, and approval prompts.
- Welcome screen with model, workspace, approval mode, and version.
- Grouped help, `/status`, `/version`, and `--version`.
- Per-turn elapsed time and token usage alongside session totals.
- Plain output when redirected, when `NO_COLOR` is set, or when `TERM=dumb`.
- Unicode-safe tool previews and explicit approval choices. Empty input denies a tool action.
