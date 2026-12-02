# Changelog

All notable changes to `orbit` are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [0.9.2] - 2026-12-02

### Changed
- **Orbiting Planet Splashscreen & Logo (`internal/ui`):**
  - Replaced static `◆ orbit` brand mark with `◎ orbit` (`orbitBrandMark`) across top bar, narrow banner, and compact splashscreen.
  - Added animated 7x25 orbital system (`renderSplashOrbitLines`) in `renderSplash()` with a central star `( ◉ )` and orbiting planet `●` + fading trail `◦ ·`, centered via `lipgloss.JoinVertical`.
  - Added animated 5x11 orbital planet + `orbit` wordmark (`renderOrbitLogoLines`) in the Welcome Card (`renderBanner`) and mid-size splashscreen, keeping constant line widths across all animation frames.
  - Updated `README.md` title and Terminal UI Preview with the orbiting planet ASCII art.

## [0.9.1] - 2026-12-02

### Changed
- **Memory & Allocation Optimizations:**
  - `internal/runner`: Replaced `map[string]any` per-line JSON unmarshaling with tolerant envelope structs (`rawEnvelope`, `rawStep`, `rawResult`, `flexString`, `flexFloat`), `bytes.TrimSpace`, `bufio.Reader.ReadSlice` with `bytes.Buffer` fallback for long lines, and in-place shift + `clear` tail on `stderrQ` cap.
  - `internal/ui`: Replaced $O(N^2)$ string concatenation during streaming with `strings.Builder` (`block.textBuf`, `Model.lastAgentBuf`), single-pass `refreshStream`/`refreshPlan`, no-op event skip in `handleEngine`, zero-alloc height helpers in `layout()`/`viewportTopY()`, and in-place shift + `clear` tail on `verify.lines`.
  - `internal/orchestrator`: Added `PLAN.md` progress caching (`planProgressCache` + `planDocWriteGen`) in `Engine.snapshotLocked()`, `strings.SplitSeq` in `ParsePlanProgress`, and fast-paths in `CompressOutput`/`CompressDiff`.
  - Added `-benchmem` benchmark suites (`runner_bench_test.go`, `ui_bench_test.go`, `orchestrator_bench_test.go`) and edge-case unit tests.
- **Auto-Update on Background Check:** Automatically trigger `/update` apply when a background startup update check detects a newer release.

## [0.9.0] - 2026-12-02

### Added
- **Self-Updater (`orbit update` & `/update`):** Added `internal/updater`, `orbit update [--check] [--force] [--version <tag>] [--json]`, and TUI `/update` (`/update check`) with startup background version check, SHA-256 checksum verification, and atomic binary replacement.
- **TUI & Slash Command Polish:** Added `Ctrl+O` / `/model` picker, `Esc` interrupt/clear improvements, and updated slash popup & status bar styling.
- **Git-Write Guardrails in Direct/Quick Modes:** Allowed `git commit`/`git push` in `DIRECT`/`QUICK` modes while strictly forbidding branch/repository deletion and keeping `ASK` mode read-only.

## [0.8.4] - 2026-12-01

### Fixed
- **Headless / SSH `agy` Freeze (`SIGTTIN`/`SIGTTOU`):** Switched `startProcess` and `ListModels` in `internal/runner/runner.go` from `Setpgid: true` to `Setsid: true` so `agy` detaches from `/dev/tty` instead of freezing in a background process group until killed on headless servers.

## [0.8.3] - 2026-12-01

### Fixed
- **Watchdog False-Positive on Sequential File Edits & Chunked Reads:** Recognized that `agy --output-format stream-json` omits detailed arguments (`Target`/`Replacement`/`Content`/`StartLine`/`EndLine`) for file tools and emits only `{"Path": "..."}`. Relaxed call thresholds for redacted file-edit (`25` consecutive / `40` total) and file-read (`12` consecutive / `30` total) tools while adding fast failure-loop detection (`4` consecutive failed calls on `KindToolEnd`) and keeping strict limits (`6`/`10`) for `run_command`, search tools, and detailed calls.
- **Preserve Viewport Scroll Position After Block-Select Copy:** Fixed `layout()` and `refreshStream()` so finishing a text selection and displaying/expiring the `"Copied to clipboard"` toast keeps the viewport right where the text was selected instead of jumping to the bottom.

