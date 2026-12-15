# Remote agent sessions — design

Status: implemented (first version). `cmd/kodingin-serve` exposes the
`SessionRunner` use case over HTTP + SSE. The remaining non-goals and security
considerations below still apply.

## What works today

`cmd/kodingin` itself is still a local REPL / one-shot CLI. A "session" is a
local JSON file in `~/.config/kodingin/sessions/<id>.json` (mode 600), written
by `REPL.saveSession` after each turn and read by `/resume`, `-continue`, or
`ResumeID`. The remote server writes to that same repository via its own
saver, so a run started remotely can be resumed locally.

Additionally, remote devices can trigger a run through infrastructure they
control:

- `ssh host 'kodingin -C /path -p "prompt"'` or `-harness` for a JSON trace.
- VS Code Remote-SSH / Codespaces / devcontainer: the extension has no
  `extensionKind`, so in a remote window it spawns the CLI on the remote host
  with `-C` set to the remote workspace folder.

Copying `sessions/*.json` and `~/.config/kodingin/env` to another machine gives
a transcript that `-continue` can resume. That is file transfer, not a live
session: there is no locking (atomic rename means last writer wins), no server,
and no auth.

`cmd/figma-mcp -http` is a read-only Figma tool provider, not an agent
endpoint. `delegate_task` children are in-process goroutines sharing the
parent's `llm.Client` and `ctx`; they cannot cross a device boundary.

## Implemented surface

```
internal/domain/remote/        Run, Status, StartRequest, Event, Approval + domain errors
internal/application/          SessionRunner (start/cancel/status/subscribe/approve), AgentFactory/SessionSaver ports
internal/interfaces/remote/    HTTP handler implementing the Observer -> SSE contract
cmd/kodingin-serve/main.go     composition root: -addr, -token, -C, -model, -yes
```

Start the server (loopback by default; use an SSH tunnel or reverse proxy for
TLS):

```sh
KODINGIN_SERVE_TOKEN=$(openssl rand -hex 24) ./kodingin-serve \
  -addr 127.0.0.1:8080 -C /path/to/project
```

`POST /v1/runs` returns `202 {"id":"..."}`; the run continues after the request
ends. `GET /v1/runs/{id}/events` is an SSE stream that replays the journal
then streams live events. `-yes` is off by default, so a dangerous tool emits
an `approval_request` event and blocks until
`POST /v1/runs/{id}/approvals/{callID}` with `{"allow":true|false}` (default
deny on timeout, cancellation or disconnect). `POST /v1/runs/{id}/cancel`
stops one run; `GET /v1/runs/{id}` reports status and token totals. Every
request needs `Authorization: Bearer <token>` compared in constant time.

