# Design

## Context

See proposal.md — Why. Current state that shapes the approach: Go 1.27.4 pinned
via `mise.toml`; single binary `cmd/strata`, everything else under `internal/`;
offline unit suites pass (`go test ./...`, 85.9% statement coverage);
integration suites are tag-gated (`-tags=integration`) and require
`STRATA_MSSQL_DSN` — they create and drop their own dedicated databases
(`internal/cli/live_*_integration_test.go`); `go vet ./...` is clean;
`openspec-reviews.yml` already runs on PRs and pushes to `main`; no
`.golangci.yml` or `.goreleaser.yaml` exists; the GitHub repo is
`codentient/strata`, default branch `main`, no release branches yet.

## Goals / Non-Goals

**Goals:**

- Every pull request and push to `main` runs build, vet, lint, unit tests with
  coverage reporting, and integration tests against a real SQL Server 2022.
- A push to a `release/*` branch runs the same gates and only then publishes
  goreleaser archives for darwin/linux/windows × amd64/arm64 to a GitHub
  Release, version derived from the branch name.
- Boring, pinned configuration: golangci-lint v2 config, goreleaser v2 config,
  explicit tool versions kept in sync with `mise.toml`.

**Non-Goals:**

- Human-cut tag releases (CI-applied version tags on release branches are
  decision 4's mechanism), Homebrew/Scoop taps, container image publishing.
- Coverage thresholds or external coverage services (Codecov et al.) —
  local-first; coverage is reported, not gated.
- Any change to CLI behavior on unix, engine logic, or database state
  (decision 8's Windows portability files are additive: unix code paths stay
  byte-identical); no edits to `openspec-reviews.yml`.
- PostgreSQL/MongoDB work (deferred).

## Decisions

1. **Two workflows; CI is reusable.** `ci.yml` triggers on `pull_request`,
   `push` to `main`, and `workflow_call`. `release.yml` triggers only on
   `push` to `release/**`, calls `./.github/workflows/ci.yml`, and its
   goreleaser job `needs:` that call. A release-branch push therefore runs CI
   exactly once (`ci.yml` deliberately has no `release/**` trigger) and nothing
   publishes unless the full gate is green. Rejected alternatives: duplicating
   the gate jobs inside `release.yml` (two copies drift); `workflow_run`
   chaining (fragile, delayed, awkward ordering).
2. **CI job shape.** `lint`: setup-go 1.27.4 + golangci-lint via
   `golangci-lint-action` (action major pinned at implementation time) against
   `.golangci.yml`. `test`: `go build ./...`, `go vet ./...`,
   `go test ./... -covermode=atomic -coverprofile=coverage.out`; per-package
   and total coverage appended to `$GITHUB_STEP_SUMMARY`; `coverage.out`
   uploaded as an artifact. Report-only per the approved decision: the 85.9%
   total (sqlserver 76.1%, publish 81.4%) against the 90% standard is recorded,
   not enforced. `integration`: separate job (decision 3) so the unit signal
   stays fast and independent of container health.
3. **Integration recipe.** Service container
   `mcr.microsoft.com/mssql/server:2022-latest`, port 1433, ephemeral dummy SA
   password meeting the container's complexity policy. The dummy credential is
   not a real secret — the repo's "DSN never lands in files or artifacts" rule
   targets real connection strings, and the container is throwaway. Health
   check uses the image's bundled `/opt/mssql-tools18/bin/sqlcmd -C -Q
   'SELECT 1'` with retries (10s interval, 10 tries) to absorb slow SQL Server
   startup. Step env:
   `STRATA_MSSQL_DSN=sqlserver://sa:<dummy>@localhost:1433?database=master`;
   the suites create/drop dedicated databases themselves. Job timeout 20
   minutes. Verified locally against a real container before merge (task 3.2).
4. **Release versioning from the branch name (v2 mechanism: CI-applied tag).**
   goreleaser v2 removed `version_templates`: the version is the current tag
   (`ctx.Version = TrimPrefix(CurrentTag, "v")`), the git pipe fails without
   one (`ErrNoTag`), and validation requires the tag to point at HEAD
   (`git describe --exact-match`). So `release.yml` derives the version from
   the branch name (`release/v1.2.3` → `v1.2.3`, guarded to semver `vX.Y.Z`
   with a clear error otherwise), creates and pushes that tag at HEAD —
   reusing it when it already exists at HEAD, failing loudly when it exists
   at another commit (branch moved) — and exports `GORELEASER_CURRENT_TAG`
   (goreleaser's documented tag override). `release.prerelease: auto`, stated
   explicitly in the config, marks GitHub prereleases when the semver carries
   a prerelease component (e.g. `v0.1.0-rc.1`). Rejected alternatives:
   `snapshot.version_template` (snapshot mode never publishes); human-cut
   tags (the non-goal above).
5. **Build matrix.** One build entry: `./cmd/strata` → binary `strata`,
   `CGO_ENABLED=0` (all dependencies — hcl/v2, go-mssqldb, go-cty — are pure
   Go, so all six targets cross-compile without qemu), `-trimpath`, ldflags
   `-s -w`; `goos: [linux, darwin, windows]` × `goarch: [amd64, arm64]`.
   Archives named `strata_<version>_<os>_<arch>`, Windows overridden to `zip`
   (tar.gz elsewhere), `checksums.txt` with goreleaser's default name. No
   `before` hooks — the module cache comes from setup-go.
6. **Lint configuration.** `.golangci.yml` on the v2 schema: the default set
   enabled explicitly (errcheck, govet, ineffassign, staticcheck, unused) plus
   gofmt and goimports formatters, since the code standards require
   gofmt/goimports-clean code. Precondition enforced by task 1.1: the linter
   must exit 0 on the current tree before the workflow references it; findings
   get minimal fixes or exclusions with a WHY comment — never a weakened
   standard.
7. **Permissions and pinning.** `ci.yml`: `permissions: contents: read`.
   `release.yml`: default read; only the goreleaser job gets
   `permissions: contents: write` and `GITHUB_TOKEN` — the single write surface
   in the pipeline. Action majors pinned at implementation time, matching repo
   convention (`openspec-reviews.yml` uses checkout@v4/setup-node@v4).
   setup-go hardcodes `1.27.4` with a keep-in-sync comment because setup-go
   cannot read `mise.toml`.

8. **Windows cross-compilation portability (found by task 3.1's proof).**
   The release matrix includes windows × amd64/arm64, but `internal/cli`
   production code used unix-only syscalls: `syscall.Flock`/`LOCK_EX`/
   `LOCK_NB`/`LOCK_UN` (the apply concurrency lock) and `syscall.O_NOFOLLOW`
   (`init.go`, `plan.go` twice). `go build ./...` on the linux host never
   catches this — only cross-compilation does; the first snapshot run failed
   exactly here (`windows_amd64: undefined: syscall.Flock` et al.). Fix:
   build-tag split with unix paths byte-identical. Apply lock:
   `applylock_unix.go` (`//go:build !windows`) keeps the current flock code
   verbatim; `applylock_windows.go` takes the same non-blocking exclusive
   lock with `syscall.CreateFile` at share-mode 0 and `OPEN_ALWAYS` — a
   second opener fails with ERROR_SHARING_VIOLATION (32; the constant is not
   in stdlib syscall), and the handle is released by `os.File.Close` or
   process exit, preserving flock's no-stale-lock property. Rejected
   alternatives: `golang.org/x/sys/windows.LockFileEx` (new direct dependency
   for one function); a no-op Windows lock (silently drops the concurrent-
   apply guard the refuse-first design depends on); O_EXCL create-locks
   (stale lock files after a crash — no auto-release). `O_NOFOLLOW` becomes
   the `openNoFollow` platform constant: `syscall.O_NOFOLLOW` on unix, `0` on
   Windows with a WHY comment (Windows has no no-follow open flag; symlink
   creation there is privileged and an attacker who can write the directory
   can already tamper with the file directly — accepted, documented gap).
   The error-message contract ("apply already in flight for target %q",
   "cannot open apply lock %s", "cannot lock %s") is preserved verbatim per
   platform. Windows append semantics are real, not emulated: Go's
   `syscall.Open` maps `O_APPEND` without `O_TRUNC` to `FILE_APPEND_DATA`
   (end-of-file writes) and `O_CREAT` to `OPEN_ALWAYS` (no truncation) —
   verified against GOROOT `syscall_windows.go`.

Engine note: no engine-specific logic is added — the engine registry is
untouched; the integration job exercises the existing SQL Server engine through
its own test suites.

## Risks / Trade-offs

- goreleaser v2 requires a tag at HEAD (`ErrNoTag`, `--exact-match`): the
  workflow's tag step owns that contract — idempotent reuse at the same HEAD,
  loud failure when the tag exists at another commit. Task 3.1 proves the
  flow on a real local branch before merge.
- SQL Server container startup flakiness — health-check retries plus a job
  timeout; the job is separate so a container hiccup never masks a unit failure.
- Lint/formatter findings on existing code would turn CI red immediately —
  task 1.1 runs the linter locally first; the workflow only lands once green.
- Re-pushing the same `release/*` branch re-runs goreleaser and updates the
  existing GitHub Release for that version (assets replaced) — accepted; the
  branch is the release knob.
- Coverage stays below the 90% standard by choice (report-only); ratcheting the
  gate is a later change, not smuggled in here.
- Tool drift (golangci-lint, goreleaser, action majors) — pinned to current
  stable majors at implementation; automated dependency bumps are out of scope.
- Windows runtime paths are compile-verified only (no Windows host in this
  environment); their semantics follow the documented NT/Go behavior cited
  from GOROOT sources (share-0 exclusion, `FILE_APPEND_DATA` append,
  `OPEN_ALWAYS` disposition). The flock-simulating test files
  (`apply_test.go`, `history_test.go`) stay unix-only; Windows test
  compilation is out of pipeline scope.