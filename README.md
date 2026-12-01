# ◆ orbit

**Interactive Agentic Coding TUI & Autonomous Engineering Loop** written in Go, wrapping the official Antigravity CLI (`agy`).

`orbit` combines an `oh-my-pi` (`omp`)-inspired terminal interface with a disciplined 5-phase autonomous engineering loop (`DISCOVERY → PLAN → CODE → VERIFY → REVIEW`), live subagent telemetry, RTK-style token compression, Caveman output mode, native MCP management, and git worktree awareness — all with **zero repository clutter**.

---

## Core Principles

1. **100% Official CLI Wrapper:** All AI turns and MCP operations run strictly through the official `agy` binary (`--output-format stream-json`). `orbit` never touches OAuth tokens or calls private APIs directly.
2. **Zero Repo Clutter:** No `.orbit/` folders or config files are ever created inside your target repository. System prompts are embedded in the binary (`//go:embed`), config lives in `~/.config/orbit/`, and session artifacts/logs live in `~/.local/share/orbit/`.
3. **Never Auto-Commits or Auto-Pushes:** `orbit` leaves git history under your control. It takes non-destructive pre-iteration git snapshots so you can `/rewind` safely at any time.

---

## Features

- **`omp`-Style Full-Screen TUI:** Clean top phase strip, 2-column Welcome Card, bordered prompt editor with embedded mode & active `role · model` indicator, and a bottom powerline footer showing active folder, git branch, dirty status (`+staged ~mod ?untracked`), git worktree badge (`🌳 wt:<name>`), live subagents, pinned files, token savings, and context meter.
- **5-Phase Autonomous Loop:** `DISCOVERY` (read-only interview) → `PLAN` (`SPEC.md` + `PLAN.md` + approval gate) → `CODE` (heavy/fast model escalation) → `VERIFY` (auto-detected local formatter/linter/tests at zero AI quota) → `REVIEW` (independent reviewer gate).
- **Guided Goal Wizard (`/guided-goal`, `/goal`):** 5-step interactive contract builder for Definition of Done (`GOAL.md`), scope guardrails, custom verification gate, iteration budget, and auto-approve mode.
- **Live Subagents & Parallel Fan-Out (`/subagent`, `/parallel`, `/agents`):** Run dedicated subagents (`research`, `review`, `coder`) or parallel read-only workers with a live panel above the editor displaying every running agent's exact model, active tool, and elapsed time.
- **Token Optimization Stack:**
  - **RTK-Style Output Compressor (`/compress` / `/rtk`):** Strips ANSI noise, collapses passing test output while preserving failures/stack traces, and deduplicates repeated lines before context injection.
  - **Caveman Output Mode (`/caveman [off|lite|full|ultra]`):** Strips conversational filler while keeping code, diffs, paths, and protocol markers verbatim.
  - **Reasoning Effort (`/effort [auto|low|medium|high|xhigh|max]`):** Passes `--effort` directly to `agy`.
  - **Auto-Compact:** Automatically writes a structured `COMPACT.md` handoff and resets conversations when context usage crosses `auto_compact_pct` (default `85%`).
- **Context Power Tools:** `/context` visual breakdown bar, persistent `/pin <file>` (saved per session), smart mentions (`@file`, `@diff`, `@staged`, `@verify`), per-repo `/remember` rules, and inline shell (`!cmd` attaches output; `!!cmd` runs locally).
- **Native MCP Manager (`/mcp`):** Interactive picker and CLI passthrough for `agy mcp list|add|remove|enable|disable`.
- **Git Worktree Helper (`/worktree` / `/wt`):** Automatic worktree detection plus `/worktree list|add|remove`.
- **Headless / CI Mode (`orbit run`):** Run `direct`, `ask`, or autonomous `loop` tasks non-interactively from scripts or CI.
- **`herdr` / `tmux` Integration:** Dynamic OSC 0/2 terminal title, BEL + OSC 9 notifications (tmux DCS-wrapped), and atomic runtime status JSON at `~/.local/share/orbit/status/<pid>.json`.

