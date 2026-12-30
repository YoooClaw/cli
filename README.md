# YoooClaw CLI

English | [简体中文](README.zh-CN.md)

[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](https://opensource.org/licenses/MIT)
[![Go native](https://img.shields.io/badge/native-Go-00ADD8.svg)](https://go.dev/)

yoooclaw is a standalone CLI — **it ships its own background daemon and does not depend on the openclaw client being online** — built for both humans and AI agents. It receives phone notifications locally, manages the Relay tunnel, handles recording ASR and light-effect rule evaluation, exposes unified `--format` output, and ships with an Agent Skill that works out of the box.

Service-oriented command tree, a three-tier command system, Agent-Native.

[Install](#installation--quickstart) · [Agent Skills](#agent-skills) · [Auth](#authentication) · [Commands](#three-tier-command-system) · [Advanced](#advanced-usage) · [Security](#security--risk-notice) · [Contributing](#development--contributing)

## Why yoooclaw?

- **Ships its own daemon** — a local daemon receives notifications, evaluates rules, and connects to Relay, independent of whether the openclaw client is online
- **Agent-Native** — the bundled [Skill](skills/) works out of the box; agents can call `yoooclaw` commands with zero extra config
- **Three-tier command system** — Shortcuts (human/AI friendly) → Service Commands (structured) → Raw API (full coverage), pick the granularity you need
- **Disk-only queries** — notification / voice-input / recording / image / captured web-page queries read directly from `~/.yoooclaw`, no daemon required
- **Unified output contract** — `--format json|pretty|table|ndjson`, success and failure share one channel with predictable structure; local CLI errors return a non-zero exit code, and Raw/daemon HTTP responses should be checked against both `ok` and HTTP status
- **Credential security** — OS keychain storage by default, multi api-key management, gateway token auth for local ingest
- **Native Go binary** — available for macOS, Linux, and Windows

## Capabilities at a Glance

| Domain                    | Capabilities                                                                                             | daemon |
| -------------------------- | ---------------------------------------------------------------------------------------------------------- | ------ |
| 📱 Notification            | Query by time/app/sender/keyword, today/recent summaries, multi-dimension aggregate stats, chunked summarization for large batches | 🟢     |
| 🔄 Sync                     | Scan/iterate unprocessed notifications, fetch details by date, commit batches — feeds memory systems       | 🟢     |
| 🗣️ Voice input              | List/search daily JSONL dictation history, discover recent desktop App IDs/names, inspect optional audio | 🟢     |
| 🎙️ Recording                | Unified queries for YoooClaw Capture and smart-hardware recordings, plus hardware ASR config and events | 🟢     |
| 🖼️ Image                    | List/query images, resolve local paths / thumbnails                                                        | 🟢     |
| 🌐 Web                      | List/search captured web pages, resolve Markdown and storage paths                                         | 🟢     |
| 💡 Light                    | Send light-effect commands to hardware (segment / preset / rule — pick one), or show text on the hardware screen only | 🟡     |
| 📐 Lightrule                | CRUD for persistent "notification → light effect" rules, enable / disable                                  | 🟡     |
| ✅ Todo                     | Query, create, edit, complete / reopen and delete cloud todos                                               | 🟢     |
| 📦 Transfer                 | Migrate notifications, recordings, web pages and more between environments via OSS task IDs or local packages | 🟢/🟡  |
| ⏰ Monitor                  | cron-driven scheduled notification monitoring jobs                                                          | 🟡     |
| 🔌 Tunnel                   | Relay tunnel status, force reconnect, local ingest loopback self-check                                      | 🟡     |
| 🛡️ Gateway                  | Simulate phone-side calls into the daemon, verify local connectivity & auth                                 | 🟢/🟡  |
| 📋 Log                      | daemon log search & error-level filtering                                                                   | 🟢     |
| ⚙️ Infrastructure           | config / profile / auth / daemon / owner / migrate / update / doctor / uninstall                            | 🟢/🔵/🟡  |
| 🧩 Skills                   | Install bundled SKILL.md into the agent's discovery directory                                               | 🟢     |

> daemon legend: 🟢 no daemon needed · 🟡 daemon must be running · 🔵 manages the daemon itself.

## Installation & Quickstart

The native installer provides the `yoooclaw` and `yc` commands. macOS and Linux support x64 and ARM64. Windows uses the x64 binary, including on ARM devices through Windows x64 emulation.

### Windows

Run the following command in PowerShell 5.1 or later. It requires no administrator privileges.

```powershell
irm https://artifact.yoooclaw.com/cli/install.ps1 | iex
```

It installs `yoooclaw.exe` / `yc.exe` under `%LOCALAPPDATA%\YoooClaw\bin` and adds that directory to the current user's PATH. To pin a version or overwrite an existing installation:

```powershell
& ([scriptblock]::Create((irm https://artifact.yoooclaw.com/cli/install.ps1))) -Version 0.19.0 -Force
```

Omit `-Skill` to install only the CLI. Add `-Skill claude` or `-Skill codex` to install Skills. Without `-Edition`, a fresh installation defaults to personal and upgrades keep the current edition. Use `-Edition personal` to switch back to personal. This example installs enterprise Skills for Claude.

```powershell
& ([scriptblock]::Create((irm https://artifact.yoooclaw.com/cli/install.ps1))) -Skill claude -Edition enterprise -Force
```

If a legacy global npm installation is detected, the installer first verifies the new native CLI and then runs `npm uninstall -g @yoooclaw/cli`. Pass `-KeepNpm` to retain it. An npm cleanup failure never rolls back a verified native installation.

Windows stores credentials in plaintext at `~/.yoooclaw/credentials.json`. `yoooclaw doctor` reports this, and the daemon supports graceful shutdown over HTTP.

### macOS / Linux

```bash
# Detect the platform and verify the binary checksum
curl -fsSL https://artifact.yoooclaw.com/cli/install.sh | sh

# Opt in if you want the installer to add its bin directory to your shell PATH
curl -fsSL https://artifact.yoooclaw.com/cli/install.sh \
  | sh -s -- --modify-path

# Pin a version / install directory / force overwrite
curl -fsSL https://artifact.yoooclaw.com/cli/install.sh \
  | sh -s -- --version 0.19.0 --dir ~/bin --force
```

The Unix installer does not modify shell startup files by default; pass `--modify-path` to opt in.
The Windows installer updates the user PATH by default; pass `-NoModifyPath` to opt out.

If a Linux Agent reports `yoooclaw: command not found` while your terminal works, use the absolute path printed by the installer (for example, `/home/admin/.local/bin/yoooclaw --version`). A non-interactive, non-login `bash -c` normally does not read `.profile` / `.bashrc`, so `--modify-path` or reopening a terminal may not fix the Agent's PATH. Add the actual install directory to PATH in the **Agent runner / service startup environment**, then restart that process. For the current Bash session, `export PATH="$HOME/.local/bin:$PATH"` is a temporary fix. Successful binary verification does not mean an already-running Agent can discover the command.

Direct-install supported platforms: `darwin-arm64` / `darwin-x64` / `linux-x64` / `linux-arm64` / `win32-x64`. You can also download manually from [GitHub Releases](https://github.com/YoooClaw/cli/releases?q=cli-v) (verify against the `checksums.txt` in the same release).

### Unattended WUYING cloud desktop installation

The dedicated installer installs the CLI, writes the account API key, initializes the default config, installs Skills for the selected Agent host, and starts the daemon. It prefers login autostart and falls back to a detached daemon when no user service manager is available. `--skill` is required. `--api-key` is optional: omit it on upgrade to preserve existing credentials; supply it for first-time account setup or to replace the key:

For Claude / Codex, the script also writes the absolute CLI path and selected profile into the installed YoooClaw Skills, instructing the Agent to use the full command even when `~/.local/bin` is absent from PATH. Reinstalling updates this configuration; existing Agent sessions must reload Skills or start a new session. Other hosts currently receive an absolute-path reminder only.

```bash
export YOOOCLAW_API_KEY='ock-xxxx'
curl -fsSL https://artifact.yoooclaw.com/cli/install-wuying.sh \
  | sh -s -- --api-key "$YOOOCLAW_API_KEY" --skill claude --env production

# Upgrade to a specific beta without changing credentials
curl -fsSL https://artifact.yoooclaw.com/cli/install-wuying.sh \
  | sh -s -- --skill claude --version 0.12.0-beta.11 --force

# Codex host; replace the binary and refresh installed Skills on reinstall/upgrade
curl -fsSL https://artifact.yoooclaw.com/cli/install-wuying.sh \
  | sh -s -- --api-key "$YOOOCLAW_API_KEY" --skill codex --env development --force
```

**New installations default to personal. Manual and automatic upgrades keep the current edition.** With either shell installer, add `--edition enterprise` after `--skill claude` or `--skill codex` to select enterprise, or `--edition personal` to switch back to personal.

Current CLI releases accept `claude` and `codex` for `--skill`. The value is passed directly to the CLI Skill adapter, so the installer will not need a workflow change when a DeepSeek Harness adapter is added. `--env` accepts `development`, `test`, or `production`; it defaults to `PHONE_NOTIFICATIONS_ENV`, then `production`, and is persisted in the profile for systemd-launched daemons. The live script installs the CLI release that shipped it by default — always a stable one, since prereleases never overwrite the live scripts or the `latest` marker — and also accepts `--version` (the only way to install a prerelease), `--dir`, `--profile`, and `--modify-path`. It never prints the API key and writes it through stdin to the shared `0600` credentials file; reference an environment variable as above to keep the plaintext value out of shell history.

> `yc update check` checks account eligibility and schedules an offered update in the running standalone daemon, no earlier than ten minutes later. `yc update check --check-only` and `yc update self` only query eligibility. `yc update install` starts a detached installer. An API key is required.

### Quickstart (Human Users)

```bash
# 1. Interactive first-run wizard: generates config + gateway token and starts the daemon
yoooclaw config init

# 2. Check auth and environment readiness
yoooclaw auth status
yoooclaw doctor

# 3. Start using it: notification queries read straight from disk, no daemon required
yoooclaw notification +today
```

### Quickstart (AI Agent)

> The steps below are for AI agents; some may need a human to confirm in the terminal. Query commands are disk-only; control commands require the daemon to be running.

```bash
# 1. Initialize via stdin config injection (no interactive prompts), which also starts the daemon
yoooclaw config init --non-interactive --from-file -

# 2. Confirm the daemon is running and the tunnel is connected
yoooclaw daemon status
yoooclaw tunnel status

# 3. Stream notification queries (always based on the latest disk data — don't rely on memory)
yoooclaw notification summary --app WeChat --from 2026-06-01T00:00:00+08:00 --format json

# 4. Install the bundled Skill into the current agent's discovery directory
yoooclaw skills install
```

## Agent Skills

The CLI ships with [built-in Skills](skills/). After installing the CLI, list the Skills in your version and run the install command for the agent you use.

```sh
yoooclaw skills list --agent claude
yoooclaw skills list --edition enterprise                     # Preview without saving
yoooclaw skills install --agent codex                         # Personal on first install
yoooclaw skills install --agent claude --edition enterprise --force
yoooclaw skills install --agent claude --force                # Keep enterprise
yoooclaw skills install --agent claude --edition personal --force
```

Use `yoooclaw skills targets` to see the installation directories. Each directory keeps its own choice in `.yoooclaw-skills.json`. Older installations without this file default to personal even if they include enterprise Skills. Enterprise adds `yoooclaw-share` and `yoooclaw-knowledge`. Choosing personal removes CLI-managed copies of these two Skills. Both editions share the remaining Skills, CLI commands and RPC methods.

When adding a Skill, list its directory name once in [skills/manifest.json](skills/manifest.json). Both editions include `shared`. Use `personal` or `enterprise` for an edition-specific Skill. CI checks for missing, duplicate and unknown entries.

OTA refreshes Claude Skills using the saved edition. After a manual upgrade, rerun the install command for the same target with `--force`, then restart the agent session.

| Skill                           | Description |
| ------------------------------- | ----------- |
| `yoooclaw-media-generate`     | Generates images and videos up to 30 seconds with Python 3; reads `MODEL_PROXY_API_KEY` from `~/.config/yoooclaw/credentials` |
| `yoooclaw-context-query`        | Queries App uploads, saved files, notifications, schedules, locations, health, voice input, recordings, captured pages and synced images across sources |
| `yoooclaw-context-to-memory` | Distills notifications, calendars, locations, health snapshots, and web pages into attributed persistent memory; confirms exact batches after verification |
| `yoooclaw-knowledge`            | Answers questions from your organization's knowledge base, citing sources when useful, through `yoooclaw knowledge` |
| `yoooclaw-voice-hotwords`       | Lists, adds, and removes cloud speech-recognition hotwords |
| `yoooclaw-light`                | Plays one-shot light effects and manages persistent “notification → light effect” rules through the standalone CLI |
| `yoooclaw-todo`                 | Manages personal App todos and queries the selected list or item |
| `yoooclaw-share`                | Sends, forwards and queries enterprise shares, reads text and downloads files |
| `yoooclaw-data-transfer`        | Migrates data via OSS task IDs or local packages (notifications, recordings, web pages, optional audio/images) between environments; packages interoperate with the OpenClaw plugin `ntf transfer` |
| `yoooclaw-tunnel-debug`         | Debugs auth, daemon, ingest, Relay WebSocket, and phone-side synchronization failures (🟡) |

## Authentication

yoooclaw's authentication revolves around two kinds of credentials: **api-key** (account-level, signs phone-side upstream ingest) and **gateway token** (local daemon HTTP auth). Most commands are local checks (🟢); `auth check` performs an end-to-end call to the daemon (🟡).

| Command                             | Description                                                       |
| ------------------------------------ | ------------------------------------------------------------------- |
| `auth set-api-key <key>`             | Set/rotate the account-level default api-key (`-` reads from stdin) |
| `auth add-api-key <key>`             | Add a multi-key api-key entry, optionally with `--label` / `--default` |
| `auth list-api-keys`                 | List api-key entries (keys are automatically masked)                |
| `auth set-default-api-key <label>`   | Switch the default api-key                                          |
| `auth remove-api-key <label>`        | Remove the api-key entry with the given label                       |
| `auth token-rotate`                  | Generate a new gateway token; restart the daemon afterward if it's running |
| `auth status`                        | Show auth status (local check, does not call the daemon)            |
| `auth check`                         | End-to-end auth health check (calls daemon `/daemon/status`)        |

```bash
# Write the default api-key securely from stdin, stored in the OS keychain
echo "ock-xxxx" | yoooclaw auth set-api-key - --keychain

# Multi-device/multi-client: manage multiple api-keys by label
yoooclaw auth add-api-key - --label phone-a --default
yoooclaw auth list-api-keys

# Rotate the gateway token, then restart the daemon so it takes effect
yoooclaw auth token-rotate
yoooclaw daemon restart
```

## Daemon autostart

Initializing the active profile enables per-user login autostart by default
(launchd on macOS, systemd user services on Linux, and Task Scheduler on
Windows) and starts the daemon immediately. It never requires a system service
or administrator privileges.

```bash
yoooclaw daemon autostart status
yoooclaw daemon stop                 # stop for this login; autostart stays enabled
yoooclaw daemon start                # start now; does not change the saved preference
yoooclaw daemon autostart disable    # stop now and opt out of future login starts
yoooclaw daemon autostart enable     # opt in and start now
yoooclaw daemon logs --supervisor    # inspect OS service startup failures

yoooclaw config init --no-start      # enable autostart, but do not start now
yoooclaw config init --no-autostart  # start now without enabling autostart
```

Autostart always follows the active profile. `profile use` transfers a running
daemon to the new profile while preserving a manually stopped state. On Linux,
autostart begins with the user service manager; enabling pre-login boot via
`yoooclaw daemon autostart enable --boot` explicitly enables linger for the current OS user.
`daemon autostart status` reports `linger`, `unitEnabled`, `bootEnabled` and any
`bootWarning`; `doctor` warns when pre-login startup is unavailable. Disabling
autostart does not disable linger, which may be used by other user services.
Upgrades from releases without an autostart preference register the initialized
active profile even if its daemon was stopped during the upgrade. An explicit
`autostart disable` preference and a live Hermes owner are always preserved.

Switching or deleting a profile (`profile use` / `profile delete`) first waits
for the old profile's daemon to actually release the **account-level Relay
consumer lock** before proceeding (so a not-yet-exited old process can't keep
writing production messages into a profile you've switched away from); an
OS-managed autostart service is stopped/started along with it.

### Linux startup and credential reload diagnostics

Run `yoooclaw daemon logs --diagnostics --lines 100` to collect daemon and supervisor
logs, lock/process identity, autostart state, and the Linux service journal for this
boot. Use the installed executable's absolute path if it is absent from PATH.
`service.entry` / `daemon.ready` identify the version, PID, profile and paths;
`status.observed` / `reload.request` explain stale locks and compare systemd state.
`credentials.reload_applied` records credential sources, labels, short SHA-256
fingerprints and tunnel changes without logging keys or tokens. Applying credentials
does not confirm a connection: look for the subsequent `connected` or 401/403 logs.
If no `service.entry` exists, inspect the collected systemd/journal records: an
application cannot log before the OS has launched it.

## Storage ownership: CLI ↔ Hermes plugin

`~/.yoooclaw/profiles/<profile>/writer.lock` guarantees exactly one storage
writer per profile at a time. When the Hermes plugin runs in daemonless mode
it holds this lock, and `daemon start` / `daemon run-foreground` are then
refused with `YOOOCLAW_DAEMON_DISABLED_BY_PLUGIN`. On Windows, if probing the
lock itself fails (e.g. a permission error), the behavior is **fail-closed**:
startup is refused outright with `YOOOCLAW_STORAGE_UNAVAILABLE`, rather than
treating a failed probe as "not held."

```bash
yoooclaw owner activate cli                          # hand ownership from the Hermes plugin to the standalone CLI
yoooclaw owner activate cli --hermes-profile work --no-start
```

`install.sh` / `install.ps1` **preserve ownership as it was before the upgrade**
by default—an upgrade never silently hands it off. Only passing `--activate` /
`-Activate` explicitly (or setting `YOOOCLAW_ACTIVATE_OWNER=cli`) makes it
actively hand ownership to the standalone CLI after install.

## Daemon lifecycle protocol

`yoooclaw daemon` exposes lifecycle metadata so external orchestrators such as
the Hermes plugin can keep the daemon and their websocket connections in the
same generation.

```bash
yoooclaw daemon run-foreground --owner hermes-plugin --generation abc123
yoooclaw daemon stop --owner hermes-plugin --generation abc123 --wait
yoooclaw daemon status --format json
```

`daemon status` includes `pid`, `version`, `executable`, `profile`,
`relay.env`, and a nested lifecycle object:

```json
{
  "ok": true,
  "version": "0.3.0",
  "executable": "/Users/me/.yoooclaw/hermes-plugin/bin/0.3.0/yoooclaw",
  "profile": "test",
  "lifecycle": {
    "owner": "hermes-plugin",
    "generation": "abc123",
    "startedAt": "2026-06-18T10:34:07Z"
  }
}
```

The lifecycle flags are optional; normal human `daemon start`, `stop`, and
`restart` usage remains unchanged. When supplied to `daemon stop`, owner and
generation are checked before the process is terminated.

### Ingress Modes (optional, proxyable daemon connection)

Once the "connection to the phone" is layered, `--ingress` selects the **single** owner, avoiding a double connection / double ingest when the standalone CLI and a host plugin (e.g. hermes-plugin) both try to connect to Relay. Priority order: `--ingress` flag > `YOOOCLAW_INGRESS` env var > `config.ingress.mode`, defaulting to `standalone`.

| Mode | Owner of the phone connection | Relay tunnel | Ingest auth | Outbound events |
| --- | --- | --- | --- | --- |
| `standalone` (default) | the Go daemon's own tunnel | enabled | gateway token / local | pushed back to the phone via Relay |
| `proxied` (embedded in a host plugin) | the host plugin proxies it | **off** | **api-key required** | POSTed back to the host callback URL |
| `direct` (LAN / testing) | the caller POSTs directly | off | api-key / token | discarded (disk write only) |

Under `proxied`, the daemon doesn't connect to the tunnel; it only exposes the ingest API (`POST /notifications` `/recordings`
`/images`, with `Authorization: Bearer <api-key>`) so the host can feed phone data in. Outbound events
(such as `recording.status`) are posted back to the host via `--egress-callback-url`, and the host forwards them to the phone.

```bash
# Embedded in a host: turn off the Go daemon's own tunnel, let the host proxy the connection and receive callback events
yoooclaw daemon run-foreground --ingress proxied \
  --egress-callback-url http://127.0.0.1:8765/yoooclaw/egress \
  --egress-callback-token <token>
```

`daemon status` output now includes an `ingressMode` field. See the full layering design at
[docs/design/ingress-layering.md](docs/design/ingress-layering.md).

## Three-Tier Command System

Ranging from quick shortcuts to fully custom calls, covering everyday operations up to any daemon endpoint:

### 1. Shortcuts

Prefixed with `+`, friendly to both humans and AI, with smart defaults and table output built in.

```bash
yoooclaw notification +today          # Today's notification summary
yoooclaw notification +recent         # Notifications from the last hour
yoooclaw recording +latest            # Details of the most recent recording
yoooclaw recording +today             # Recordings from today's local calendar day
yoooclaw voice +latest                # Most recent saved voice-input item
yoooclaw voice +today                 # Today's saved voice-input history
yoooclaw lightrule +on                # Enable all light-effect rules
yoooclaw tunnel +test                 # Daemon local ingest + auth self-check
yoooclaw log +errors                  # Error-level logs since yesterday
```

Run `yoooclaw <service> --help` to see all shortcuts for a given service.

### 2. Service Commands

`yoooclaw <service> <subcommand> [...flags]` — structured access to each domain's capabilities; see the service list via `yoooclaw --help`.

```bash
yoooclaw notification search --app WeChat --keyword meeting --limit 50
yoooclaw notification stats --dim app --from 2026-05-26
yoooclaw notification summary-job create --from 2026-06-01T00:00:00+08:00 --chunk-size 150  # Chunked summarization for large notification batches: create→next→commit→result
yoooclaw recording list [--source all|mobile_app|capture_app] [--from <ISO_TIME_OR_DATE>] [--to <ISO_TIME_OR_DATE>]
yoooclaw recording setup-asr --mode api --language auto --non-interactive
yoooclaw recording setup-asr --mode api --language zh-TW --non-interactive   # Traditional Chinese / Taiwan hint
yoooclaw recording setup-asr --mode api --language zh-Hant --non-interactive # Traditional Chinese script hint
yoooclaw voice list [--from <ISO_TIME_OR_DATE>] [--to <ISO_TIME_OR_DATE>]
yoooclaw voice apps                                # Deduplicated App IDs/names from the recent 7 days
yoooclaw voice search "project" --app com.microsoft.VSCode
yoooclaw recording list --last-days 7 --format json
yoooclaw notification summary --last-days 7 --format json
yoooclaw voice hotwords list --format json
yoooclaw voice hotwords add "Hermes" "YoooClaw Capture"
yoooclaw voice hotwords delete "Hermes" "YoooClaw Capture"
yoooclaw synced-web-page list [--from <ISO_TIME>] [--to <ISO_TIME>]
yoooclaw synced-web-page search "JavaScript" --limit 20
yoooclaw synced-web-page path <url-hash>
yoooclaw synced-web-page storage-path
yoooclaw todo list --is-done false --format json             # cloud todos
yoooclaw transfer export --via oss --format json              # pack and upload transfer data, returns a taskId
yoooclaw light send --title "Task done" --reason "Build passed"   # show text on the hardware screen only
yoooclaw lightrule create --intent "Flash red when my boss messages me on WeChat"  # Compiled & stored by the cloud service
yoooclaw monitor create daily-standup --schedule "0 9 * * 1-5" --match-rules '{"keyword":"standup"}'
```

`synced-web-page list` filters the index by `capturedAt`: `--from` is
inclusive and `--to` is exclusive. Pass ISO 8601 timestamps with an explicit
timezone.

For ASR language hints, `auto` keeps provider-side detection. Use `zh-TW` for Traditional Chinese in a Taiwan context, or `zh-Hant` when only the Traditional Chinese script preference matters.

An unfiltered `voice list` returns the rolling last 72 hours and includes an explicit notice in JSON. Use `voice list --all` for all saved history. There is no default row-count limit.
`voice apps` defaults to the rolling last seven days, deduplicates by `app_id`, and returns both the
observed `app_id` and `app_name`; use `voice apps --all` for an explicit all-history inventory.
Voice history is read from daily `audio-jsonl/YYYY-MM-DD.jsonl` files; returned IDs are stable
`voice_id` strings and the CLI never falls back to the legacy SQLite database. Recording queries
default to both `YoooClaw Capture` (`capture_app`) and YoooClaw smart hardware (`mobile_app`),
and every result includes its source; `--source smart_hardware` remains an alias for `mobile_app`.
Capture recordings use the gateway-written `voice/recordings/index.json` produced by
`recordings.result.write` as the source of truth; the legacy `voice/recordings-jsonl/`
index is read only as a fallback for recordings not yet migrated, and the gateway entry
wins for the same ID.

> **Upgrade note**: recording query output now uses `mobile_app` instead of `smart_hardware`
> for `source_type`; `mobile_app` is the YoooClaw hardware connected through the App.
> `--source smart_hardware` remains an input alias. Scripts that read JSON should map the old
> value to `mobile_app`.

### 3. Raw API

`yoooclaw api <METHOD> <PATH> [--data ...]` reaches daemon HTTP endpoints directly, covering anything not wrapped by a service command.

```bash
yoooclaw api GET /daemon/status
yoooclaw api POST /images --data @image.json
echo '{"...":"..."}' | yoooclaw api POST /recordings --data -
```

## Advanced Usage

### Global flags

| flag                | Description                                                    |
| -------------------- | ------------------------------------------------------------------ |
| `--profile <name>`   | Switch profile (default: `default`)                                |
| `--format <fmt>`     | `json\|pretty\|table\|ndjson` (defaults to pretty on a TTY, json when piped) |
| `--quiet`             | Suppress progress logs, output only the final result               |
| `--no-color`          | Disable terminal colors                                            |

### Output Formats

```bash
--format json      # Full JSON (default when piped)
--format pretty    # Human-friendly formatted output (default on a TTY)
--format table     # Readable table
--format ndjson    # Newline-delimited JSON, convenient for line-by-line piping
```

### Output Contract

Success and failure share the same channel (stdout) with a predictable structure. Local CLI validation / runtime errors are additionally expressed via a non-zero exit code; Raw HTTP commands like `api` preserve the daemon's original response as much as possible, so scripts should check both `ok` and HTTP status:

```json
{
  "ok": false,
  "error": {
    "code": "YOOOCLAW_DAEMON_NOT_RUNNING",
    "message": "...",
    "hint": "..."
  }
}
```

Error codes share a uniform `YOOOCLAW_*` prefix (see [internal/errs/errors.go](internal/errs/errors.go)).

### Multiple Profiles

`--profile <name>` switches between accounts/devices; data is isolated under `~/.yoooclaw/profiles/<profile>/`.

```bash
yoooclaw profile list
yoooclaw profile create work
yoooclaw --profile work notification +today
```

### Recording & Relay

The standalone daemon uses a Go implementation of recording storage, the state machine, OSS download, and ASR scheduling, and receives the app/cloud's `recordings.result.write` (writing transcripts/summaries, optionally downloading audio) via `RelayClient + RelayDispatcher`.
New-recording payloads should include `recording.created_at` (or top-level `createdAt` / `created_at`); `transcript.generatedAt` is artifact-generation time and is never used as the recording time.
Top-level `durationMillis` is truncated down to integer seconds and stored as numeric `duration_sec`; `duration_display` adds a human-readable unit form such as `16s`, `1m 16s`, or `1h 1m 1s`. After the audio is downloaded, the CLI stores `file_size_display` using the Android `Formatter.formatShortFileSize()`-compatible SI short format; the removed `file_size_bytes` field is not emitted.

```bash
yoooclaw recording events --since 1h --limit 50
yoooclaw recording events --id <recording-id> --watch
```

Audio downloads reuse the Alibaba Cloud OSS Go SDK v2 multipart downloader (8 MiB parts, concurrency 3, Range + ETag validation): a flaky network resumes from the checkpoint within the current download instead of deleting the partial file and starting over; 5 GiB max per audio file, and an existing non-empty local audio file is reused. `recordings.result.write` accepts an optional top-level `ossTaskId` (the upload service's task ID, ≤256 characters, must come with an audio URL; not the ASR task ID in `transcript.source.taskId`): on a 403 the daemon uses the api-key that wrote the recording to fetch a fresh signed URL from the cloud and retries — the api-key is never sent to OSS. `ossTaskId` is stored in the recording index and echoed in the write response, `recording list/status` and `recording.status` events (omitted when absent); a new write without it clears the old value.

Recording config lives under the current profile at `recordings/asr-config.json`. `recording events` merges the `mobile_app` stream at `recordings/state/events.jsonl` and the `capture_app` stream at `voice/recordings/state/events.jsonl`, sorted by event time; every event carries `sourceType`, so merged results stay attributable to their source. Files under `transcripts/` / `summaries/` follow the naming convention `<YYYYMMDDHH>_<title>_<id>.md`, so filename order is chronological (files written before an upgrade keep their old names — no bulk migration). Recordings ingested via `/gateway/recordings.*` are tagged with the `clientLabel` of the api-key that wrote them, and the read side (`recording list/status/events`) is scoped the same way — a client connected over a Relay tunnel or a specific api-key only sees its own recordings, while loopback / gateway-token requests are unrestricted; `synced-web-page` and its endpoints follow the same scoping.

### Sharing through Relay

Use `yc share overview --date today` to group received and sent shares. Organization administrators also see `others` for shares outside those two groups. The inbox uses first delivery time. Sent and organization views use creation time. Totals count each share ID once across all pages. `--limit` (default 20) and `--offset` apply per group. Add `--count-only` to omit items.

Use `yc share list --date today` for incoming enterprise shares, `yc share count --scope sent` for a count, and `yc share get <assetId>` for content. Administrators can run `yc share list --scope organization` or `yc share count --scope organization` for all shares in their organization, including direct shares. Pass `--organization` to `get` and `download` for those results. Use `--scope public` for shares sent to everyone. Use `yc share list --keyword Acme` to search titles, sender names and text messages. File contents are excluded. Use `--recipients` to see the audience without the body. `yc share download <assetId>` returns a verified temporary file path or saves to a new file with `--output`. `yc share status <requestId>` requires the Pixiu agent task lookup endpoint. These commands run without the daemon.

Send an upload with `yc share send --file-name 'quote.pdf' --to-name 'Alex'`, a recording summary with `yc share send --recording-name 'Weekly meeting' --to-name 'Alex'`, or a received share with `yc share reshare --title 'Training guide' --to-name 'Alex'`. The CLI verifies file contents automatically. For duplicate names, choose from the returned matches and repeat with `--pick CODE`. Administrators can review all shares. Use `--scope organization` for administrators alone. Use `--scope all --confirm-all` only after the user has confirmed the content and the entire audience. Local files and recording summaries require the daemon. Only `completed` confirms success. See [sending and retries](skills/yoooclaw-share/references/send.md).

For the App, both shares require an app-generated `requestId` (UUID). Reuse it with the same payload on retry. A new share gets a new ID. Changed parameters return `REQUEST_CONFLICT`. `recordings.share` requires a `recordingId` and a `sourceType` of `mobile_app` or `capture_app`. It sends the indexed text summary. Post to `/api/message/messageBridge/send` with `path` set to `gateway/recordings.share` or `gateway/files.share` and a JSON string in `payload`. Parse `data.body` and check `ok`. Set `shareScope` to `organization` for administrator review, `members` for named recipients, or `all` for the entire organization. Supply a nonempty `shareTo` for `members`. For `organization` and `all`, omitted, null and empty lists are equivalent. Administrators can review all shares. Forward received assets directly through Pixiu.

For `files.share`, the App can pass an optional absolute directory in `payload.artifactPrefix`. This overrides the local setting for one request. For example, `"artifactPrefix": "/srv/outputs"` and `"filePath": "/doc.pdf"` select `/srv/outputs/doc.pdf`. Omit the prefix or pass null or an empty string to use `data.artifactPrefix`. If unset, the daemon uses its OS user's home directory. Relative prefixes fail with `INVALID_PARAMS`. Retry with the same prefix and file path.

To change the local default, run `yc config set data.artifactPrefix /srv/outputs` and restart the daemon with `yc daemon restart`. Restore the default with `yc config unset data.artifactPrefix` and restart. The App can send `/WuyingArtifacts/report.pdf` or the full path including the configured prefix. The prefix is applied once. Use a new UUID for each user-initiated share.

App shares use the API key of the authenticated Relay connection. Local `yc share send` uses the active key. Regular files under the prefix can be shared by path, including hidden files, files in hidden directories, `Context` files and hard links. Symbolic links must resolve within the prefix. Choose the prefix carefully. A filesystem root such as `/` or `D:/` also exposes readable private files on that volume to authenticated sharing requests.

For uploaded records use `yc share send --data-id ID` or `--file-name NAME` with an audience. Both work with private storage and Context. Text records send the saved body directly. Pixiu decides file, text, title and recipient limits. Pass a member ID or phone number with `--to`. Pixiu validates recipients for each operation. Use `--to-name` for names. File downloads can run longer than an hour while data keeps arriving. A five-minute stall ends the transfer.

Retry the same request with the same UUID. The RPC confirms acceptance. Poll `GET /pixiu/app/v1/share-tasks/{requestId}` for the final result. The daemon needs temporary disk space for a private file copy. Multipart retries and STS renewal work within the running task only.

### Health Data Ingest

`POST /health-data` accepts platform-neutral daily snapshots (`schemaVersion: 3`) through existing ingest authentication. `/health` advertises `health-data-daily-v3`. Relay uses `path: "health-data"` and the JSON string as `payload` of `/api/message/messageBridge/send`.

Each day contains `date`, ordinary `items` (`metric/name/value/unit`) and `sleepSessions`. Complete sleep sessions include observed start/end, sleep and stage minutes, awake minutes/count/longest interval, unknown minutes, boundary status, sources and the full ordered stage timeline. Sleep belongs to its **end date** and is never split at midnight. Stage minutes round each interval endpoint to the nearest minute before summing; unknown intervals are neither sleep nor awake. Source selection and the 60-minute session gap are product rules, not a claim to reproduce Apple's private algorithm.

Each supplied date atomically replaces `profiles/<profile>/health-data/YYYY-MM-DD.jsonl`. The first line contains version/date/timezone/update/provider metadata; remaining lines contain ordinary metrics or `type:sleepSession` records with complete sessions. The CLI validates summaries against timelines. Limits: 256 metrics and 32 sessions per day, 4096 segments per session, 4 MiB stored per day. iOS recalculates the latest 30 days with 36 hours of sleep lookback, uploads whole dates in bounded batches, and never treats invisible data as a deletion. Old collection times cannot overwrite newer snapshots.

`GET /assets/health-data` returns date summaries (7 by default, 14 maximum), with `revision` and `segmentCount` instead of full sleep timelines. `GET /assets/health-data/{date}/sleep-sessions/{id}` uses the list revision plus limit/cursor (100 by default, 500 maximum, 256 KiB response cap). Snapshot changes invalidate the detail cursor. Both routes support the read-only messageBridge envelope.

Old v1/v2 uploads are rejected, old stored formats are skipped by asset reads, and historical files are not bulk migrated or deleted. A newly uploaded v3 day replaces that same date. See [the full v3 contract](docs/design/health-sessions-v3.md) and [asset pagination rules](docs/design/assets-read-v1.md).

### Data Transfer

`yoooclaw transfer` moves local data between environments (new computer, reinstall, another profile) as a plaintext package: a single `.tar.gz` file (since 0.12.0, when `--out` ends in `.tar.gz`/`.tgz`) or a package directory (any other path). The package format is the same as the OpenClaw plugin's `ntf transfer` (schema 1), so packages and capability files work in both directions; targets older than CLI 0.12.0 / plugin 1.18.0 only read directories, and `--target-capabilities` refuses a tar.gz export for them with `YOOOCLAW_TRANSFER_ARCHIVE_UNSUPPORTED_BY_TARGET`. Compression is not encryption.

```bash
yoooclaw transfer export --via oss                                 # Upload and return taskId
yoooclaw transfer import --task <taskId>                            # Download and import; server deletes cloud package after 24 hours
yoooclaw transfer import --task <taskId> --dry-run                  # Download and preview only
yoooclaw transfer export --dry-run                                  # Preview scope; no daemon needed
yoooclaw transfer export --out ~/yoooclaw-pkg.tar.gz [--with-audio] [--with-images] [--with-html] [--from <ISO+TZ>] [--to <ISO+TZ>]
yoooclaw transfer capabilities --out caps.json                      # On the target (needs the daemon)
yoooclaw transfer import --file ~/yoooclaw-pkg.tar.gz                # Stage + verify + preview, never merges (archive or directory)
yoooclaw transfer import --local <localTransferId> --plan <planId>   # Execute the previewed plan [--resume]
```

The data-transfer Skill defaults to OSS. Cloud commands use the existing CLI API key (`cli` scope, no extra scope header) and configured cloud environment; source and target keys must belong to the same account. Signed download URLs and STS credentials stay inside the command; users copy only the taskId. Upload and download reuse Alibaba Cloud OSS SDK checkpoints during retries within one invocation. Uploads automatically renew STS credentials via `/file/plugin/refresh` before expiry or after an expired-token error, preserving the original task and multipart checkpoint; no agent-facing refresh command is needed. The server automatically deletes cloud packages 24 hours after upload completion, regardless of import status. The CLI never deletes cloud packages and has no cloud deletion command. Successful imports still clean local staging; PARTIAL/failed imports retain local staging and reports for retry. Migration replies prominently warn: **⚠️ 迁移数据包含大量隐私信息，请妥善保管任务 ID 和数据包，避免向他人分享或泄露。** For interrupted upload confirmation, use `yoooclaw transfer complete --task <taskId> --object-key <objectKey>` from the error instead of creating a new task.

Imports run inside the target daemon, which owns the stores. Existing target records are never overwritten: differing records are reported as `conflict`, and a PARTIAL import keeps its staged package and `report.json` under `<profile>/transfers/`. Imported notifications are tagged `transfer.memoryPolicy="skip-history"` and excluded from `yoooclaw sync` (notification → memory). Memory, credentials and configuration are not transferred.

### AI TODO cloud todos (0.11.0)

`yc todo list|get|create|update|delete` manages cloud todos directly without a daemon. Use `--format json`.

```sh
yc --format json todo list --is-done false
yc --format json todo get 841
yc --format json todo create --title "Meeting" --due-at "2026-09-11T15:00:00+08:00" --is-full-day false
yc --format json todo update 841 --is-done true
yc --format json todo update 841 --is-done false
yc --format json todo delete 841 --confirmed
```

Times are START times: ISO with explicit offsets, all-day dates, or JSON null for undated items. All commands accept `--json-file FILE` (`-` for stdin); field flags cannot be mixed with JSON. CLI list defaults to unfinished across all time; agents supply local day boundaries for natural-language today queries. Creation returns a `requestKey`; replay only the same request with `--request-key KEY` after an unknown outcome. Partial success remains `ok:false` with per-stage outcomes and a nonzero exit code. The `yoooclaw-todo` skill documents user-facing routing and confirmations.

Endpoints share `/api/message/todo/agent/`; API Key and environment use existing configuration. The latest recorded backend rejected undated creation with `910001`; no silent time substitution is performed. See [implementation plan](docs/ai-todo-implementation-plan.md) for the contract and verification.

### Data Directory

`~/.yoooclaw/` (can be overridden with `YOOOCLAW_HOME`, useful for testing / multiple instances). See the layout in [internal/paths/paths.go](internal/paths/paths.go) and the PRD's "Data Model" section.

## Security & Risk Notice

This tool can be invoked by AI agents to automate operations against the local daemon and the phone-side link, which carries inherent risks such as model hallucination, unpredictable execution, and prompt injection. Once authorized, the agent will act within your identity and authorization scope, which may lead to sensitive data exposure or unintended operations — use with caution.

To reduce risk, the tool enables multiple layers of protection by default: the daemon only listens on a local port, local ingest is authenticated via gateway token, credentials are stored in the OS keychain by default, and sensitive fields are masked in terminal output. **We strongly recommend against relaxing these default security settings**; doing so significantly increases risk, and you assume full responsibility for the consequences. Please fully understand the risks involved — using this tool constitutes voluntary acceptance of the associated responsibility.

## Development & Contributing

```bash
go test ./...
go vet ./...
scripts/build-go.sh --current
dist-native/yoooclaw-darwin-arm64 --help
```

Full documentation lives at [yc-docs/src/cli](https://github.com/YoooClaw/yc-docs/tree/master/src/cli). Issues and PRs are welcome; for larger changes, please open an issue to discuss first.

### Source Layout

| File / Directory                                     | Responsibility |
| ------------------------------------------------------ | -------------- |
| [cmd/yc/main.go](cmd/yc/main.go)                        | Go binary entry point |
| [internal/cli/root.go](internal/cli/root.go)            | cobra root, global flags, service command wiring |
| [internal/cli/handler.go](internal/cli/handler.go)      | handler wrapping, output and error rendering |
| [internal/output/output.go](internal/output/output.go)  | unified `--format` serialization |
| [internal/errs/errors.go](internal/errs/errors.go)      | `YOOOCLAW_*` error codes |
| [internal/paths/paths.go](internal/paths/paths.go)      | `~/.yoooclaw/` directory layout resolution |
| [internal/daemon/server.go](internal/daemon/server.go)  | daemon HTTP server, auth, Relay wiring |
| [internal/daemon/server_ingest.go](internal/daemon/server_ingest.go) | notifications / recordings / images ingest |
| [internal/healthdata](internal/healthdata) / [internal/daemon/server_healthdata.go](internal/daemon/server_healthdata.go) | raw health-batch JSONL storage and authenticated ingest |
| [internal/relay/dispatcher.go](internal/relay/dispatcher.go) | in-process dispatch from inbound Relay frames to daemon HTTP/gateway |
| [internal/recording](internal/recording)                | recording OSS download, state machine, ASR, transcript storage |
| [internal/capturerecording](internal/capturerecording)  | read-only daily indexes and artifact checks for YoooClaw Capture recordings |
| [internal/voice](internal/voice)                        | read-only daily JSONL queries for local voice-input history |
| [internal/image](internal/image)                        | image OSS download and indexing |
| [internal/ossdownload](internal/ossdownload)            | resumable OSS multipart downloader shared by recordings and transfer |
| [internal/transfer](internal/transfer) / [internal/transfercloud](internal/transfercloud) | transfer package export / import, and OSS task upload / download |
| [internal/aitodo](internal/aitodo)                      | cloud todo API client and time semantics |
| [internal/light](internal/light)                        | light-effect wire protocol, presets, sender |
| [internal/skills](internal/skills)                      | built-in Skill listing / installation into agent skills directories |

The release workflow builds the native binaries from Go source with `scripts/build-go.sh`. The former TypeScript implementation is available in the Git history.

## License

MIT — see [LICENSE](LICENSE).

### Switch cloud environment

```bash
yc env show
yc env switch test       # production / test / development
```

This updates the selected shared profile without changing API keys or taking
ownership from Hermes. A running Hermes owner blocks this command. A running
CLI daemon must support the activity check; requests and background recording
downloads defer the switch. An offline profile is saved without starting a daemon.
Conflicting environment overrides and custom Relay URLs are not silently replaced.
CLI and Hermes still inherit the shared environment when ownership changes.

### Rollout updates (new in this branch; unreleased)

```sh
yc update check
yc update install
yc update install --version 0.13.0
```

Standalone daemons check after about one minute and then every four hours. Background installation waits for ten minutes without recording activity and no recording downloads or writes; eligibility and activity are checked again before replacement. Disabling `autoUpdate.enabled` retains checks, reporting and manual installation but disables background installation. Restart the daemon after changing this setting.

On Linux, updates launched from the managed daemon run in a separate transient user service (`yoooclaw-update-<updateId>`). Stopping the daemon therefore does not stop its installer. If the independent service cannot start, the daemon remains running; its service configuration and autostart preference are not changed.

For WUYING reinstalls, a broken old CLI no longer has to successfully execute `daemon autostart disable`: the installer can stop the matching standard user service directly and check that the runtime locks are free before replacing it. An occupied runtime lock, a different service executable, or an inaccessible service manager still blocks replacement. Existing credentials and user data are retained. Older clients affected by the update-worker bug need one installation through the official installer after this fix is released; publishing a newer artifact alone does not repair their running updater.


Only standalone binaries registered by the official native installer are replaced. Hermes embedded/shared binaries and npm installations are excluded. Updates retain environment, credentials and autostart settings. Claude skills are refreshed when detected, retaining Wuying command bindings. Manual installation works with an offline daemon and still requires rollout eligibility.

`started` means the installer was launched, not that the new version is active. Activation requires a running, connected new daemon; offline installs await its next startup. Phase logs and terminal results share an `updateId`; queues retry for up to seven days and redact errors before persistence. Official scripts report phases when the existing CLI supports reporting; a first install or older CLI cannot report those earlier phases.

### Disable automatic updates for custom builds

Before modifying the source or using a custom build, disable automatic updates to prevent an official release from replacing it. Run these commands for the profile you use:

```sh
yc config set autoUpdate.enabled false
yc daemon restart
```

The setting is read at daemon startup, without periodic reloading. If the daemon is stopped, the next start picks it up. Add `--profile <name>` for a non-default profile. To restore automatic updates, set it to `true` and restart the daemon.

Manual checks report `scheduled` and `notBefore`. Scheduling requires a running matching standalone daemon and enabled auto-update; manual checks clear the four-hour failure cooldown and preserve any pending ten-minute deadline. Recording activity can postpone installation. The daemon consumes the request on its 30-second tick; installation rechecks rollout eligibility. `--check-only` does not cancel an existing schedule.

## System reminders

`POST /reminders` accepts complete iOS system-reminder snapshots, including completed and undated items. The CLI maintains per-source current mirrors in JSONL with a compact `index.json`; `state.json` tracks accepted collection times.

`GET /assets/reminders` provides filtered, revision-bound pagination (50 default, 100 maximum, 256 KiB response cap); `GET /assets/reminders/{recordId}` returns full details. Both support the existing read-only messageBridge envelope. Agents use `yoooclaw reminders list/get` against the same daemon API. See [the V1 protocol](docs/design/reminders-v1.md) for fields, storage, consistency and query semantics.

### Arbitrary user files (`yc data`)

Save immutable raw bytes without parsing, execution, rendering, or automatic cloud upload:

```sh
yc data put ./report.pdf --title 'Quarterly report' --tag finance
cat notes.md | yc data put - --name notes.md --mime text/markdown --tag meeting
yc data put --text 'Release decision' --source agent --meta '{"project":"demo"}'
yc data list --source harness-records --format json
yc data list --tag finance --type pdf --format json
yc data show OBJECT_ID
yc data get OBJECT_ID --out ./copy.pdf
yc data path OBJECT_ID
yc data cat OBJECT_ID > ./original-bytes
yc data usage
yc data gc --dry-run
yc data rm OBJECT_ID --yes
yc data gc
```

`put`, `rm`, and `gc` require an already-running daemon (`yc daemon start`); reads work offline. `get` requires a new output path; `cat` refuses binary terminal output unless `--force`. Each write creates a new UUID object; SHA-256 blobs deduplicate. `--idempotency-key` retries return the same object for the same bytes and conflict for different bytes, scoped to client identity. `--meta` accepts a JSON object or `@file`; `--max-bytes` adds a client-side limit.

All enabled profiles, including `test` and `prod`, share the same `~/Context` files with Thread. Each profile retains its own metadata. Wuying desktops enable this automatically. The active key can list and share ordinary files recursively, including hidden files and file links that resolve inside Context. With multiple keys, new App writes stay in each account's private store. Other keys can only access their own private records. Set `data.contextRecords` in the profile to override host detection.

On Linux, [`yc data migrate-context`](docs/design/data-records-context-migration.md) manually moves historical App uploads into `~/Context`, shared across profiles. It requires a running daemon with one account and Context enabled. Upgrades and restarts never start migration. Rerun to resume or retry. Existing UUIDs still work for unchanged files.

List filters: `--type`, repeatable `--tag` (AND), `--source`, `--client`, `--from`, `--to`, `--query`, `--limit` (positive page size), `--cursor`. Time bounds are inclusive RFC3339 (date-only means midnight UTC). On a bound desktop, the default list combines private saves and Context files. Search matches metadata and up to 2 KiB of preview. With `--source harness-records`, search App records by title, attachment name or text message body. App pages default to 50 records and return at most 50. Local lists accept larger limits. Both may end a page near 2 MiB. Follow `nextCursor` with unchanged filters.

Configuration defaults: `data.maxObjectBytes=33554432` (32 MiB; hard ceiling 64 MiB), `data.maxInlineBytes=524288` (512 KiB), `data.quotaBytes=1073741824` (1 GiB), `data.retentionDays=null`. Positive retention days expire by creation time at startup and writes. Quota/usage count physical deduplicated blobs, including unreferenced blobs until GC. Direct HTTP accepts raw `POST /data` with metadata query parameters and optional `Idempotency-Key`; list/show/download/delete use `GET /data`, `GET /data/{id}`, `GET|HEAD /data/{id}/content`, `DELETE /data/{id}`. Owner-only `POST /data/gc?dryRun=true` handles cleanup. Relay `data.write` (`POST /gateway/data.write`) accepts metadata plus `contentBase64`; raw `/data` routes remain unavailable over Relay; the bounded record API provides history and content reads. Downloads always use attachment/octet-stream, nosniff, sandbox CSP and no-store.

Gateway/local writes use `clientLabel=local`; API keys/Relay see only their own label plus shared legacy objects. Private saves are stored under `<profile>/data/` with directory/file permissions 0700/0600, **without encryption: do not store highly sensitive secrets**. Data is excluded from sync, memory, and transfer. `daemon status` reports usage and capability `data`; `doctor` checks directory access and index validity. See [file queries](skills/yoooclaw-context-query/references/data.md).

For larger files already uploaded through the existing OSS upload flow, use asynchronous **OSS import**:

```sh
yc data import --oss-task-id EXISTING_OSS_TASK --size 104857600 --sha256 SHA256 \
  --name recording.m4a --tag meeting --idempotency-key upload-123 --format json
yc data import-status IMPORT_TASK_ID --format json
yc data import-retry IMPORT_TASK_ID --format json
```

Alternatively supply `--url 'https://BUCKET.oss-REGION.aliyuncs.com/object?...'`; an optional `--oss-task-id` enables URL refresh. Size and SHA-256 are required. Acceptance returns a task ID; only `state=succeeded` confirms a saved object (`objectId`). Import requests/status/retries also work through Relay `data.import`, `data.import.status`, `data.import.retry`; the separate `data.content` method provides bounded content reads. Downloads reuse the existing OSS range/checkpoint downloader, recover interrupted jobs after daemon restart, and enforce client isolation and final size/hash checks. `data.maxImportBytes` defaults to **1 GiB** (configurable up to 5 GiB), independent of the direct-upload limit; profile quota still applies. Existing OSS upload policies/TTL remain in effect; daemon does not delete source objects. See the [request contract and recovery details](docs/design/data-oss-import.md).

### Browser records and file transfer

The daemon exposes bounded, client-scoped Relay history, metadata, content ranges and receipt lookup. Arbitrary files can use resumable chunked uploads without a new platform uploader; small records retain `data.write` and existing OSS uploads retain `data.import`. See the [record and file-transfer API](docs/design/data-records-relay.md) for discovery, request examples, limits and recovery semantics.