## [0.8.2] - 2026-12-01

### Added
- **Persistent Resumable `ASK` & `DIRECT` Sessions:** `ASK` and `DIRECT` turns now persist `state.json` (`conv_ask`, `conv_direct`, `direct_history`) and `CHAT.md` so exiting `orbit` and running `/resume`, `/tree`, `orbit sessions`, or `F5` retry restores the full Q&A history and continues the same conversation.
- **Safe `Ctrl+C` Quit Confirmation & TUI UX Polish:** Pressing `Ctrl+C` now steps safely through dismissing popups/selection → stopping active `agy` → clearing non-empty input → displaying an `"Are you sure you want to quit orbit?"` confirmation bar. Also added `\` + `Enter` newline continuation, a `↓ scrolled · Ctrl+End` viewport badge, live elapsed timer in the editor header, and `Esc` selection clearing.

### Fixed
- **Telemetry Builder Hygiene:** Replaced inefficient string concatenations inside `strings.Builder.WriteString` in `telemetry.go`.

## [0.8.1] - 2026-12-01

### Added
- **OMP-Style Drag-to-Scroll Selection & Auto-Copy:** Dragging mouse selection past the top or bottom edge of the viewport now smoothly auto-scrolls continuously (`dragScrollTickMsg`), scrolling the mouse wheel while holding drag extends the selection across pages, streaming updates pause auto-jump during active selection, and releasing automatically copies the entire clean multi-screen selection to the clipboard.

## [0.8.0] - 2026-12-01

### Added
- **Zero-Go One-Line Installer (`install.sh`):** Cross-platform POSIX installer (`curl -fsSL https://raw.githubusercontent.com/fajaramaulana/orbit/main/install.sh | sh`) supporting Linux & macOS (`amd64`/`arm64`) with SHA-256 `checksums.txt` verification.
- **Native Linux Packages (`.deb` / `.rpm` / `.apk`):** Added GoReleaser `nfpms` packaging so Ubuntu/Debian/Pop!_OS (`sudo apt install ./orbit_*.deb`), Fedora/RHEL (`sudo dnf install ./orbit_*.rpm`), and Alpine users can install without Go.
- **macOS Clipboard Support:** Added `pbcopy`, `pbpaste`, and `pngpaste` support in `internal/ui/clipboard.go` alongside Linux `wl-copy`/`xclip`/`xsel` and OSC 52.
- **Standard Go Module Path:** Migrated `go.mod` from `module orbit` to `module github.com/fajaramaulana/orbit`, enabling direct `go install github.com/fajaramaulana/orbit/cmd/orbit@latest`.

### Changed
- **Documentation (`README.md`):** Synced `auto_compact_pct` default (`75%`), added `F5 retry` to the TUI preview, and documented zero-Go installation options (`install.sh`, `.deb`/`.rpm`, `go install`, and source build).

## [0.7.1] - 2026-12-01

### Fixed
- **CI & Unit Tests:** Aligned `efficiency_test.go` and `p0_p2_test.go` assertions with English efficiency report output (`Tip:`) and zero-token local `SPEC.md` call counts (4 LLM calls per single-iteration loop).
- **Lint Hygiene:** Removed unused parameter in `specExtraSection` (`flow_phases.go`).

## [0.7.0] - 2026-12-01