---

## Prerequisites

- **Go 1.24+** (for building from source)
- **Antigravity CLI (`agy`)** installed and signed in (`agy --help` should work in your shell)
- **Git** (recommended for `/diff`, `/rewind` snapshots, and `/worktree`)

---

## Installation

```bash
git clone https://github.com/fajaramaulana/orbit.git
cd orbit
make install
```

This builds the binary and installs it to `~/.local/bin/orbit`. Make sure `~/.local/bin` is in your `$PATH`:

```bash
export PATH="$HOME/.local/bin:$PATH"
which orbit
orbit --version
```

---

## How to Use

### 1. Launch Interactive TUI
Run `orbit` inside any project directory:

```bash
cd /path/to/your/project
orbit
```

Optional startup flags:
```bash
orbit -dir /path/to/repo                  # run against another directory
orbit -model-heavy <id> -model-fast <id>  # override heavy/fast models
orbit -max-iter 8                         # override max loop iterations
orbit -resume <session-id>                # resume a saved session immediately
orbit "Add rate limiting to auth API"     # start directly with a task prompt
```

### 2. Switch Execution Modes (`Shift+Tab`)
- **`LOOP` (default):** Full 5-phase engineering loop (`DISCOVERY → PLAN → CODE → VERIFY → REVIEW`). Type your task, answer clarifying questions, run `/done` to generate `SPEC.md` & `PLAN.md`, press `y` to approve, and let `orbit` iterate until local tests + independent review pass.
- **`DIRECT`:** Fast single-turn coding edits with full session context (`SPEC.md`, `PLAN.md`, pinned files, repo conventions).
- **`ASK`:** Strictly read-only codebase exploration and Q&A.

### 3. Guided Goal Workflow (`/guided-goal`)
For structured, verifiable objectives:
```text
/guided-goal Refactor auth middleware with zero breaking changes
```
Walk through the 5-step wizard (Objective → Success Criteria → Scope & Verification Gate → Iteration Budget → Launch Flow). Edit the contract anytime with `/goal edit`.

### 4. Subagents & Parallel Workers
```text
/subagent research Find all places where JWT tokens are validated
/subagent coder --model gemini-3.8-flash-medium Add unit tests for parser.go
/parallel Audit SQL queries for injection ;; Review error handling ;; Check test coverage
/agents
```

### 5. Context, Pinning, Rules & Inline Shell
```text
/pin internal/auth/middleware.go      # keep file in context across turns & resumes
/context                              # visual context bar & token breakdown
/remember Always use table-driven tests and wrap errors with %w
!go test ./internal/auth/...          # run command & attach compressed output to next prompt
!!git log -n 5 --oneline              # run locally without attaching to AI context
```
Use `@` in the prompt box to autocomplete repo files and smart mentions (`@diff`, `@staged`, `@verify`).

### 6. Token Optimization & MCP
```text
/caveman full                         # ultra-concise prose (off|lite|full|ultra)
/compress on                          # RTK-style CLI output compression (alias /rtk)
/effort medium                        # set agy --effort (auto|low|medium|high|xhigh|max)
/mcp                                  # interactive MCP server manager
/mcp add fs npx -y @modelcontextprotocol/server-filesystem .
```

### 7. Headless / Non-Interactive Runner (`orbit run`)
```bash
orbit run -mode ask "Explain the request lifecycle"
orbit run -mode direct -caveman full "Fix unused imports in pkg/api"
orbit run -mode loop -max-iter 6 -verify "go test ./..." "Implement caching layer"
```

---

## Slash Commands Reference

