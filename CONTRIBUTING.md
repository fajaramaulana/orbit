# Contributing to orbit

Thank you for your interest in contributing to **orbit**! We welcome bug reports, documentation improvements, and pull requests.

## Core Design Principles (Non-Negotiable)

Before writing code, please keep these three invariants in mind:

1. **100% Official `agy` CLI Wrapper (Clean-ToS):**
   - `orbit` MUST ONLY communicate with AI models and MCP servers by invoking the official `agy` binary.
   - **NEVER** import `net/http`, any `oauth` package, or `googleapis` inside `internal/` or `cmd/`. CI enforces this via the `CLEAN_TOS` check.
2. **Zero Repository Clutter:**
   - Never create `.orbit/`, `SPEC.md`, `PLAN.md`, or temporary config files inside the user's target repository.
   - Config lives in `~/.config/orbit/`; sessions, logs, and telemetry live in `~/.local/share/orbit/`.
3. **Never Auto-Commit or Auto-Push:**
   - `orbit` never mutates git history (`git commit`, `git push`, `git rebase`, `git reset --hard` on HEAD). Snapshots use unreferenced git tree/commit objects.

## Development Setup

### Prerequisites
- Go 1.24+
- Git
- `golangci-lint` (optional locally, enforced in CI)

### Clone & Build

```bash
git clone https://github.com/fajaramaulana/orbit.git
cd orbit
make build
./orbit --version
```

### Running Checks & Tests

Run the full verification suite locally before opening a PR:

```bash
gofmt -l .
go vet ./...
go test -race -count=1 ./...
```

If you have `golangci-lint` installed:

```bash
golangci-lint run ./...
```

## Coding Conventions

- Keep diffs focused and idiomatic Go.
- Prefer pure functions and dependency injection (like `DoctorDeps` or `Engine.runFunc`) so unit tests run offline, deterministically, and without calling external binaries or APIs.
- Write unit tests for all new behavior, including edge cases and error paths.
- Use `t.TempDir()` and `t.Setenv("ORBIT_HOME", ...)` / `t.Setenv("ORBIT_CONFIG", ...)` so tests never touch the developer's real `~/.config/orbit` or `~/.local/share/orbit`.
- Update `README.md` and `CHANGELOG.md` (`[Unreleased]`) when adding user-facing features or flags.

## Pull Request Process

1. Fork the repository and create a feature/fix branch from `main`.
2. Make your changes and add thorough unit tests.
3. Verify `gofmt`, `go vet ./...`, `go test -race -count=1 ./...`, and the Clean-ToS import constraint all pass.
4. Open a Pull Request using the PR template with a clear description of the motivation and verification steps.