### Added
- **Zero-Token Local `SPEC.md`, Smart Fast-Track & Verbatim Request Injection:** Assembles `SPEC.md` locally (0 LLM tokens), automatically fast-tracks detailed/structured prompts straight to `PLAN.md`, injects `# ORIGINAL USER REQUEST (VERBATIM)` into Coder and Reviewer prompts, filters domain-specific local user rules (e.g., GitLab MR / Playwright) by task relevance, and routes small verified iter-1 diffs to `fast_model` under `economy_mode`.
- **TUI Copy-Paste & `F5` Retry:** Mouse drag-selection with live reverse-video highlight and automatic clean text copy (ANSI & border stripped, clipboard + OSC 52 + `"Copied to clipboard"` toast), `Alt+M` mouse capture toggle, `Alt+C` quick copy, safe multi-line bracketed paste & `Ctrl+Shift+V`, and `F5` / `/retry` to retry the last turn or iteration (including on `ERROR` or `PAUSED`) with `F5 retry` surfaced in the footer hint.
- **Discovery UX & Cross-Repo Resume Hints:** Arrow key (`↑`/`↓`) navigation in Quick Discovery Choices, automatic transition to `SPEC` + `PLAN` when replying with short confirmations (`ok`, `yes`, `lanjut`, `go`, etc.) after `STATUS: READY`, and helpful cross-folder hints in `/resume`, `/tree`, and `Resume(id)` when sessions exist in other directories.
- **Token Efficiency Evaluator & Auto-Summary (`IRIT` / `NORMAL` / `BOROS`):** Local zero-LLM-token efficiency scoring (`0–100`), English waste diagnostics, historical baseline comparison, and actionable recommendations emitted automatically in `SUMMARY.md`, TUI, `DIRECT`/`ASK` turns, `/stats`, `orbit stats --json`, and `orbit run --output json`.
- **Token Diet, Dynamic `--effort` & Economy Mode (`/economy`, `--economy`):** Lockfile/generated diff compression (`CompressDiff`), tighter prompt/context caps, earlier default auto-compaction (`75%`), automatic role/phase-aware `--effort`, and optional `economy_mode` routing with automatic escalation to `HeavyModel` on failure.

### Fixed
- **Model/Effort Conflict Guard:** Automatically omits `--effort` when the selected model ID already encodes an effort tier suffix (`-low`, `-medium`, `-high`, `-xhigh`, `-max`), preventing `agy` invocation conflicts.
- **Watchdog Parameter Hashing:** Hashes full canonical tool parameters (`ToolCall.Params`) instead of only file path summaries so multiple distinct `edit_file` or `read_file` calls on the same file never trigger false-positive tool-loop pauses.
- **Documentation Overhaul (`README.md`):** Reorganized architecture diagrams, workflow recipes, and reference tables.
- **Environment Diagnostics (`orbit doctor`):** Validates `~/.config/orbit/config.toml` TOML syntax, checks `agy` binary/version/auth connectivity, validates `heavy_model`/`fast_model`/`heavy_chain`/`fast_chain` against `agy models`, checks `git`, `$EDITOR`, optional utilities (`xclip`/`wl-paste`, `notify-send`), git repo status, detected/overridden verifier, and local rules (`AGENTS.md`/`CLAUDE.md`). Supports `--json` and exits `1` when any `[FAIL]` check occurs.
- **Safety Guardrails (`protected_paths` & `blocked_commands`):** Configurable globally and per-repo in `config.toml`; injected into planner, coder, and reviewer prompts; verified against generated `PLAN.md`; enforced via Post-Turn Git Guard that automatically reverts modified protected files and fails iteration verification.
- **Lifecycle Hooks (`[hooks]` & `[repos."<path>".hooks]`):** Shell hooks for `pre_verify`, `post_code`, `on_done`, and `on_fail` receiving `ORBIT_SESSION_ID`, `ORBIT_REPO`, `ORBIT_STATUS`, `ORBIT_ITERATION`, and `ORBIT_GOAL`. Non-zero `pre_verify` exits fail verification with hook error output.
- **Headless CI Upgrades (`orbit run`):** Non-TTY stdin pipe support as prompt context, `--output json` (progress routed to stderr, single valid JSON object printed to stdout), and deterministic exit codes (`0` success/approve, `1` error, `2` max_iter/unverified, `3` rate-limited/paused).
- **Interactive Diff & Selective Revert:** `/revert <path>` slash command with fuzzy changed-file autocomplete, plus navigable file list and `r`/`x` + confirmation revert in the TUI Diff tab without discarding the entire iteration.
- **Token & Cost Telemetry (`/stats` & `orbit stats`):** Tracks calls, input/output/thinking/total tokens, and duration per role (`interviewer`, `planner`, `coder`, `reviewer`) and per model in session state and `~/.local/share/orbit/stats.json`, including RTK and Caveman estimated token savings.
- **Cross-Repo Session Browser (`orbit sessions`):** Scans `~/.local/share/orbit/sessions/*/*` with optional filter query and `--json` output, printing repo paths, session IDs, status, goals, timestamps, and ready-to-run resume commands.
- **Changed-Files-Aware Monorepo Verifier:** Detects multi-module repositories (`go.mod`, `package.json`, `composer.json`, `pyproject.toml`) and runs verification only for modules modified in `git diff`, falling back to root verification when root config files change.
- **CI, GoReleaser & Community Docs:** Added `.github/workflows/ci.yml` (`CLEAN_TOS`, `gofmt`, `go vet`, `golangci-lint`, `go test -race -count=1 ./...`), `.goreleaser.yaml`, `.github/workflows/release.yml`, `CONTRIBUTING.md`, `CHANGELOG.md`, and GitHub issue/PR templates.

