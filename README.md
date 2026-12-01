# ◆ orbit

**Interactive Agentic Coding TUI & Autonomous Engineering Loop** written in Go, wrapping the official Antigravity CLI (`agy`).

`orbit` combines an `oh-my-pi` (`omp`)-inspired terminal interface with a disciplined 5-phase autonomous engineering loop (`DISCOVERY → PLAN → CODE → VERIFY → REVIEW`), safety guardrails, lifecycle hooks, changed-files-aware monorepo verification, token telemetry, live subagent tracking, RTK-style output compression, Caveman output mode, native MCP management, and git worktree awareness — all with **zero repository clutter**.

---

## Core Principles

1. **100% Official CLI Wrapper (Clean-ToS):** All AI turns and MCP operations run strictly through the official `agy` binary (`--output-format stream-json`). `orbit` never imports `net/http`, OAuth libraries, or private Google APIs.
2. **Zero Repo Clutter:** No `.orbit/` folders or config files are ever created inside your target repository. System prompts are embedded in the binary (`//go:embed`), config lives in `~/.config/orbit/`, and session artifacts/logs/telemetry live in `~/.local/share/orbit/`.
3. **Never Auto-Commits or Auto-Pushes:** `orbit` leaves git history under your control. It takes non-destructive pre-iteration git snapshots so you can `/rewind` or selectively `/revert` individual files safely at any time.

---

## Features

- **`omp`-Style Full-Screen TUI:** Clean top phase strip, 2-column Welcome Card, bordered prompt editor with embedded mode & active `role · model` indicator, and a bottom powerline footer showing active folder, git branch, dirty status (`+staged ~mod ?untracked`), git worktree badge (`🌳 wt:<name>`), live subagents, pinned files, token savings, and context meter.
- **5-Phase Autonomous Loop:** `DISCOVERY` (read-only interview) → `PLAN` (`SPEC.md` + `PLAN.md` + approval gate) → `CODE` (heavy/fast model escalation) → `VERIFY` (auto-detected local formatter/linter/tests at zero AI quota) → `REVIEW` (independent reviewer gate).
- **Environment Diagnostics (`orbit doctor`):** Validates `config.toml` syntax, `agy` binary/version/auth connectivity, configured models/fallback chains against `agy models`, `git`, `$EDITOR`, optional clipboard/notification tools, git repo status, verifier detection, and local rules (`--json` supported; exits `1` on any `[FAIL]`).
- **Safety Guardrails (`protected_paths` & `blocked_commands`):** Configured globally or per-repo in `config.toml`. Injected into planner/coder/reviewer prompts, validated against `PLAN.md`, and enforced by a Post-Turn Git Guard that automatically reverts modified protected files and fails verification.
- **Lifecycle Hooks (`[hooks]` & `[repos."<path>".hooks]`):** Run custom shell commands on `pre_verify`, `post_code`, `on_done`, and `on_fail` with `ORBIT_SESSION_ID`, `ORBIT_REPO`, `ORBIT_STATUS`, `ORBIT_ITERATION`, and `ORBIT_GOAL` environment variables. Non-zero `pre_verify` fails verification with the hook output.
- **Headless CI Runner (`orbit run`):** Supports non-TTY stdin pipes as additional prompt context, `--output json` (routing progress to stderr and printing a single valid JSON object to stdout), and deterministic exit codes (`0` success/approve, `1` error, `2` max_iter/unverified, `3` rate-limited/paused).
- **Interactive Diff & Selective Revert (`/revert` & Diff Tab):** Revert a single changed file to the latest snapshot or `HEAD` via `/revert <path>` (with changed-file fuzzy autocomplete) or directly inside the Diff tab using `↑`/`↓` (`j`/`k`) + `r`/`x` with confirmation.
- **Token & Cost Telemetry (`/stats` & `orbit stats`):** Breakdown of calls, input/output/thinking/total tokens, and duration per role (`interviewer`, `planner`, `coder`, `reviewer`) and per model in session state and `~/.local/share/orbit/stats.json`, plus estimated RTK & Caveman token savings.
- **Cross-Repo Session Browser (`orbit sessions`):** Scan `~/.local/share/orbit/sessions/*/*` with optional search filter and `--json` output, printing repo paths, status, goals, timestamps, and copy-pasteable resume commands.
- **Changed-Files-Aware Monorepo Verifier:** Automatically detects multi-module repositories (`go.mod`, `package.json`, `composer.json`, `pyproject.toml`) and runs verification only for modules changed in `git diff`, falling back to root verification when root config files change.
- **Guided Goal Wizard (`/guided-goal`, `/goal`):** 5-step interactive contract builder for Definition of Done (`GOAL.md`), scope guardrails, custom verification gate, iteration budget, and auto-approve mode.
- **Live Subagents & Parallel Fan-Out (`/subagent`, `/parallel`, `/agents`):** Run dedicated subagents (`research`, `review`, `coder`) or parallel read-only workers with a live panel above the editor.
- **Token Optimization Stack:** RTK-Style Output Compressor (`/compress` / `/rtk`), Caveman Output Mode (`/caveman [off|lite|full|ultra]`), Reasoning Effort (`/effort`), and Auto-Compact (`auto_compact_pct`, default `85%`).
- **Context Power Tools & Extensions:** `/context`, `/pin`, smart mentions (`@file`, `@diff`, `@staged`, `@verify`), per-repo `/remember` rules, inline shell (`!cmd` / `!!cmd`), native MCP manager (`/mcp`), git worktree helper (`/worktree`), and `herdr`/`tmux` status JSON integration.