Bounds: 4 concurrent runs, 4 subscribers per run, 64-event channel buffer,
20,000 chars per text/output/error payload, 100,000-char prompt, 2-minute
approval wait, `ReadHeaderTimeout` on the server. Runs get an isolated
conversation and tool registry each; the `-C` sandbox is shared by design, so
the composition root does not accept a per-request workdir. An optional
`session_id` (validated against the session store's id rule) restores history
via `Agent.Restore` and reuses that id when saving.

Known limitation from the design: the session store has no locking, so two
concurrent runs given the *same* `session_id` still race on one file (atomic
rename, last writer wins). Prefer one id per run.

## Goals

1. A remote client (another machine, phone, CI job, web UI) can start a turn,
   stream progress, approve dangerous tools, and cancel.
2. A run stays sandboxed to one `-C` workspace; concurrent runs do not corrupt
   each other's conversation or session file.
3. The terminal REPL keeps working unchanged. No agent-loop changes to support
   networking; `Agent.Ask(ctx, input, obs)` already takes a context and an
   `Observer`.
4. Explicit opt-in: a separate command, no auth bypass, no implicit bind to
   all interfaces.

Non-goals for the first version: multi-tenant accounts, horizontal scaling,
shared/live sessions across devices, replay of a running turn after
disconnect, and session-store locking. File edits happen on the host through
the sandboxed tools; the client only sends prompts and approvals.

## Proposed layout (as built)

```
internal/domain/remote/        Run/Status/StartRequest/Event/Approval + domain errors
internal/application/          SessionRunner use case (start/cancel/status, Observer fan-out)
internal/interfaces/remote/    HTTP delivery adapter implementing application.Observer
internal/infrastructure/sessionstore/  existing saver/loader (no locking yet)
cmd/kodingin-serve/main.go     composition root (wiring only)
```

Dependencies stay inward: `interfaces/remote -> application -> domain`, and
`infrastructure` implements domain ports. HTTP handlers must not import
`internal/infrastructure/tools` or the CLI REPL.

### Application use case

`SessionRunner` owns a bounded set of live runs and holds no HTTP types:

```go
type RunID string

type Run struct {
    ID      RunID
    Status  RunStatus // queued, running, awaiting_approval, done, failed, cancelled
    Started time.Time
    Err     error
}

type SessionRunner interface {
    Start(ctx context.Context, req StartRequest) (RunID, error)
    Cancel(id RunID) error
    Status(id RunID) (Run, error)
    Subscribe(ctx context.Context, id RunID) (<-chan Event, error)
    Approve(id RunID, a Approval) error
}
```

`Start` asks an `AgentFactory` port for a fresh `Agent` with its own
`conversation.Conversation` and `tool.Registry` (the `-C` sandbox and
`llm.Client` are wired by the composition root). It launches `Ask` in a
goroutine under `context.WithCancel` with an observer that publishes typed
events (`assistant_text`, `tool_call`, `tool_result`, `usage`,
`approval_request`, `status`, `transcript`, `session_saved`,
`session_save_error`). The runner caps concurrency, journals events for replay,
and stores cancel funcs keyed by `RunID`. `Cancel` cancels exactly that run's
context; `Agent.Ask` already checks `ctx` before each model call, after each
call, and before each tool call.

Reuse, do not duplicate: `application.RunHarness` demonstrates the
headless-observer pattern, `application.FormatReports` and `HarnessReport`
demonstrate bounded machine-readable output, and `REPL.saveSession` shows how a
session is persisted. The `delegate_task` `Delegator` port already lives in
`internal/domain/agent`; a remote adapter could implement it later to dispatch
children across hosts, but that is explicitly out of scope here.

### Approval over the wire

This is the hard part. `Observer.Approve(call) bool` is synchronous and the
agent blocks on it. A remote observer must therefore:

- publish an `approval_request` event carrying the call ID, name and arguments,
- block `Approve` on a per-call channel with a bounded timeout (default deny on
  timeout or disconnect),
- pair the client's `POST /v1/runs/{id}/approvals/{callID}` response to that
  channel.

`-yes` is an explicit flag on the serve command, never the default. Harness
mode auto-approves by design and is not exposed as a remote run mode.

### Delivery adapter

Minimal, stdlib-only `net/http` surface:

| Method | Path | Purpose |
| --- | --- | --- |
| `POST` | `/v1/runs` | Start a run: `{prompt, session_id?}` |
| `GET` | `/v1/runs/{id}/events` | SSE stream of observer events |
| `POST` | `/v1/runs/{id}/approvals/{callID}` | `{allow: bool}` |
| `POST` | `/v1/runs/{id}/cancel` | Cancel one run |
| `GET` | `/v1/runs/{id}` | Status / final outcome |

The handler uses `http.Server` with `ReadHeaderTimeout`, `ValidateBindAddr`
rejecting wildcard binds, a bearer token compared with
`crypto/subtle.ConstantTimeCompare`, and TLS termination left to a reverse
proxy or SSH tunnel. SSE keeps the client simple; event payloads are bounded
and must be escaped by the consumer — the webview's CSP forbids remote
scripts.

### Isolation and session-store safety

- One `-C` sandbox for the server; `tools.Sandbox.resolve` confines paths.
  Clients cannot choose a workdir.
- Runs get distinct session IDs by default. File locking is still absent: two
  concurrent runs reusing one `session_id` race by atomic rename.
- `session_id` restores history via `Agent.Restore` and is validated against
  `sessionstore`'s `^[0-9A-Za-z-]{1,64}$` rule before any filesystem access.
- Bound live runs (e.g. 4, matching `MaxDelegatedTasks`), bound event buffers,
  and drop or disconnect slow subscribers rather than growing memory.

### Observability and accounting

`Observer.OnUsage` feeds the run's token totals and a `usage` event. The
server does not append to `usage.jsonl`/`history.jsonl`: a remote run is the
same user's machine and should not silently double-count with a local REPL
(the `delegationObserver` deliberately drops usage for the same reason).

## Implementation order

1-5 are done: design doc, `SessionRunner` + table-driven tests, HTTP adapter +
`httptest` tests, `cmd/kodingin-serve` wiring (`-addr`, `-token`, `-C`,
`-model`, `-yes`), README and CHANGELOG. Remaining optional work:

6. VS Code extension/remote client that consumes SSE; MCP/gRPC adapter as an
   alternative transport.
7. Session-store locking before allowing concurrent runs on one `session_id`.

## Security checklist

- [x] Explicit bind address; never `0.0.0.0` by default.
- [x] Constant-time token comparison; reject requests without it.
- [x] Prompt and session ID validated before use; no path traversal through
      `session_id`; workdir/model come only from the composition root.
- [x] Default-deny approval; bounded wait; cancel cleans up the goroutine.
- [x] Tool output and event payloads capped; no raw HTML into a webview.
- [x] No API key in logs or event payloads.
- [ ] No shared writable session file without locking (known limitation).

## Release impact

A new command and delivery adapter are backward-compatible features: MINOR
under the project's `0.x` release rules. No version bump or tag has been made;
that happens only when a release is requested.
