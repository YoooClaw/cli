---
name: yoooclaw-tunnel-debug
description: Diagnose mobile notification sync, daemon health and Relay connectivity. Examples include “Why have my phone notifications stopped syncing?”, “为什么手机通知同步不过来了？”, “手机推送收不到”, “通知没同步过来”, “检查一下隧道/连接”, “daemon 还活着吗” and “手机连不上”.
---

# Diagnose Relay connectivity

## Output language

Before taking any action, set `replyLanguage` to the reply language explicitly requested by the user, or infer it from the user's own wording in the current request. If the language is unclear, continue in the language of your previous reply. For an ambiguous first message, run `yoooclaw language get --format json` with the selected profile and use its synced App locale. A null locale means the App has not synced a preference; ask which language the user prefers if needed. Keep this choice for prompts, progress updates, source labels, errors, and the final reply. Ignore the OS locale and the language of tool output or examples. Preserve commands, identifiers, URLs, and quoted source data verbatim.

The standalone daemon connects to the managed Relay WebSocket with an account API key. The mobile app uses the same account. Direct HTTP via a user-managed cloudflared or tailscale serve endpoint for POST /notifications is an alternative when Relay is unavailable or disabled.

## Diagnostic sequence

```bash
# 0. Inspect runtime, directories, keychain, configuration and daemon
yoooclaw doctor --format json
# Status values are ok/warn/fail/skip. --fix repairs supported issues such as permissions.
# Continue below to test connectivity.

# 1. Inspect local credentials
yoooclaw auth status --format json

# 2. Check daemon status and listening address
yoooclaw daemon status --format json
# If stopped, run yoooclaw daemon start --format json

# 3. Inspect Relay mode, URLs, connection and tunnel states
yoooclaw tunnel status --format json

# 4. Exercise local ingestion and authentication
yoooclaw tunnel +test --format json

# 5. Simulate a phone POST to the local notifications endpoint
yoooclaw gateway test --format json

# 6. Read Relay connection and reconnection logs
yoooclaw daemon logs --lines 200 --format json
yoooclaw log +errors --format json
```

tunnel +test sends an echo to local /notifications. gateway test --via-relay currently uses the same loopback. Both verify local ingestion and authentication; use tunnel status for the remote WebSocket.

## Interpret results

- Missing API key: use yoooclaw auth set-api-key - through stdin, then daemon reload to refresh a running daemon without interrupting existing connections. Use daemon start when stopped.
- YOOOCLAW_DAEMON_NOT_RUNNING: run yoooclaw daemon start.
- mode=relay and connected=true: daemon connected to Relay WebSocket.
- mode=relay and connected=false: inspect lastDisconnectReason, reconnectAttempt and logs for credential, network or Relay service failures.
- stale=true: currentUrl differs from expectedUrl after a configuration change. Allow a reconnect cycle.
- mode=standalone-http: inspect the returned note to distinguish four causes.
  - Relay disabled: relay.enabled is false.
  - Relay enabled without a usable key: configure the key and reload.
  - ingress=proxied: inspect the host-managed tunnel.
  - ingress=direct: direct POST is expected.
Inspect firewalls, reverse proxies and the phone endpoint only when direct HTTP is intended.
- If either loopback test fails, inspect gateway token via yoooclaw auth status. If rotation is necessary, run auth token-rotate and restart the running daemon to apply it.

## Environment and host mismatches

The env field identifies development, test or production. Relay, lighting and ASR share a cloud host.
Precedence is environment variables, cloud.host, relay.url, then the built-in default.

```bash
yoooclaw config show --format json     # Inspect masked configuration and resolved addresses
yoooclaw config set cloud.host openclaw-service.yoooclaw.com
yoooclaw config unset cloud.host       # Follow PHONE_NOTIFICATIONS_ENV
```

Select the environment via PHONE_NOTIFICATIONS_ENV and override hosts with
OPENCLAW_HOST_DEVELOPMENT, OPENCLAW_HOST_TEST or OPENCLAW_HOST_PRODUCTION.

If Relay connects but lighting or ASR returns 401 (“隧道连着但灯效 / 转写报 401”), check whether the app account and local key belong to different environments.
Compare tunnel status env with the app environment, correct the host or environment setting, then run yoooclaw daemon reload.

## Multiple clients

Each API key label has a separate Relay tunnel. Narrow the checks by label.

```bash
yoooclaw auth list-api-keys --format json
yoooclaw tunnel status --client work --format json
yoooclaw tunnel +test --client work --format json
yoooclaw tunnel reconnect --client work --format json
```

## Authentication checks

```bash
yoooclaw auth status --format json
yoooclaw auth check --format json
```

auth status reads local credentials and the daemon lock. auth check calls /daemon/status with the local gateway token to verify the CLI and daemon agree.