---

## Prerequisites

- **Go 1.24+** (for building from source)
- **Antigravity CLI (`agy`)** installed and signed in (`agy --help` and `agy models` should work in your shell)
- **Git** (recommended for `/diff`, `/rewind`, `/revert`, Post-Turn Git Guard, monorepo change detection, and `/worktree`)

---

## Installation

### From Source
```bash
git clone https://github.com/fajaramaulana/orbit.git
cd orbit
make install
```

This builds the binary and installs it to `~/.local/bin/orbit`. Make sure `~/.local/bin` is in your `$PATH`:

```bash
export PATH="$HOME/.local/bin:$PATH"
orbit --version
orbit doctor
```

### Prebuilt Binaries (GitHub Releases)
Tagged releases (`v*`) are automatically cross-compiled via GoReleaser for `linux` and `darwin` (`amd64` and `arm64`).

---

## CLI Subcommands

### 1. Interactive TUI (`orbit`)
```bash
cd /path/to/your/project
orbit
orbit -dir /path/to/repo                  # run against another directory
orbit -model-heavy <id> -model-fast <id>  # override heavy/fast models
orbit -max-iter 8                         # override max loop iterations
orbit -resume <session-id>                # resume a saved session immediately
orbit "Add rate limiting to auth API"     # start directly with a task prompt
```

### 2. Diagnostics (`orbit doctor`)
```bash
orbit doctor
orbit doctor --json
orbit doctor -dir /path/to/repo
```
Exits `0` when no `[FAIL]` checks occur, and `1` if any `[FAIL]` check is reported.

### 3. Headless / CI Runner (`orbit run`)
```bash
# Standard direct / ask / loop runs
orbit run -mode ask "Explain the request lifecycle"
orbit run -mode direct -caveman full "Fix unused imports in pkg/api"
orbit run -mode loop -max-iter 6 -verify "go test ./..." "Implement caching layer"

# Non-TTY stdin pipe as additional prompt context
git diff main | orbit run -mode ask "Summarize breaking changes"

# Machine-readable JSON output for CI pipelines (progress goes to stderr, 1 JSON object to stdout)
orbit run -mode loop --output json "Fix failing tests in internal/auth" | jq .
```

JSON output schema (`--output json`):
```json
{
  "status": "success",
  "session_id": "20261201-143000-ab12",
  "iterations": 2,
  "tokens": 18420,
  "files_changed": ["internal/auth/handler.go"],
  "verify_passed": true,
  "verdict": "APPROVE",
  "summary": "..."
}
```

Deterministic exit codes:
| Exit Code | Meaning |
|---|---|
| `0` | Success / `VERDICT: APPROVE` |
| `1` | Error (CLI/runtime error or interrupted) |
| `2` | `max_iter` reached or unverified / not approved |
| `3` | Rate-limited or paused |

### 4. Token & Cost Telemetry (`orbit stats`)
```bash
orbit stats
orbit stats --json
orbit stats -dir /path/to/repo -session <session-id>
```

### 5. Cross-Repo Session Browser (`orbit sessions`)
```bash
orbit sessions                  # list all sessions across all repositories
orbit sessions auth             # filter by repo path, ID, status, or goal
orbit sessions --json auth      # machine-readable JSON output
```

---

## Configuration (`~/.config/orbit/config.toml`)

All configuration lives outside your git repositories. Example with Safety Guardrails, Lifecycle Hooks, and Per-Repo Overrides:

```toml
heavy_model = "gemini-4-neon-high"
fast_model = "gemini-3.8-flash-medium"
heavy_chain = ["gemini-4-neon-high", "claude-opus-5-5-high", "gemini-4-argon-high"]
fast_chain = ["gemini-3.8-flash-medium", "gemini-3.8-flash-high", "gemini-4-carbon-medium"]
max_iter = 5
caveman = "full"
token_compress = true

# Safety Guardrails (global)
protected_paths = [".env", ".env.*", "secrets/**"]
blocked_commands = ["rm -rf /", "DROP TABLE", "terraform apply", "kubectl delete"]

# Lifecycle Hooks (global)
# Available env vars: ORBIT_SESSION_ID, ORBIT_REPO, ORBIT_STATUS, ORBIT_ITERATION, ORBIT_GOAL
[hooks]
pre_verify = "./scripts/check-migrations.sh"
post_code = "echo \"coded iter $ORBIT_ITERATION\""
on_done = "notify-send 'orbit done' \"$ORBIT_GOAL\""
on_fail = "echo \"failed ($ORBIT_STATUS) in $ORBIT_REPO\""

# Per-repo overrides
[repos."/path/to/my-monorepo"]
verify_cmd = "make lint ;; make test"
protected_paths = ["infra/prod/**"]
blocked_commands = ["helm uninstall"]

[repos."/path/to/my-monorepo".hooks]
pre_verify = "go generate ./..."
```