| Category | Commands |
|---|---|
| **Session** | `/new`, `/clear`, `/resume [id]`, `/tree`, `/fork [name]`, `/rewind [iter]`, `/rename <name>`, `/export [path.md]`, `/quit` (`/exit`, `/q`) |
| **Execution** | `/guided-goal [obj]` (`/gg`), `/goal [obj\|status\|edit]`, `/done`, `/mode [loop\|direct\|ask]`, `/quick <prompt>`, `/steer <instruction>`, `/subagent` (`/sa`), `/parallel` (`/par`), `/agents`, `/model` |
| **Context** | `/context`, `/compact [focus]`, `/pin [file]`, `/unpin [file\|all]`, `/copy [code\|all]`, `/plan`, `/diff`, `/verify` |
| **Optimization** | `/caveman [off\|lite\|full\|ultra]`, `/compress [on\|off]` (`/rtk`), `/effort [auto\|low\|medium\|high\|xhigh\|max]` |
| **Extensions** | `/mcp [list\|add\|remove\|enable\|disable]`, `/remember [rule\|edit\|clear]` (`/rule`), `/worktree [list\|add\|remove]` (`/wt`) |
| **System** | `/commands`, `/config`, `/reload`, `/status`, `/hotkeys`, `/help` |

## Keyboard Shortcuts

| Shortcut | Action |
|---|---|
| `Shift+Tab` | Cycle mode (`LOOP` → `DIRECT` → `ASK`) |
| `Tab` | Switch viewport tab (`Stream` → `Plan` → `Diff`) or accept autocomplete |
| `Enter` / `Alt+Enter` | Send prompt / Insert newline |
| `Alt+S` | Immediate Steer (interrupt active turn & apply correction immediately) |
| `Ctrl+R` | Reverse fuzzy search prompt history |
| `Ctrl+F` | Search inside active viewport (`Stream`, `Plan`, or `Diff`) |
| `Ctrl+G` | Open `$EDITOR` for prompt or `PLAN.md` |
| `Ctrl+V` | Paste clipboard PNG image (saved to session `attachments/`) or text |
| `Ctrl+O` | Expand / collapse tool & verifier output details |
| `Ctrl+C` | Close popup/modal, interrupt running `agy` process group, or exit cleanly |

---

## Configuration & Storage Paths

All configuration and runtime files live outside your git repositories:

- **Global config:** `~/.config/orbit/config.toml` (Caveman `full` and RTK-style `token_compress = true` are enabled automatically by default; override via `/caveman off|lite|full|ultra` or `/compress off`)
- **Custom slash commands:** `~/.config/orbit/commands/*.md` (YAML frontmatter `description`, `mode`, `model` + `$ARGUMENTS`, `$1`, `$2` substitution)
- **Local user rules (auto-loaded):** `~/.config/orbit/rules/global.md`, `~/.gemini/GEMINI.md`, `~/.claude/CLAUDE.md`, `~/.codex/AGENTS.md`, `~/.agents/rules/*.md`, and `~/.cursor/rules/*.mdc` (`alwaysApply: true`)
- **Per-repo rules:** `~/.config/orbit/rules/<repo-hash>.md` (managed via `/remember`)
- **Sessions & artifacts (`GOAL.md`, `SPEC.md`, `PLAN.md`, logs):** `~/.local/share/orbit/sessions/<repo-hash>/<session-id>/`
- **Prompt history:** `~/.local/share/orbit/history.jsonl`
- **Exports:** `~/.local/share/orbit/exports/`
- **Runtime status (`herdr`):** `~/.local/share/orbit/status/<pid>.json`

Environment variable overrides: `ORBIT_CONFIG`, `ORBIT_HOME`, `ORBIT_HEAVY`, `ORBIT_FAST`, `ORBIT_MAX_ITER`, `ORBIT_VERIFY`, `ORBIT_SKIP_PERMISSIONS`, `ORBIT_NO_GLOBAL_RULES`.

---

## Development

```bash
go vet ./...
go test -race -count=1 ./...
make build
```

## License

MIT — see [LICENSE](LICENSE).