## [0.6.0] - 2026-12-01

### Added
- Initial public open-source release of `orbit`.
- Full-screen `omp`-inspired Bubble Tea TUI with top phase strip, 2-column Welcome Card, bordered prompt editor, and powerline footer.
- Guided Goal Wizard (`/guided-goal`, `/goal`), live subagent telemetry (`/subagent`, `/parallel`, `/agents`), native MCP manager (`/mcp`), and git worktree helper (`/worktree`).
- RTK-style CLI output compression (`/compress` / `/rtk`), Caveman output mode (`/caveman`), and `agy --effort` support (`/effort`).
- Headless runner (`orbit run`) and `herdr` / `tmux` runtime status integration.

## [0.5.0] - 2026-11-18

### Added
- Token optimization stack: RTK output compressor, Caveman terse output prompts, and auto-compaction (`COMPACT.md`) at configurable context thresholds.
- Persistent file pinning (`/pin`, `/unpin`), smart context mentions (`@file`, `@diff`, `@staged`, `@verify`), and visual `/context` breakdown bar.
- Per-repo persistent correction rules via `/remember` stored outside the target repository.

## [0.4.0] - 2026-11-04

### Added
- Multi-mode execution (`LOOP`, `DIRECT`, `ASK`) with `Shift+Tab` switching and immediate mid-turn steering (`Alt+S` / `/steer`).
- Session branching & navigation: `/fork`, `/tree`, `/rename`, `/export`, and pre-iteration non-destructive git snapshots with `/rewind`.
- Inline shell execution (`!cmd` attaches output to context; `!!cmd` runs locally) and reverse history search (`Ctrl+R`).

## [0.3.0] - 2026-10-20

### Added
- Model fallback chains (`heavy_chain`, `fast_chain`) with automatic rate-limit failover and quota-saving heavy/fast escalation policy.
- Stuck-loop watchdog for repeated identical verifier errors and repetitive tool-call loops.
- Custom user slash commands loaded from `~/.config/orbit/commands/*.md` and hot reload via `/reload`.

## [0.2.0] - 2026-10-05

### Added
- Local zero-quota auto-detected verifier supporting Go, Rust, PHP/Laravel, Node/TypeScript, Python, and Makefile targets, plus per-repo `verify_cmd` overrides.
- Independent reviewer gate (`VERDICT: APPROVE` / `REQUEST_CHANGES`) with automated feedback loop back to the coder phase.
- External `$EDITOR` support (`Ctrl+G`) and clipboard image paste (`Ctrl+V`).

## [0.1.0] - 2026-09-15

### Added
- Core 5-phase autonomous engineering loop (`DISCOVERY → PLAN → CODE → VERIFY → REVIEW`) wrapping the official `agy` CLI via `--output-format stream-json`.
- Zero-repo-clutter architecture with embedded system prompts (`//go:embed`), global TOML configuration, and external session storage.
- Initial Bubble Tea TUI with Stream, Plan, and Diff viewport tabs.