---

## Slash Commands Reference

| Category | Commands |
|---|---|
| **Session** | `/new`, `/clear`, `/resume [id]`, `/tree`, `/fork [name]`, `/rewind [iter]`, `/revert <path>`, `/rename <name>`, `/export [path.md]`, `/quit` (`/exit`, `/q`) |
| **Execution** | `/guided-goal [obj]` (`/gg`), `/goal [obj\|status\|edit]`, `/done`, `/mode [loop\|direct\|ask]`, `/quick <prompt>`, `/steer <instruction>`, `/subagent` (`/sa`), `/parallel` (`/par`), `/agents`, `/model` |
| **Context** | `/context`, `/compact [focus]`, `/pin [file]`, `/unpin [file\|all]`, `/copy [code\|all]`, `/plan`, `/diff`, `/verify` |
| **Optimization** | `/caveman [off\|lite\|full\|ultra]`, `/compress [on\|off]` (`/rtk`), `/effort [auto\|low\|medium\|high\|xhigh\|max]` |
| **Extensions** | `/mcp [list\|add\|remove\|enable\|disable]`, `/remember [rule\|edit\|clear]` (`/rule`), `/worktree [list\|add\|remove]` (`/wt`) |
| **System** | `/stats`, `/commands`, `/config`, `/reload`, `/status`, `/hotkeys`, `/help` |

## Keyboard Shortcuts

| Shortcut | Action |
|---|---|
| `Shift+Tab` | Cycle mode (`LOOP` → `DIRECT` → `ASK`) |
| `Tab` | Switch viewport tab (`Stream` → `Plan` → `Diff`) or accept autocomplete |
| `↑` / `↓` (or `j`/`k`) in Diff tab | Navigate changed files list when prompt is empty |
| `r` / `x` in Diff tab | Revert selected changed file to snapshot/HEAD (with `y`/`n` confirmation) |
| `Enter` / `Alt+Enter` | Send prompt / Insert newline |
| `Alt+S` | Immediate Steer (interrupt active turn & apply correction immediately) |
| `Ctrl+R` | Reverse fuzzy search prompt history |
| `Ctrl+F` | Search inside active viewport (`Stream`, `Plan`, or `Diff`) |
| `Ctrl+G` | Open `$EDITOR` for prompt or `PLAN.md` |
| `Ctrl+V` | Paste clipboard PNG image (saved to session `attachments/`) or text |
| `Ctrl+O` | Expand / collapse tool & verifier output details |
| `Ctrl+C` | Close popup/modal, interrupt running `agy` process group, or exit cleanly |

---

## Storage Paths & Environment Overrides

- **Global config:** `~/.config/orbit/config.toml`
- **Custom slash commands:** `~/.config/orbit/commands/*.md`
- **Local user rules (auto-loaded):** `~/.config/orbit/rules/global.md`, `~/.gemini/GEMINI.md`, `~/.claude/CLAUDE.md`, `~/.codex/AGENTS.md`, `~/.agents/rules/*.md`, and `~/.cursor/rules/*.mdc` (`alwaysApply: true`)
- **Per-repo rules:** `~/.config/orbit/rules/<repo-hash>.md` (managed via `/remember`)
- **Sessions & artifacts (`GOAL.md`, `SPEC.md`, `PLAN.md`, logs):** `~/.local/share/orbit/sessions/<repo-hash>/<session-id>/`
- **Global telemetry:** `~/.local/share/orbit/stats.json`
- **Prompt history:** `~/.local/share/orbit/history.jsonl`
- **Exports:** `~/.local/share/orbit/exports/`
- **Runtime status (`herdr`):** `~/.local/share/orbit/status/<pid>.json`

Environment variable overrides: `ORBIT_CONFIG`, `ORBIT_HOME`, `ORBIT_AGY_BIN`, `ORBIT_HEAVY`, `ORBIT_FAST`, `ORBIT_MAX_ITER`, `ORBIT_VERIFY`, `ORBIT_SKIP_PERMISSIONS`, `ORBIT_NO_GLOBAL_RULES`.

---

## Development & Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md) and [CHANGELOG.md](CHANGELOG.md).

```bash
gofmt -l .
go vet ./...
go test -race -count=1 ./...
make build
```

## License

MIT — see [LICENSE](LICENSE).
