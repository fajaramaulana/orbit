# ◎ orbit

**Interactive Go TUI & 5-phase autonomous engineering loop wrapping official agent CLIs (`agy`, `claude`, `codex`, `gemini`) — with zero repo clutter.**

[![CI](https://img.shields.io/github/actions/workflow/status/fajaramaulana/orbit/ci.yml?branch=main&label=CI)](.github/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/fajaramaulana/orbit?sort=semver)](https://github.com/fajaramaulana/orbit/releases)
[![Go Version](https://img.shields.io/github/go-mod/go-version/fajaramaulana/orbit)](go.mod)
[![License: MIT](https://img.shields.io/github/license/fajaramaulana/orbit)](LICENSE)
![Clean-ToS](https://img.shields.io/badge/Clean--ToS-Official%20Agent%20CLIs-2ea44f)

[Why orbit?](#why-orbit) · [How It Works](#how-it-works) · [Quick Start](#60-second-quick-start) · [Core Features](#core-features) · [Workflow Recipes](#workflow-recipes) · [Reference](#reference)

---

## Why orbit?

| Pillar | What `orbit` Guarantees |
|---|---|
| **100% Official CLI Wrapper (Clean-ToS)** | Every AI turn runs strictly through official installed agent CLIs (`agy`, `claude`, `codex`, `gemini`) via `exec.LookPath` and each provider's own auth. Never extracts or reuses OAuth tokens across providers; CI enforces zero `net/http` or private API imports. |
| **Zero Repo Clutter** | Never creates `.orbit/` or config files inside your repositories. Prompts are embedded (`//go:embed`); config lives in `~/.config/orbit/`, sessions and telemetry live in `~/.local/share/orbit/`. |
| **Never Auto-Commits or Auto-Pushes** | Git history stays under your control. Non-destructive pre-iteration git snapshots let you `/rewind` an iteration or selectively `/revert` a single file at any time. |
| **5-Phase Disciplined Loop** | Separates read-only discovery, planning, and independent review from code edits and zero-AI-quota local verification — with safety guardrails, watchdog escalation, and lifecycle hooks. |

---

## How It Works

### 5-Phase Autonomous Engineering Loop

```mermaid
flowchart LR
    D["1. DISCOVERY (Read-only Interview)"] --> P["2. PLAN (SPEC.md + PLAN.md)"]
    P --> G{"Approval Gate (y/r/c or Auto)"}
    G -- "revise" --> P
    G -- "approve" --> C["3. CODE (Heavy/Fast Escalation)"]
    C --> PG{"Post-Turn Git Guard"}
    PG -- "protected path reverted" --> C
    PG -- "clean (+ post_code)" --> V["4. VERIFY (Local 0-Quota + pre_verify)"]
    V -- "FAIL (watchdog at 2x/3x)" --> C
    V -- "PASS" --> R["5. REVIEW (Independent Gate)"]
    R -- "REQUEST_CHANGES" --> C
    R -- "APPROVE" --> DONE(["DONE + on_done Hook"])
    C -- "max_iter / watchdog pause" --> FAIL(["PAUSED / MAX_ITER + on_fail Hook"])
```

- **Pre-Iteration Snapshots & Post-Turn Git Guard:** Before each `CODE` turn, `orbit` captures a git snapshot. If the coder modifies any `protected_paths`, the Post-Turn Git Guard auto-reverts the file and fails verification; otherwise `post_code` runs before `VERIFY`.
- **Smart Escalation & Watchdog:** Starts on fast/heavy escalation (`heavy_chain` / `fast_chain`). Identical verifier failures `2x` in a row trigger structured compaction + strongest model escalation; `3x` pauses the loop and triggers `on_fail`.
- **Context Auto-Compact:** When estimated context reaches `auto_compact_pct` (default `75%`), `orbit` writes `COMPACT.md` and resets the coder conversation cleanly with a handoff.

### Terminal UI Preview

```text
      · · ───●─ · ·
   ╱                 ╲
 ╱                     ╲
│         ( ◉ )         │
 ╲                     ╱
   ╲                 ╱
      · · ───── · ·
               _     _ _
    ___  _ __ | |__ (_) |_
   / _ \| '__|| '_ \| | __|
  | (_) | |   | |_) | | |_
   \___/|_|   |_.__/|_|\__|

 ◎ orbit │ IDLE · DISCOVERY · PLAN · CODE · VERIFY · REVIEW    Stream Plan ● Diff
──────────────────────────────────────────────────────────────────────────────────
  ◆ Plan: 2/4 • Add rate-limit middleware

  ▸ edit_file internal/api/ratelimit.go (+48 -6)
  [verify] gofmt · go vet · golangci-lint · go test            PASS (0 AI quota)
  ✓ Independent Reviewer: VERDICT: APPROVE

  🤖 ⠋ research · gemini-3.8-flash-medium ▸ grep (00:04)
╭─ LOOP ⠋ coder · gemini-4-neon-high ────────────────────────────────────────────╮
│ ❯ Type a task, /command, @context, or !bash...                                 │
╰─ Shift+Tab mode · / cmd · @ ctx · ! bash · F5 retry · Ctrl+F search · Ctrl+O ──╯
 ● running ❯ ◆ gemini-4-neon-high ❯ 📁 ~/api ⎇ main ~2 ❯ iter 2/5 ❯ ctx 38% ▰▰▱▱▱
```

---

## 60-Second Quick Start

### Prerequisites

- **At least one supported official agent CLI** installed and signed in: **Antigravity (`agy`)**, **Claude Code (`claude`)**, **OpenAI Codex (`codex`)**, or **Gemini CLI (`gemini`)**. When `provider` is unset, `orbit` auto-detects the first available binary in `$PATH` (`agy → claude → codex → gemini`), or you can select one explicitly with `--provider`, `ORBIT_PROVIDER`, or `/provider`.
- **Modern Terminal (Recommended for Copy/Paste)** — use a terminal with OSC 52 & bracketed-paste support (e.g., **Ghostty**, **Kitty**, **WezTerm**, **Alacritty**, **iTerm2**, **Windows Terminal**, **foot**, or **VS Code** integrated terminal) so mouse drag-select, `/copy`, `Alt+C`, and `Ctrl+V` work seamlessly (especially over SSH). On Linux, install `wl-clipboard` (Wayland) or `xclip`/`xsel` (X11) for local clipboard & image paste; in `tmux`, enable `set -g set-clipboard on` (and `allow-passthrough on` for tmux 3.3+). If your terminal ignores OSC 52 (e.g., macOS Terminal.app), press `Alt+M` or hold `Shift+drag` for native selection.
- **Git** (recommended for `/diff`, `/rewind`, `/revert`, Post-Turn Git Guard, monorepo change detection, and `/worktree`; outside a git repository, `orbit` runs gracefully with git-dependent features skipped)
- *(No Go toolchain required for prebuilt binaries, `install.sh`, or `.deb`/`.rpm` packages — Go 1.24+ is only needed if building from source.)*

### Install

#### Ubuntu / Linux (No Go Required)

**One-line installer** (downloads the latest prebuilt binary from GitHub Releases, verifies SHA-256 `checksums.txt`, and installs to `~/.local/bin/orbit`; override with `ORBIT_INSTALL_DIR=/usr/local/bin` or `ORBIT_VERSION=v0.9.2`):

```bash
curl -fsSL https://raw.githubusercontent.com/fajaramaulana/orbit/main/install.sh | sh
```

If `~/.local/bin` is not in your `PATH`:

```bash
echo 'export PATH="$HOME/.local/bin:$PATH"' >> ~/.bashrc
source ~/.bashrc
```

**Or install via native package (`.deb` / `.rpm` / `.apk`)** from [GitHub Releases](https://github.com/fajaramaulana/orbit/releases) (replace `0.9.2` with the latest version and `amd64` with `arm64` on ARM64):

```bash
# Ubuntu / Debian / Pop!_OS
curl -fsSLO https://github.com/fajaramaulana/orbit/releases/download/v0.9.2/orbit_0.9.2_linux_amd64.deb
sudo apt install ./orbit_0.9.2_linux_amd64.deb

# Fedora / RHEL
curl -fsSLO https://github.com/fajaramaulana/orbit/releases/download/v0.9.2/orbit_0.9.2_linux_amd64.rpm
sudo dnf install ./orbit_0.9.2_linux_amd64.rpm
```

#### macOS / Apple (Apple Silicon & Intel, No Go Required)

**One-line installer** (auto-detects `darwin` `arm64` / `amd64`, verifies SHA-256 `checksums.txt`, and installs to `~/.local/bin/orbit`):

```bash
curl -fsSL https://raw.githubusercontent.com/fajaramaulana/orbit/main/install.sh | sh
```

If `~/.local/bin` is not in your `PATH`, add it to `~/.zshrc`:

```bash
echo 'export PATH="$HOME/.local/bin:$PATH"' >> ~/.zshrc
source ~/.zshrc
```

*(Alternatively, download `orbit_<version>_darwin_arm64.tar.gz` for Apple Silicon or `orbit_<version>_darwin_amd64.tar.gz` for Intel from [GitHub Releases](https://github.com/fajaramaulana/orbit/releases), extract it, and move `orbit` into `/usr/local/bin` or `~/.local/bin`.)*

#### Windows

Prebuilt release binaries target Linux and macOS. On Windows, choose one of the following:

- **WSL2 (Recommended):** Install [WSL2](https://learn.microsoft.com/windows/wsl/install) with Ubuntu, ensure at least one supported CLI (`agy`, `claude`, `codex`, or `gemini`) is available inside WSL2, and run the **Ubuntu / Linux** one-line installer above.
- **Native PowerShell (Go 1.24+ Required):** Install [Go 1.24+](https://go.dev/dl/) and run in **Windows Terminal** (PowerShell):

  ```powershell
  go install github.com/fajaramaulana/orbit/cmd/orbit@latest
  ```

  Ensure `%USERPROFILE%\go\bin` (from `go env GOPATH`) is in your `PATH` and your chosen agent CLI (`agy`, `claude`, `codex`, or `gemini`) is accessible from PowerShell.

#### Go Install & Build From Source (Go 1.24+)

```bash
# Install directly with Go
go install github.com/fajaramaulana/orbit/cmd/orbit@latest
```

```bash
# Or build from source (Linux / macOS)
git clone https://github.com/fajaramaulana/orbit.git
cd orbit
make install
export PATH="$HOME/.local/bin:$PATH"
```

### Verify & Launch

```bash
orbit --version
orbit doctor
cd /path/to/your/repo
orbit
```

---

## Core Features

| Area | Highlights |
|---|---|
| **`omp`-Style Full-Screen TUI** | Top phase strip, `Stream` / `Plan` / `Diff` tabs, Welcome Card, bordered prompt box with embedded mode & `role · model`, and powerline footer (folder, branch, `+staged ~mod ?untracked`, worktree badge, live subagents, pins, token savings, context bar). |
| **5-Phase Loop & Goal Wizard** | Interactive `DISCOVERY → PLAN → CODE → VERIFY → REVIEW`, 5-step `/guided-goal` (`/gg`) contract wizard (`GOAL.md`), watchdog (`2x` escalate / `3x` pause), and `85%` auto-compact. |
| **Interactive Diff & Selective Revert** | Browse changed files in the `Diff` tab (`↑`/`↓` or `j`/`k`) and revert a single file with `r`/`x` (with `y`/`n` confirm), or run `/revert <path>` with fuzzy changed-file autocomplete. |
| **Safety Guardrails** | Global and per-repo `protected_paths` (glob + `**`) and `blocked_commands` injected into prompts, checked against `PLAN.md` (blocking auto-approve on violation), and enforced by the Post-Turn Git Guard. |
| **Lifecycle Hooks** | Shell hooks on `pre_verify`, `post_code`, `on_done`, and `on_fail` (2-minute timeout, `ORBIT_*` env vars). Non-zero `pre_verify` fails verification with the hook output. |
| **Headless CI Runner (`orbit run`)** | Non-interactive `direct` / `ask` / `loop` modes, non-TTY stdin pipes (up to `512 KiB`), `--output json` (progress on stderr, single JSON object on stdout), and deterministic exit codes `0`–`3`. |
| **Pluggable Agent Providers** | Auto-detects `agy`, `claude`, `codex`, or `gemini` from `$PATH` (or select via `--provider` / `/provider`). Adapts model defaults, `/effort`, permission modes, `/mcp`, and session resume gracefully to each provider's `Capabilities()`. |
| **Environment Diagnostics (`orbit doctor`)** | 10-check preflight covering `config.toml`, `provider_binary` & `provider_auth`, configured model chains, `git`, `$EDITOR`, clipboard/notify tools, git repo status, verifier, and local rules (`--json`, exit `1` on `[FAIL]`). |
| **Monorepo Verifier (0 AI Quota)** | Auto-detects Go, Rust, Laravel, PHP, Node (`npm`/`pnpm`/`yarn`/`bun`), Python, and `Makefile`. In multi-module repos (`go.mod`, `package.json`, `composer.json`, `pyproject.toml`), verifies only modules touched in `git diff`. |
| **Live Subagents & Fan-Out** | Spawn dedicated `research`, `review`, or `coder` subagents (`/subagent`) or concurrent read-only workers (`/parallel t1 ;; t2`) with a live status strip above the editor (`/agents`). |
| **Token Optimization & Telemetry** | RTK-style CLI output compressor (`/compress` / `/rtk`), Caveman output mode (`/caveman`), reasoning effort (`/effort`), per-role/model telemetry (`/stats`, `orbit stats`), and cross-repo browser (`orbit sessions`). |
| **Context & Extensions** | Smart mentions (`@file`, `@diff`, `@staged`, `@verify`), `/pin`, `/remember` per-repo rules, inline shell (`!cmd` attaches to context, `!!cmd` stays local), `/mcp`, `/worktree`, and `herdr`/`tmux` status JSON. |

---

## Workflow Recipes

### 1. Interactive Autonomous Loop & Selective Revert

Start a scoped goal in the TUI, inspect the plan and diff, and undo a single unwanted file without losing the rest of the iteration:

```bash
cd /path/to/your/repo
orbit
```

Inside `orbit`:

```text
/guided-goal Add JWT refresh token rotation with unit tests
```

1. Answer the discovery questions (or press `Alt+1`..`Alt+5` on quick-reply options, then `/done` when ready).
2. Press `Tab` to review `GOAL.md`, `SPEC.md`, and `PLAN.md` in the **Plan** tab (`Ctrl+G` opens `PLAN.md` in `$EDITOR`), then press `y` to approve or `r` to revise.
3. Switch to the **Diff** tab (`Tab`) to inspect changes. Use `↑`/`↓` (`j`/`k`) and press `r` or `x` to revert one file, run `/revert path/to/file`, or roll back the entire iteration with `/rewind`.

### 2. Headless CI / Automation Pipeline

Pipe git diffs or logs over non-TTY stdin (up to `512 KiB`) and parse a single machine-readable JSON object from `stdout` (all streaming progress goes to `stderr`):

```bash
# Pipe a diff into read-only ASK mode
git diff main | orbit run -mode ask "Summarize breaking changes and migration risks"

# Autonomous fix loop with custom verifier and JSON output
orbit run -mode loop -max-iter 6 -verify "go test ./..." --output json \
  "Fix failing tests in internal/auth" | jq .
```

`HeadlessResult` JSON schema (`--output json`):

```json
{
  "status": "success",
  "session_id": "20261201-143000-ab12",
  "iterations": 2,
  "tokens": 18420,
  "files_changed": ["internal/auth/handler.go"],
  "verify_passed": true,
  "verdict": "APPROVE",
  "summary": "...",
  "error": ""
}
```

> `error` is omitted (`omitempty`) on clean runs.

Deterministic exit codes:

| Exit Code | Constant | Meaning |
|---|---|---|
| `0` | `ExitOK` | Success / `VERDICT: APPROVE` |
| `1` | `ExitError` | CLI/runtime error, interrupted, or cancelled |
| `2` | `ExitUnverified` | `max_iter` reached, verification failed, or not approved |
| `3` | `ExitRateLimited` | Rate-limited or paused (e.g. watchdog pause) |

### 3. Safety Guardrails & Lifecycle Hooks

Keep sensitive paths untouchable and wire project-specific shell hooks in `~/.config/orbit/config.toml` — without adding any files to the repo:

```toml
# Global safety guardrails (merged with per-repo rules)
protected_paths = [".env", ".env.*", "secrets/**"]
blocked_commands = ["rm -rf /", "DROP TABLE", "terraform apply", "kubectl delete"]

# Global lifecycle hooks (2-minute timeout per hook)
# Exported env vars: ORBIT_SESSION_ID, ORBIT_REPO, ORBIT_STATUS, ORBIT_ITERATION, ORBIT_GOAL
[hooks]
pre_verify = "./scripts/check-migrations.sh"
post_code = "echo \"coded iter $ORBIT_ITERATION in $ORBIT_REPO\""
on_done = "notify-send 'orbit done' \"$ORBIT_GOAL\""
on_fail = "echo \"failed ($ORBIT_STATUS) in $ORBIT_REPO\""

# Per-repo overrides (matched by working directory or git root)
[repos."/path/to/my-monorepo"]
verify_cmd = "make lint ;; make test"
protected_paths = ["infra/prod/**"]
blocked_commands = ["helm uninstall"]

[repos."/path/to/my-monorepo".hooks]
pre_verify = "go generate ./..."
```

- `protected_paths` and `blocked_commands` merge global + per-repo lists; per-repo `[repos."...".hooks]` overrides matching global hook events.
- Any non-zero exit from `pre_verify` fails the verification gate and feeds the hook output back to the coder.

### 4. Monorepo & Token Optimization

In multi-module repositories containing nested `go.mod`, `package.json`, `composer.json`, or `pyproject.toml` manifests (scanned up to depth 4), `orbit` inspects `git diff` and runs verifiers **only for changed sub-modules**. If a root config file changes (`Makefile`, `go.work`, `turbo.json`, `.github/*`, etc.) or you run outside git, it falls back to root verification cleanly.

Pair monorepo verification with the token optimization stack:

```text
/caveman full       # ~60% fewer prose output tokens (code, diffs & paths stay verbatim)
/compress on        # alias /rtk — strips ANSI, collapses passing test noise & dedups lines
/effort medium      # sets reasoning effort (when supported by active provider)
/stats              # inspect per-role/model token breakdown + estimated RTK & Caveman savings
```

Check cross-session savings from the terminal anytime:

```bash
orbit stats --json | jq '.global'
```

### 5. Telegram Bridge (Remote Control & Approvals)

Monitor `orbit` state transitions, reply to Discovery questions, approve `PLAN.md` via inline buttons, and send prompts from Telegram — using `curl` long-polling (`getUpdates`, no webhook/public IP required, zero `net/http` imports).

1. **Create a Telegram Bot:** Message `@BotFather` on Telegram, run `/newbot`, and copy the bot token.
2. **Configure `orbit`:** Add `[telegram]` to `~/.config/orbit/config.toml` (or export `ORBIT_TELEGRAM_TOKEN`):

```toml
[telegram]
enabled = true
token = "123456789:AAH..."
allowed_chat_ids = [] # leave empty to pair once via /pair <code>
poll_timeout_sec = 25
```

> Or use the environment variable without editing `config.toml`:
> ```bash
> export ORBIT_TELEGRAM_TOKEN="123456789:AAH..."
> ```

3. **Launch & Pair (`allowed_chat_ids`):**
   - Start `orbit` (or `orbit run ...`). When `allowed_chat_ids` is empty, `orbit` prints a one-time pairing code (valid for 5 minutes), e.g.:
     ```text
     📱 Telegram bridge aktif (allowed_chat_ids kosong) — kirim /pair A1B2C3 ke bot Anda.
     ```
   - Send `/pair A1B2C3` to your bot in Telegram. `orbit` saves your `chat_id` into `~/.config/orbit/config.toml` and ignores all other chats.
   - In the TUI, you can inspect or test the bridge anytime:
     ```text
     /telegram status    # show active status, allowed_chat_ids, or active pair code
     /telegram test      # send a test ping to all allowed_chat_ids
     /telegram pair      # generate a new one-time /pair code (5-minute TTL)
     ```
4. **Control `orbit` from Telegram:**
   - **Send prompts / replies:** Send plain text when `orbit` is idle (starts a task/prompt) or during `DISCOVERY` (answers the interviewer).
   - **Approve / Cancel `PLAN.md`:** When `orbit` reaches `PLAN` approval, Telegram receives inline buttons (`✅ Approve` / `❌ Cancel`), or you can reply with revision feedback.
   - **Bot commands:** `/status` (state, phase, iter, model, tokens), `/stop` (interrupt active run), `/done` (finish `DISCOVERY` → `SPEC` + `PLAN`), `/help`.

### 6. Multi-Provider Setup (`agy`, `claude`, `codex`, `gemini`)

`orbit` auto-detects the first available CLI in `$PATH` in order `agy → claude → codex → gemini`. You can pin a provider via `provider` in `~/.config/orbit/config.toml`, `--provider <name>`, `ORBIT_PROVIDER`, or `/provider <name>` inside the TUI.

#### Step-by-Step Setup

1. **Antigravity (`agy`)**
   - Install and sign in with the Antigravity CLI, then verify:
     ```bash
     agy --version
     agy models
     ```
   - Binary search order: `ORBIT_PROVIDER_BIN` / `ORBIT_AGY_BIN` → `$PATH` → `~/.gemini/bin/agy`, `~/.local/bin/agy`, `/usr/local/bin/agy`.
   - Recommended `~/.config/orbit/config.toml`:
     ```toml
     provider = "agy"
     heavy_model = "gemini-4-neon-high"
     fast_model = "gemini-helium-medium"
     heavy_chain = ["gemini-4-neon-high", "gemini-helium-high", "gemini-4-neon-xhigh"]
     fast_chain = ["gemini-helium-medium", "gemini-helium-low", "gemini-4-carbon-medium"]
     ```

2. **Claude Code (`claude`)**
   - Install and authenticate Claude Code, then verify:
     ```bash
     claude --version
     orbit doctor -provider claude
     ```
   - Binary search order: `ORBIT_PROVIDER_BIN` / `ORBIT_CLAUDE_BIN` → `$PATH` → `~/.local/bin/claude`, `~/.claude/local/claude`, `/usr/local/bin/claude`.
   - Mode mapping: `accept-edits` → `--permission-mode acceptEdits`, `auto` → `--permission-mode bypassPermissions`, `plan` → `--permission-mode plan`.
   - Recommended `~/.config/orbit/config.toml`:
     ```toml
     provider = "claude"
     heavy_model = "claude-opus-4-6"
     fast_model = "claude-sonnet-4-6"
     heavy_chain = ["claude-opus-4-6", "claude-sonnet-4-6"]
     fast_chain = ["claude-sonnet-4-6", "claude-haiku-4-5"]
     ```

3. **OpenAI Codex (`codex`)**
   - Install and authenticate Codex CLI, then verify:
     ```bash
     codex --version
     orbit doctor -provider codex
     ```
   - Binary search order: `ORBIT_PROVIDER_BIN` / `ORBIT_CODEX_BIN` → `$PATH` → `~/.local/bin/codex`, `/usr/local/bin/codex`.
   - Sandbox & mode mapping: `plan` → `--sandbox read-only`; `skip_permissions = true` → `--dangerously-bypass-approvals-and-sandbox`; `accept-edits` / `auto` → `--sandbox workspace-write`. Effort is passed as `-c model_reasoning_effort=<level>`.
   - Recommended `~/.config/orbit/config.toml`:
     ```toml
     provider = "codex"
     heavy_model = "gpt-5.4"
     fast_model = "gpt-5.4-mini"
     heavy_chain = ["gpt-5.4", "o3"]
     fast_chain = ["gpt-5.4-mini", "o4-mini"]
     ```

4. **Gemini CLI (`gemini`)**
   - Install and authenticate Gemini CLI, then verify:
     ```bash
     gemini --version
     orbit doctor -provider gemini
     ```
   - Binary search order: `ORBIT_PROVIDER_BIN` / `ORBIT_GEMINI_BIN` → `$PATH` → `~/.local/bin/gemini`, `/usr/local/bin/gemini`.
   - Permission flag: `skip_permissions = true` passes `--yolo`.
   - Recommended `~/.config/orbit/config.toml`:
     ```toml
     provider = "gemini"
     heavy_model = "gemini-2.5-pro"
     fast_model = "gemini-2.5-flash"
     heavy_chain = ["gemini-2.5-pro", "gemini-2.5-flash"]
     fast_chain = ["gemini-2.5-flash", "gemini-2.5-flash-lite"]
     ```

#### Provider Compatibility & Limitations

| Provider | Effort | Modes (`accept-edits` / `plan`) | Session Resume | Live `ListModels` | MCP (`/mcp`) | Subagents | Self-Update | Print Timeout | Notes / Limitations |
|---|---|---|---|---|---|---|---|---|---|
| **`agy`** | Yes (`--effort`) | Yes (`--mode`) | Yes (`--conversation`) | Yes (`agy models`) | Yes | Yes | Yes | Yes (`--print-timeout`) | `--effort` is auto-omitted for models with built-in effort suffix (`-low`, `-medium`, `-high`, `-xhigh`, `-max`) |
| **`claude`** | Yes (`--effort`) | Yes (`--permission-mode`) | Yes (`--resume`) | Built-in list | Yes | Yes | No | No | Built-in model list includes `claude-opus-4-6`, `claude-sonnet-4-6`, `claude-haiku-4-5`, and `opus` / `sonnet` / `haiku` aliases |
| **`codex`** | Yes (`-c model_reasoning_effort=...`) | Yes (`--sandbox`) | No | Built-in list | Yes | No | No | No | No session resume (`reset_every` / `--conversation` not used); `add` with HTTP headers/env falls back to `~/.codex/config.toml` |
| **`gemini`** | No | No | Yes (`--resume`) | Built-in list | No | No | No | No | No `/effort`, `/mode`, subagents, or `/mcp` via `orbit`; uses `--yolo` when `skip_permissions = true` |

### 7. MCP (Model Context Protocol) Guide

`orbit` integrates with each provider's MCP configuration via `/mcp` in the TUI (available for `agy`, `claude`, and `codex`).

#### Commands

```text
/mcp                                              # list servers & open interactive picker
/mcp list                                         # list configured MCP servers
/mcp add [-e KEY=VAL] [-H "K: V"] [-t stdio|http] <name> <cmd|url> [args...]
/mcp add-json <json>                              # import {"mcpServers": {...}} payload
/mcp enable <name>                                # enable a configured server
/mcp disable <name>                               # disable a configured server
/mcp remove <name>                                # remove a configured server
```

#### Examples

```bash
# Add a stdio MCP server (Docker) with environment secret
/mcp add -e JIRA_API_TOKEN=xxx mcp-atlassian -- docker run -i --rm -e JIRA_API_TOKEN ghcr.io/sooperset/mcp-atlassian:latest

# Add a remote HTTP MCP server with auth header
/mcp add -t http -H "Authorization: Bearer xxx" docs https://example.com/mcp

# Bulk-import standard mcpServers JSON
/mcp add-json {"mcpServers":{"mcp-atlassian":{"command":"docker","args":["run","-i","--rm","-e","JIRA_URL","ghcr.io/sooperset/mcp-atlassian:latest"],"env":{"JIRA_URL":"https://example.atlassian.net"}}}}
```

#### How Config Fallback & Secret Masking Work

- `orbit` invokes `<provider> mcp ...` (15-second timeout) first.
- For `add` / `add-json`, if the provider CLI rejects a flag/subcommand or cannot represent all fields (for example `disabled: true`, or Codex HTTP `headers` / `env`), `orbit` automatically writes the entry to the provider's native config file:
  - `agy`: `~/.gemini/config/mcp_config.json` (`mcpServers` JSON)
  - `claude`: `~/.claude.json` (`mcpServers` JSON)
  - `codex`: `~/.codex/config.toml` (`[mcp_servers.<name>]` TOML)
  - `gemini`: Not supported via `orbit` (`/mcp` returns an unsupported-provider error).
- Secret values passed via `-e`, `-H`, or `add-json` `env` / `headers` are masked (`***`) in TUI logs and error messages.

### 8. Troubleshooting (Provider CLI & MCP)

| Symptom | Cause & Fix |
|---|---|
| `no supported agent CLI found in PATH` | Install `agy`, `claude`, `codex`, or `gemini`, add its bin directory to `$PATH`, or set `provider_bin` in `config.toml` / `ORBIT_PROVIDER_BIN` / `ORBIT_<PROVIDER>_BIN`. Run `orbit doctor` to verify. |
| `orbit doctor` `[FAIL]` on `provider_auth` | Sign in or refresh credentials in the native CLI (`agy`, `claude`, `codex`, or `gemini`), then re-run `orbit doctor -provider <name>`. |
| `agy` rejects `--effort` with model error | Use `/effort auto` (empty `effort = ""` in `config.toml`) so `orbit` omits `--effort` when the selected model already ends in `-low`, `-medium`, `-high`, `-xhigh`, or `-max`. |
| `gemini provider does not support mcp subcommand` | `gemini` has `MCP: false` in `orbit`. Switch to `agy`, `claude`, or `codex`, or manage Gemini CLI MCP config directly outside `orbit`. |
| `/mcp add` fails on malformed existing config | Check syntax in `~/.gemini/config/mcp_config.json` (`agy`), `~/.claude.json` (`claude`), or `~/.codex/config.toml` (`codex`); config fallback parses existing files before updating. |
| `/mcp` times out after 15s | Verify the target CLI responds to `<provider> mcp list` directly in your shell without interactive prompts. |

---

## Reference

<details>
<summary><strong>CLI Subcommands & Flags</strong></summary>

### `orbit` — Interactive TUI

```text
orbit [flags] [initial task prompt]
```

| Flag | Default | Description |
|---|---|---|
| `-dir <path>` | current dir | Working directory |
| `-provider <name>` | auto-detect | Agent CLI provider (`agy` \| `claude` \| `codex` \| `gemini`) |
| `-model-heavy <id>` (`-heavy`) | config | Override heavy model ID |
| `-model-fast <id>` (`-fast`) | config | Override fast model ID |
| `-max-iter <n>` | `5` (config) | Override max loop iterations |
| `-resume <session-id>` | `""` | Resume a saved session on startup |
| `-version` | `false` | Print `orbit` version and exit |

### `orbit run` — Headless / CI Runner

```text
orbit run [flags] [prompt]
cat context.txt | orbit run [flags] [prompt]
```

> Non-TTY stdin is read up to `512 KiB` and appended as `# STDIN CONTEXT` (or used as the prompt if no positional prompt is given).

| Flag | Default | Description |
|---|---|---|
| `-dir <path>` | current dir | Working directory |
| `-provider <name>` | auto-detect | Agent CLI provider (`agy` \| `claude` \| `codex` \| `gemini`) |
| `-mode <mode>` | `direct` | Execution mode: `direct` \| `ask` \| `loop` |
| `-output <fmt>` | `text` | Output format: `text` \| `json` |
| `-model-heavy <id>` (`-heavy`) | config | Override heavy model ID |
| `-model-fast <id>` (`-fast`) | config | Override fast model ID |
| `-max-iter <n>` | config | Override `max_iter` |
| `-caveman <level>` | config | Override Caveman level (`off` \| `lite` \| `full` \| `ultra`) |
| `-effort <level>` | config | Override reasoning effort (`auto` \| `low` \| `medium` \| `high` \| `xhigh` \| `max`, when supported) |
| `-verify <cmd>` | auto | Custom verification command (or `skip`) |
| `-auto-approve` | `true` | Auto-approve `PLAN.md` in headless `loop` mode |

### `orbit doctor` — Environment & Config Diagnostics

```text
orbit doctor [--json] [-dir <path>] [-provider <name>]
```

Runs 10 checks (`config`, `provider_binary`, `provider_auth`, `models`, `git`, `editor`, `optional_utils`, `git_repo`, `verifier`, `local_rules`). Exits `0` when zero `[FAIL]` checks occur, `1` otherwise.

### `orbit stats` — Token & Cost Telemetry

```text
orbit stats [--json] [-dir <path>] [-session <id>]
```

Displays per-role and per-model call counts, input/output/thinking/total tokens, duration, and RTK/Caveman savings for the latest (or specified) session plus global totals from `~/.local/share/orbit/stats.json`.

### `orbit sessions` — Cross-Repo Session Browser

```text
orbit sessions [--json] [filter query]
```

Scans `~/.local/share/orbit/sessions/*/*` across all repositories, filters by repo path, session ID, status, or goal, and prints copy-pasteable resume commands.

</details>

<details>
<summary><strong>Configuration (<code>~/.config/orbit/config.toml</code>) & Environment Variables</strong></summary>

### TOML Keys & Built-In Defaults

| Key | Default | Description |
|---|---|---|
| `provider` | `""` | Active agent CLI provider (`agy` \| `claude` \| `codex` \| `gemini`; empty = auto-detect from `$PATH`) |
| `provider_bin` | `""` | Custom path to the active provider binary (empty = auto-detect via `ORBIT_PROVIDER_BIN` / `$PATH`) |
| `agy_bin` | `""` | Legacy/agy-specific binary path override (fallback when `provider_bin` is unset) |
| `heavy_model` | `"gemini-4-neon-high"` | Primary heavy model for interviewer, planner, reviewer, and escalated coder |
| `fast_model` | `"gemini-3.8-flash-medium"` | Primary fast model for routine coder iterations and `/quick` |
| `heavy_chain` | `["gemini-4-neon-high", "claude-opus-5-5-high", "gemini-4-argon-high"]` | Fallback chain for heavy roles |
| `fast_chain` | `["gemini-3.8-flash-medium", "gemini-3.8-flash-high", "gemini-4-carbon-medium"]` | Fallback chain for fast roles |
| `max_iter` | `5` | Maximum autonomous `CODE → VERIFY → REVIEW` iterations per run |
| `iter_delay_sec` | `5` | Pause (seconds) between consecutive loop iterations |
| `print_timeout` | `"20m"` | Per-turn timeout duration for the active agent CLI |
| `coder_mode` | `"accept-edits"` | Permission mode for coder turns (when supported by provider) |
| `readonly_mode` | `""` | Optional permission mode override for read-only turns |
| `reset_every` | `3` | Start a fresh coder conversation every N iterations |
| `skip_permissions` | `true` | Pass skip-permissions flag to the active agent CLI |
| `notifications` | `true` | Desktop / terminal notifications (OSC 9, BEL, `notify-send`, `osascript`) |
| `context_window` | `200000` | Token budget used for the context meter and auto-compact threshold |
| `auto_compact_pct` | `85` | Context percentage that triggers automatic `COMPACT.md` handoff |
| `caveman` | `"full"` | Output compression level: `off` \| `lite` \| `full` \| `ultra` |
| `token_compress` | `true` | Enable RTK-style CLI output compression before entering AI context |
| `effort` | `""` | Reasoning effort level (`""`/auto, `low`, `medium`, `high`, `xhigh`, `max`; omitted if unsupported by provider) |
| `protected_paths` | `[".env", ".env.*", "secrets/**"]` | Glob patterns protected from coder edits (auto-reverted by Git Guard) |
| `blocked_commands` | `["rm -rf /", "DROP TABLE", "terraform apply", "kubectl delete"]` | Shell commands forbidden in prompts and flagged in `PLAN.md` |
| `[hooks]` | `{}` | Global shell hooks: `pre_verify`, `post_code`, `on_done`, `on_fail` |
| `[telegram]` | `{enabled = false}` | Telegram Bot API bridge (`enabled`, `token`, `allowed_chat_ids`, `poll_timeout_sec`) |
| `[repos."<path>"]` | `{}` | Per-repo overrides: `verify_cmd`, `protected_paths`, `blocked_commands`, `[repos."<path>".hooks]` |

### Environment Variables

| Variable | Effect |
|---|---|
| `ORBIT_CONFIG` | Override path to `config.toml` |
| `ORBIT_HOME` | Override base directory for both data (`DataDir`) and `config.toml` (when `ORBIT_CONFIG` is unset) |
| `XDG_CONFIG_HOME` | XDG base for `orbit/config.toml` (default `~/.config/orbit/config.toml`) |
| `XDG_DATA_HOME` | XDG base for `orbit/` data directory (default `~/.local/share/orbit`) |
| `ORBIT_PROVIDER` | Override active agent CLI provider (`agy` \| `claude` \| `codex` \| `gemini`) |
| `ORBIT_PROVIDER_BIN` | Override active provider binary path |
| `ORBIT_AGY_BIN` | Override `agy` binary path (legacy/agy-specific) |
| `ORBIT_CLAUDE_BIN` | Override `claude` binary path |
| `ORBIT_CODEX_BIN` | Override `codex` binary path |
| `ORBIT_GEMINI_BIN` | Override `gemini` binary path |
| `ORBIT_HEAVY` | Override `heavy_model` |
| `ORBIT_FAST` | Override `fast_model` |
| `ORBIT_MAX_ITER` | Override `max_iter` (positive integer) |
| `ORBIT_VERIFY` | Override local verifier command(s), separated by `;;` or newlines |
| `ORBIT_SKIP_PERMISSIONS` | Set to `1` to force `skip_permissions = true` |
| `ORBIT_NO_GLOBAL_RULES` | Set to `1` to disable auto-loading local user rules |
| `ORBIT_TELEGRAM_TOKEN` | Set Telegram Bot token and auto-enable the Telegram bridge |
| `VISUAL` / `EDITOR` | External editor used by `Ctrl+G` and `/remember edit` (fallback `vi`/`nano`) |
| `TMUX` | Auto-detected to wrap OSC 52 clipboard and OSC 9 notifications in tmux passthrough |

</details>

<details>
<summary><strong>Slash Commands Reference</strong></summary>

### Built-In Commands

| Category | Command | Aliases | Description |
|---|---|---|---|
| **Session** | `/new` | — | Start a new task/session and clear the viewport |
| **Session** | `/clear` | — | Clear the active viewport without deleting the session |
| **Session** | `/resume [id]` | — | Resume a paused or rate-limited session (opens picker if omitted) |
| **Session** | `/tree` | — | Visual session hierarchy picker (`parent -> fork`) |
| **Session** | `/fork [name]` | — | Duplicate the active session into a new fork |
| **Session** | `/rewind [iter]` | — | Restore working tree to a pre-iteration git snapshot |
| **Session** | `/revert <path>` | — | Revert a single changed file to snapshot/`HEAD` (picker if no arg, fuzzy popup while typing) |
| **Session** | `/rename <name>` | — | Assign a friendly name to the active session |
| **Session** | `/export [path.md]` | — | Export session summary to Markdown |
| **Session** | `/quit` | `/exit`, `/q` | Exit cleanly (stops active agent process group) |
| **Execution** | `/guided-goal [obj]` | `/gg` | 5-step Guided Goal wizard (`GOAL.md`, DoD, scope, verifier, budget, auto-approve) |
| **Execution** | `/goal [obj\|status\|edit]` | — | View/edit active `GOAL.md` contract or launch a quick Guided Goal |
| **Execution** | `/done` | — | Finish `DISCOVERY` phase and generate `SPEC.md` + `PLAN.md` |
| **Execution** | `/mode [loop\|direct\|ask]` | — | Switch or cycle execution mode (`LOOP` / `DIRECT` / `ASK`) |
| **Execution** | `/quick <prompt>` | `/q!` | One-shot fast turn outside the 5-phase loop |
| **Execution** | `/steer <instruction>` | — | Immediate steer: interrupt active turn and apply correction |
| **Execution** | `/subagent [role] [--model m] <task>` | `/sa` | Run a dedicated subagent (`research` \| `review` \| `coder`) with live telemetry |
| **Execution** | `/parallel <t1> ;; <t2>` | `/par` | Fan out multiple concurrent read-only subagents |
| **Execution** | `/agents` | — | Show active and recent agents/subagents with models, tools, and tokens |
| **Execution** | `/provider [name]` | — | Switch active agent CLI provider (`agy` \| `claude` \| `codex` \| `gemini`, or open picker) |
| **Execution** | `/model [heavy] [fast]` | `/models` | Switch heavy/fast model pair (or open provider model picker) |
| **Context** | `/context` | — | Token breakdown, active model, pinned files, conventions, and artifact sizes |
| **Context** | `/compact [focus]` | — | Compact context manually with a structured handoff (`COMPACT.md`) |
| **Context** | `/pin [file]` | — | Pin a file so it is always included in turns and subagents |
| **Context** | `/unpin [file\|all]` | — | Unpin file(s) from active context |
| **Context** | `/copy [code\|all]` | — | Copy last code block or full response (`Alt+C`, or mouse drag-select + release) |
| **Execution** | `/retry` | — | Retry last turn or iteration (`F5`, including on `ERROR` or `PAUSED`) |
| **Context** | `/plan` | — | Switch to `Plan` tab (`GOAL.md` / `SPEC.md` / `PLAN.md`) |
| **Context** | `/diff` | — | Switch to live `Diff` tab |
| **Context** | `/stream` | — | Switch back to `Stream` tab |
| **Context** | `/verify` | — | Run local formatter, linter, and unit tests on demand |
| **Optimization** | `/caveman [off\|lite\|full\|ultra]` | — | Set or cycle Caveman terse output mode (persisted to `config.toml`) |
| **Optimization** | `/compress [on\|off]` | `/rtk` | Toggle RTK-style CLI output compression before entering AI context |
| **Optimization** | `/effort [auto\|low\|medium\|high\|xhigh\|max]` | — | Set reasoning effort (when supported by active provider; auto-omitted for models with built-in effort suffix) |
| **Optimization** | `/economy [on\|off]` | — | Toggle economy mode (fast model for interview, ask, iter-1, and small verified diffs) |
| **Extensions** | `/mcp [list\|add\|remove\|enable\|disable]` | — | Manage MCP servers (when supported by active provider) |
| **Extensions** | `/telegram [status\|test\|pair]` | — | Inspect Telegram bridge, send test ping, or generate one-time `/pair` code |
| **Extensions** | `/remember [rule\|edit\|clear]` | `/rule` | Manage persistent per-repo correction rules (stored outside repo) |
| **Extensions** | `/worktree [list\|add\|remove]` | `/wt` | List, create, or remove git worktrees |
| **System** | `/stats` | — | Show session & global token/call/duration telemetry + RTK/Caveman savings |
| **System** | `/commands` | — | List all built-in and custom slash commands |
| **System** | `/config` | — | Show `config.toml` path and active settings summary |
| **System** | `/reload` | — | Reload `config.toml`, repo conventions, and custom commands without restarting |
| **System** | `/status` | — | Show runtime status and `herdr` status file path |
| **System** | `/hotkeys` | — | Display keyboard shortcuts table |
| **System** | `/help` | `/h`, `/?` | Display full command and mode help |

### Custom Slash Commands

Drop Markdown prompt templates in `~/.config/orbit/commands/<name>.md` (supports `$ARGUMENTS`, `$1`, and optional frontmatter for `description`, `mode`, and `model`), then run `/reload`.

</details>

<details>
<summary><strong>Keyboard Shortcuts</strong></summary>

| Shortcut | Action |
|---|---|
| `Enter` | Send prompt, run selected popup item, or queue follow-up while agent is busy |
| `Alt+Enter` / `Shift+Enter` / `Ctrl+J` | Insert newline in the prompt editor |
| `Shift+Tab` | Cycle execution mode (`LOOP` → `DIRECT` → `ASK`) |
| `Tab` | Accept autocomplete (`/`, `@file`, `/revert`, discovery option) or cycle tabs (`Stream` → `Plan` → `Diff`) |
| `↑` / `↓` | Browse prompt history or navigate active popup / discovery options |
| `↑` / `↓` (`k` / `j`) in `Diff` tab | Select changed file when prompt is empty |
| `r` / `x` in `Diff` tab | Revert selected changed file to snapshot/`HEAD` (with `y`/`n` confirmation) |
| `Alt+1` .. `Alt+5` | Quick-pick numbered discovery option during `DISCOVERY` |
| `Alt+S` | Immediate steer: interrupt running turn and apply correction from input |
| `Ctrl+R` | Reverse fuzzy search prompt history |
| `Ctrl+F` | Search inside the active viewport (`Stream`, `Plan`, or `Diff`) |
| `Ctrl+G` | Open `$EDITOR` for prompt, or edit `PLAN.md` while on `Plan` / approval gate |
| `Ctrl+V` / `Ctrl+Shift+V` | Paste clipboard PNG image (saved to session `attachments/` as `@path`) or single/multi-line text safely |
| `Mouse drag` | Select viewport text with live highlight and auto-copy clean text (clipboard + OSC 52) on release |
| `Alt+C` | Copy last code block / AI response to clipboard (`/copy`) |
| `Alt+M` | Toggle mouse capture on/off (in-TUI drag-select vs native terminal selection) |
| `F5` | Retry last turn or iteration (including on `ERROR` or `PAUSED`) |
| `Ctrl+O` | Expand / collapse tool and verifier output details |
| `PgUp` / `PgDn` | Scroll viewport up / down |
| `Ctrl+Home` / `Ctrl+End` | Jump to top / bottom of active viewport |
| `Ctrl+C` | Dismiss popup/modal, stop running agent process group, or exit cleanly when idle |
| `!cmd` / `!!cmd` | Run inline shell (`!cmd` attaches output to next prompt; `!!cmd` displays locally only) |

</details>

<details>
<summary><strong>Storage Paths & Auto-Loaded Rules</strong></summary>

### Out-of-Repo Storage Layout (XDG Compliant)

| Purpose | Default Path |
|---|---|
| Global configuration | `~/.config/orbit/config.toml` |
| Custom slash commands | `~/.config/orbit/commands/*.md` |
| Global Orbit rules | `~/.config/orbit/rules/global.md` and `global-*.md` |
| Per-repo `/remember` rules | `~/.config/orbit/rules/<repo-hash>.md` |
| Sessions & artifacts (`GOAL.md`, `SPEC.md`, `PLAN.md`, `COMPACT.md`, NDJSON logs, `attachments/`) | `~/.local/share/orbit/sessions/<repo-hash>/<session-id>/` |
| Global token & cost telemetry | `~/.local/share/orbit/stats.json` |
| Persistent prompt history | `~/.local/share/orbit/history.jsonl` |
| Markdown session exports | `~/.local/share/orbit/exports/` |
| Runtime status JSON (`herdr` / `tmux`) | `~/.local/share/orbit/status/<pid>.json` |

### Auto-Loaded Conventions & Local User Rules

`orbit` automatically injects project conventions and local machine rules into planner, coder, and reviewer turns (set `ORBIT_NO_GLOBAL_RULES=1` to skip local user rules):

- **Repository conventions:** `AGENTS.md` and `CLAUDE.md` in git root (and current working directory if distinct).
- **Local user rules:**
  - `~/.config/orbit/rules/global.md` and `~/.config/orbit/rules/global-*.md`
  - `~/.gemini/GEMINI.md`, `~/.claude/CLAUDE.md`, `~/.codex/AGENTS.md`
  - `~/.agents/rules/*.{md,mdc}` and `~/.cursor/rules/*.{mdc,md}` (respects YAML frontmatter: loads rules with `alwaysApply: true` or no `alwaysApply`/`globs` restriction)

</details>

---

## Development & Contributing

Contributions are welcome — see [CONTRIBUTING.md](CONTRIBUTING.md) and [CHANGELOG.md](CHANGELOG.md).

```bash
gofmt -l .
go vet ./...
golangci-lint run ./...
go test -race -count=1 ./...
make build
```

## License

MIT — see [LICENSE](LICENSE).
