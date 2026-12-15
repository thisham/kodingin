# Running kodingin-serve online (single owner)

This guide puts `kodingin-serve` and its web client on the internet for **one
person**. Anyone who gets the token can make the agent edit files and run shell
commands on the host as the service user. Treat the token like an SSH key.

The setup:

```
phone / laptop ──HTTPS──▶ Caddy (:443, TLS, HSTS) ──HTTP──▶ kodingin-serve (127.0.0.1:8080)
                                                              └─ -C /srv/kodingin/workspace
```

`kodingin-serve` itself never listens on a public address: it refuses `:8080`
and `0.0.0.0`. TLS is terminated by the proxy on the same host.

If you don't need it on the open internet, prefer a private network
(Tailscale, WireGuard) or an SSH tunnel: `ssh -L 8080:127.0.0.1:8080 host`,
then open `http://127.0.0.1:8080` on the device. Everything below still
applies, but the attack surface is much smaller.

## 1. A dedicated user and workspace

```sh
sudo useradd --system --create-home --home-dir /srv/kodingin --shell /usr/sbin/nologin kodingin
sudo -u kodingin git clone <your repo> /srv/kodingin/workspace
```

Keep the workspace a git repository: every change the agent makes can then be
reviewed and undone with `git diff` / `git checkout`.

## 2. Configuration and token

```sh
sudo -u kodingin mkdir -p /srv/kodingin/.config/kodingin
sudo -u kodingin sh -c 'umask 077; cat > /srv/kodingin/.config/kodingin/env' <<'EOF'
KODINGIN_API_KEY=hel_ai_...
KODINGIN_SERVE_TOKEN=REPLACE_WITH_OUTPUT_OF_openssl_rand_-hex_32
# optional, for the Usage › Helipod credit tab:
# KODINGIN_HELIPOD_API_KEY=hel_...
EOF
openssl rand -hex 32   # paste this as KODINGIN_SERVE_TOKEN
```

The server refuses tokens shorter than 32 characters. 64 hex characters are
recommended. Store the token in your password manager. On a phone, paste it
once and tick "Remember on this device" only on a device that is yours alone.

## 3. systemd service

`/etc/systemd/system/kodingin-serve.service`:

```ini
[Unit]
Description=kodingin remote agent
After=network-online.target

[Service]
User=kodingin
Group=kodingin
EnvironmentFile=/srv/kodingin/.config/kodingin/env
Environment=HOME=/srv/kodingin
ExecStart=/usr/local/bin/kodingin-serve -addr 127.0.0.1:8080 -C /srv/kodingin/workspace -trust-proxy
Restart=on-failure
# Hardening: the agent only needs its home (sessions, usage) and the workspace.
NoNewPrivileges=yes
PrivateTmp=yes
ProtectSystem=strict
ProtectHome=yes
ReadWritePaths=/srv/kodingin
ProtectKernelTunables=yes
ProtectControlGroups=yes
RestrictSUIDSGID=yes
LockPersonality=yes

[Install]
WantedBy=multi-user.target
```

```sh
go build -o kodingin-serve ./cmd/kodingin-serve && sudo install kodingin-serve /usr/local/bin/
sudo systemctl daemon-reload && sudo systemctl enable --now kodingin-serve
journalctl -u kodingin-serve -f
```

Do **not** add `-yes`. Approvals are what keep a leaked prompt or a confused
model from running commands unattended, and the server warns at startup if
`-yes` is set.

`-trust-proxy` makes the lockout and `-allow-ip` see the real client address:
it reads the right-most `X-Forwarded-For` entry, and only when the connection
comes from loopback (Caddy on the same host). Leave it off if nothing proxies
the server.

## 4. Caddy (TLS and headers)

`/etc/caddy/Caddyfile`:

```caddy
agent.example.com {
	encode zstd gzip
	header {
		Strict-Transport-Security "max-age=31536000; includeSubDomains"
		-Server
	}
	reverse_proxy 127.0.0.1:8080 {
		# Event streams: send each event as soon as it is written.
		flush_interval -1
	}
}
```

Caddy obtains and renews the certificate itself. With nginx, also set
`proxy_buffering off;`, `proxy_read_timeout 1h;` and `proxy_http_version 1.1;`
for `/v1/runs/` so event streams are not held back. The server already sends
`X-Accel-Buffering: no` and a keep-alive comment every 20 seconds.

**Do not** add HTTP basic auth in front of it. It uses the same
`Authorization` header as the bearer token, so every API call would fail. If
you want a second factor, use something cookie-based in front of the proxy
(Cloudflare Access, Tailscale Funnel with ACLs, an OAuth proxy). The web
client sets no cookies of its own, but its requests carry same-origin cookies,
so such a proxy's session cookie reaches it.

## 5. Optional: restrict client networks

If you always connect from known networks (home, office, a VPN exit), add
`-allow-ip`:

```
-allow-ip 203.0.113.0/24,2001:db8::/48 -trust-proxy
```

Requests from anywhere else get `403` before the token is checked.

## What protects what

| Threat | Protection |
| --- | --- |
| Guessing the token | 32-character minimum; 10 failures in 10 minutes lock that IP out for 15 minutes (`429`, `Retry-After`) |
| Token theft from the page | Strict CSP (`script-src 'self'`, no inline scripts or styles); agent output and file contents are only ever inserted as text; the token is never put in a URL or cookie |
| A malicious HTML artifact | Previews load from `/preview/<ticket>/…` with a CSP `sandbox` (opaque origin, no `connect-src`, no form posts) inside `<iframe sandbox="allow-scripts">`; the ticket is an HMAC over one directory and expires after 10 minutes; it cannot call `/v1` |
| Reading files outside the workspace | All paths are resolved inside `-C`; workspace reads also refuse symlinks that lead outside it, directories and devices; downloads are capped at 10 MiB |
| Clickjacking, sniffing, referrers | `X-Frame-Options: DENY` (previews: `SAMEORIGIN`), `frame-ancestors`, `nosniff`, `Referrer-Policy: no-referrer` |
| Runaway or unattended actions | Approvals default to deny after 2 minutes, on disconnect and on cancel; at most 4 concurrent runs |
| Plain HTTP on the network | The server only binds a specific address (loopback); TLS and HSTS come from the proxy |

Known limits:

- **One token.** There are no user accounts or per-device tokens. To revoke
  access, change `KODINGIN_SERVE_TOKEN` and restart. Every device then has to
  sign in again.
- **The lockout is in memory.** A restart clears it.
- **Preview links are bearer URLs.** For 10 minutes, anyone holding a
  `/preview/…` link can read files in that one directory. Don't share them.
- **Two runs resuming the same session race** on its file. See
  `docs/remote-sessions.md`.

## Updating

```sh
git pull && go build -o kodingin-serve ./cmd/kodingin-serve
sudo install kodingin-serve /usr/local/bin/ && sudo systemctl restart kodingin-serve
```

The web client is embedded in the binary, so one install updates both. Runs in
progress at restart are cancelled, and their last turn may not be saved: wait
for active runs to finish before restarting.
