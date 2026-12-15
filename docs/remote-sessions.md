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

`Observer.OnUsage` feeds the run's token totals and a `usage` event, and,
when the composition root sets a `UsageRecorder`, appends the call to
`usage.jsonl`. No other process records a remote run's calls, so this counts
each call once. (`delegate_task` children still drop their usage, as in the
CLI.) Started prompts are appended to `history.jsonl` the same way
(`SetHistoryRecorder`), so `/history` and the web client show the same list.

## Web client API

Status: implemented. The web client lives in `internal/interfaces/remote/web/`
(static files embedded with `embed.FS`, served at `/`). This section is its
contract with the server. Everything stays inside the existing rules: one `-C`
sandbox, one bearer token, loopback bind, bounded payloads, and
`interfaces/remote -> application -> domain` dependencies. *Changed* means an
additive field on an existing response, so earlier clients keep working.
Running it on the internet: see [deploy.md](deploy.md).

### Changes to existing runs

**`domain/remote.Run` gains** `Prompt` (first 200 runes, whitespace
collapsed, used as the list title), `SessionID` (the id given at start, else
the one assigned at save), `Finished time.Time`, `PendingApprovals int` and
`FilesChanged int`.
The UI needs these to show a run list and an "awaiting approval" badge.
`Status` stays `running | completed | failed | cancelled`; waiting for
approval is `running` with `pending_approvals > 0`, not a new status, so the
concurrency count in `Start` is unchanged.

**`GET /v1/runs/{id}`** *(changed)*: `runView` adds the fields above:

```json
{
  "id": "9c1f2a7be0d34411",
  "status": "running",
  "started": "2026-12-15T14:02:11Z",
  "finished": null,
  "prompt": "Add a User aggregate with email validation",
  "session_id": "",
  "pending_approvals": 1,
  "files_changed": 2,
  "prompt_tokens": 18210,
  "completion_tokens": 2104
}
```

**`approval_request` event** *(changed)*: add `deadline` (RFC 3339), the
moment `requestApproval`'s timer denies. Clients count down from it instead of
assuming 2 minutes from whenever they connected (a replayed request may be
almost expired). Add a matching `approval_closed` event with
`call.id` and `allow` when it is answered, times out or the run ends, so every
subscriber (phone and laptop) clears the prompt.

**SSE ids** *(changed)*: each event is written as `id: <seq>` then `data:`,
where `seq` is its index in the journal (also in the JSON as `seq`). A client
reconnecting with `Last-Event-ID` gets only later events. An idle stream sends
`: ping` every 20 seconds so proxies and mobile networks keep it open.

**Replay and end of run** *(fixed)*: the replay is written into the
subscriber's channel under the run lock, with the buffer sized to the journal.
Before, a run with more than 64 events dropped the subscriber part-way through
the replay without closing its channel (the stream hung), and live events
could overtake replayed ones. The final `session_saved`, `transcript` and
`status` events are now published before subscribers are closed, so a live
client sees the session id it needs for a follow-up.

**`file_changed` event** *(new)*: `{"file": {"path", "created", "kind"}}`,
once per path the first time a run writes it with `write_file` or `edit_file`.
`kind` is `html | markdown | svg | image | text`.

**Retention** *(fixed)*: finished runs used to stay in memory for the
server's lifetime. Now a finished run is dropped after 1 hour, and at most 32
are kept (oldest `Finished` first). Running runs are never dropped.

### New endpoints

All require `Authorization: Bearer <token>` and return `{"error": "..."}` with
the existing status mapping on failure. List endpoints take `limit` (default
20, max 100) and return newest first.

| Method | Path | Backed by | Purpose |
| --- | --- | --- | --- |
| `GET` | `/v1/runs` | `SessionRunner.List` (new) | Active and retained runs for the Runs screen |
| `GET` | `/v1/sessions` | `session.Repository.List` | Saved sessions to resume |
| `GET` | `/v1/sessions/{id}` | `session.Repository.Load` | One transcript, read-only |
| `GET` | `/v1/history` | `history.Repository.Recent` | Prompt history |
| `GET` | `/v1/usage` | `usage.Repository` + `usage.Summarize` | Token totals |
| `GET` | `/v1/credit` | `credit.Reader` (Helipod) | Balance and spend |
| `GET` | `/v1/info` | composition root | Version, workspace, model, run cap |
| `GET` | `/v1/runs/{id}/files` | `SessionRunner.Changes` | Files the run wrote (artifacts) |
| `GET` | `/v1/runs/{id}/diff?path=` | `SessionRunner.Diff` | One file before the run and now |
| `GET` | `/v1/files?path=` | `tools.Workspace` | Raw file, as a download |
| `POST` | `/v1/previews` | ticket signer | Short-lived URL for a live HTML preview |
| `POST` | `/v1/runs/{id}/auto-approve` | `SessionRunner.SetAutoApprove` | Turn "always allow" on or off for a run's session |
| `GET` | `/preview/{ticket}/{path}` | `tools.Workspace` | Sandboxed preview content (ticket, not token) |
| `GET` | `/` and its files | embedded files | The web client itself |

**`GET /v1/runs?limit=20`**

```json
{
  "max_active": 4,
  "active": 2,
  "runs": [ { "...": "same shape as GET /v1/runs/{id}" } ]
}
```

**`GET /v1/sessions?limit=20`**: every session in the store, not only ones
started remotely, so `/resume` and the phone see the same list. `workdir` lets
the client warn when a session was saved in another workspace (the run would
still execute in this server's `-C`, as `/resume` does locally).

```json
{
  "sessions": [
    {
      "id": "20261215-140211-a3f09c",
      "title": "Add a User aggregate with email validation",
      "workdir": "/home/dev/code/billing-svc",
      "model": "hy4",
      "created": "2026-12-15T14:02:11Z",
      "updated": "2026-12-15T14:05:40Z",
      "turns": 3,
      "same_workdir": true
    }
  ]
}
```

**`GET /v1/sessions/{id}`**: `id` validated with `validSessionID` before any
IO. Returns the fields above plus `messages` (role, content, tool calls),
with each message's content capped at `remoteEventChars` and the whole body
capped at 1 MiB (oldest messages dropped first, `truncated: true` set).
Clients render content as text, never HTML.

**`GET /v1/history?limit=20`**: `history.Repository.Recent` returns oldest
first, so the handler reverses it. Slash commands are already never recorded.

```json
{ "entries": [ { "time": "2026-12-15T14:02:11Z", "workdir": "/home/dev/code/billing-svc", "prompt": "Add a User aggregate…" } ] }
```

**`GET /v1/usage`**: the same windows as `/usage`. `period` is
`today | 7d | 30d`; `daily` feeds the 7-day bar chart.

```json
{
  "periods": [
    { "period": "today", "calls": 41, "prompt_tokens": 380112, "cached_tokens": 240009, "completion_tokens": 31877 }
  ],
  "daily": [ { "date": "2026-12-15", "tokens": 411989 } ],
  "by_model_30d": [
    { "model": "hy4", "calls": 1284, "prompt_tokens": 7900000, "cached_tokens": 5100000, "completion_tokens": 612000 }
  ]
}
```

Remote runs now append their model calls to `usage.jsonl`
(`SessionRunner.SetUsageRecorder`). The earlier rule (see "Observability and
accounting") avoided nothing: no other process records those calls, so the
Usage screen would have left out every run started remotely. Each call is
recorded once, by the process that made it.

**`GET /v1/credit`**: `credit.Reader.Credit`, mapped field for field from
`credit.Report`. Returns `404 {"error":"credit unavailable"}` when
`KODINGIN_HELIPOD_API_KEY` is not configured on the server, so the client can
show "run `/usage-credit login` on the server". The Helipod key is never sent
to, or accepted from, the browser. Cache the result for 60 seconds: it is a
remote call per request otherwise.

### Artifacts

When a run's `write_file` or `edit_file` call starts, the runner snapshots the
target file (up to 1 MiB) through the `WorkspaceFiles` port, once per path. A
successful call records the change and publishes `file_changed`. `Diff`
returns that snapshot and the file as it is now. Content that is not UTF-8, or
that has a NUL byte, is flagged `binary` and left out. At most 500 paths are
tracked per run.

`GET /v1/runs/{id}/diff?path=` returns
`{path, before, after, existed_before, exists, truncated, binary, kind}`;
`404` means the run did not write that path. The client draws a line diff with
word-level highlights, in the same colours as the CLI.

`GET /v1/files?path=` returns any regular file under `-C` (up to 10 MiB) as
`application/octet-stream` with `Content-Disposition: attachment` and
`Content-Security-Policy: sandbox`. The client fetches it with the token and
renders Markdown (its own DOM-building renderer, no HTML parsing), SVG and
images (as `blob:` URLs in `<img>`, where SVG scripts cannot run) or text.

Live HTML previews can't send the token from an iframe, so they use a ticket.
`POST /v1/previews {"path": "site/index.html"}` returns
`{"url": "/preview/<ticket>/site/index.html", "expires": ...}`. The ticket is
an HMAC-SHA256, under a random key held only in this process, over the file's
directory and a 10-minute expiry. It grants reads under that directory and
nothing else, so the page's own CSS, JS and images load. Every
`/preview/` response carries:

```
Content-Security-Policy: sandbox allow-scripts allow-forms allow-modals allow-popups;
  default-src 'none'; script-src 'self' 'unsafe-inline' 'unsafe-eval';
  style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; font-src 'self' data:;
  media-src 'self' data: blob:; connect-src 'none'; form-action 'none';
  base-uri 'none'; frame-ancestors 'self'
```

The client embeds it in `<iframe sandbox="allow-scripts allow-forms
allow-modals allow-popups">`, without `allow-same-origin`. The page therefore
runs in an opaque origin. It can't read the client's storage (where the token
is), can't `fetch` anything, and stays sandboxed if opened in its own tab.
This was checked in Chrome: inline scripts and the sibling stylesheet loaded,
and a `fetch('/v1/info')` from the page was refused.

### Serving the UI

The client (`index.html`, `app.js`, `app.css`, `lib/*.js`, icon, manifest) is
served at `/` *without* the bearer token, because it holds no data. Every
`/v1/*` call still needs the token. `-no-ui` turns the client off, and every
non-`/v1` path then needs the token, as before. Headers on these files:

```
Content-Security-Policy: default-src 'none'; script-src 'self'; style-src 'self';
  img-src 'self' data: blob:; font-src 'self'; connect-src 'self'; frame-src 'self';
  manifest-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'
X-Content-Type-Options: nosniff
Referrer-Policy: no-referrer
X-Frame-Options: DENY
Cache-Control: no-cache
```

No inline scripts or styles are allowed. The client builds all its UI with DOM
calls, sets dynamic sizes through the CSSOM and uses system fonts. Same origin
means no CORS headers are added to `/v1/*`. That is also why sending
same-origin cookies is safe: a cross-site page cannot attach the
`Authorization` header without a CORS preflight, which the server never
grants.

### Authenticating the event stream

The browser's `EventSource` cannot set an `Authorization` header. The client
should read `GET /v1/runs/{id}/events` with `fetch()` and a `ReadableStream`,
which sends the header and works in every current mobile browser, and parse
`id:`/`data:` lines itself. No server change is needed for this. A token in
the query string (`?token=` or a ticket) is rejected because reverse proxies
and browser history log URLs.

### Token storage in the browser

The token is kept in `sessionStorage` by default and in `localStorage` only
when "Remember on this device" is ticked. It is never put in a URL or a
cookie (no cookie means no CSRF surface). The strict CSP above is what keeps
an injected script from reading it, so event and transcript text must only
ever be inserted as text nodes.

### Always allow

The CLI's approval prompt offers `[a]lways`, which stops asking for the rest
of the session. The web client offers the same, scoped to one saved session
rather than the whole server:

- `POST /v1/runs/{id}/approvals/{callID}` with `{"allow": true, "always": true}`
  allows the call, allows any other approval the run is waiting on, and sets
  `auto_approve` on the run. `always` without `allow` is a `400`.
- Follow-up runs started with that run's `session_id` start with
  `auto_approve` on and never send `approval_request`.
- `POST /v1/runs/{id}/auto-approve {"enabled": false}` turns it off for the
  run and its session; `true` turns it on (and releases waiting approvals).
  It returns the run. With `-yes` the server approves everything and refuses
  to turn it off.
- Every change publishes `{"kind": "auto_approve", "allow": <state>}`.

The remembered sessions live only in the server's memory (at most 256), so a
restart asks again. Forgetting a session only ever means being asked again.

### Guard

`Guard` (in `interfaces/remote`) runs before routing, so it covers the UI, the
API and previews:

- **Allowlist:** `-allow-ip` takes CIDRs or single addresses. Anyone else
  gets `403`.
- **Lockout:** 10 failed authentications (a bad token or a bad preview
  ticket) within 10 minutes lock that address out for 15 minutes with `429`
  and `Retry-After`. A success clears the count. The table holds at most
  10,000 addresses.
- **Client address:** `-trust-proxy` takes it from the right-most
  `X-Forwarded-For` entry, and only when the direct peer is loopback.

The composition root refuses tokens shorter than 32 characters.

Tests: `internal/application/session_runner_web_test.go`,
`internal/infrastructure/tools/workspace_test.go`,
`internal/interfaces/remote/web_test.go`.

## Implementation order

1-5 are done: design doc, `SessionRunner` + table-driven tests, HTTP adapter +
`httptest` tests, `cmd/kodingin-serve` wiring (`-addr`, `-token`, `-C`,
`-model`, `-yes`), README and CHANGELOG. Remaining optional work:

6. VS Code extension/remote client that consumes SSE; MCP/gRPC adapter as an
   alternative transport. The mobile web client is done: see "Web client API"
   above.
7. Session-store locking before allowing concurrent runs on one `session_id`.

## Security checklist

- [x] Explicit bind address; never `0.0.0.0` by default.
- [x] Constant-time token comparison; reject requests without it.
- [x] Prompt and session ID validated before use; no path traversal through
      `session_id`; workdir/model come only from the composition root.
- [x] Default-deny approval; bounded wait; cancel cleans up the goroutine.
- [x] Tool output and event payloads capped; no raw HTML into a webview.
- [x] No API key in logs or event payloads.
- [x] Web client: strict CSP, text-only rendering, token only in a header;
      previews sandboxed by ticket and CSP; failed-auth lockout; optional
      IP allowlist; 32-character minimum token.
- [ ] No shared writable session file without locking (known limitation).

## Release impact

A new command and delivery adapter are backward-compatible features: MINOR
under the project's `0.x` release rules. No version bump or tag has been made;
that happens only when a release is requested.
