# Proposal

## Why

Strata has no automated build, lint, test, or coverage gate, and no release
publishing today: builds and tests run only on a developer's machine, and
releases would be cut manually with nothing ensuring the shipped binary passes
the repo's checks. v0.1 is feature-complete enough to need a pipeline that
guards every change and publishes the `strata` binary reproducibly.

## What Changes

- **Add a CI workflow** (new file under `.github/workflows/`) running on pushes
  and pull requests against `main`:
  - Build (`go build ./...`) and vet (`go vet ./...`) with the pinned Go
    toolchain from `mise.toml`.
  - Lint via golangci-lint, configured by a new `.golangci.yml` at the repo
    root.
  - Unit tests (`go test ./...`) with coverage reported to the job summary and
    uploaded as an artifact. Coverage is report-only — no pass/fail threshold
    gate — because the current measured state is 85.9% total (internal/sqlserver
    76.1%, internal/publish 81.4%), below the repo's 90% standard; making the
    gate report-only records the gap without blocking merges.
  - Integration tests (`go test -tags=integration ./...`) in a separate job
    against a SQL Server 2022 service container, with the DSN passed via
    `STRATA_MSSQL_DSN`. The live suites create and drop their own dedicated
    databases; the DSN never lands in files or artifacts.
- **Add a release workflow** (new file under `.github/workflows/`) using
  goreleaser, configured by a new `.goreleaser.yaml` at the repo root:
  - Triggered only by pushes to `release/*` branches (e.g. `release/v1.2.3`);
    no other branch or tag can produce a release.
  - Version derived from the branch name: `release/v1.2.3` → version `v1.2.3`.
    A `-rc1`-style suffix marks a GitHub prerelease. No manual tag cutting —
    CI applies the version tag to the branch HEAD (goreleaser v2 derives the
    version from tags; it removed `version_templates`).
  - Publishes `strata` archives for macOS, Linux, and Windows on both arm64
    and amd64, with checksums.
- Both workflows are new files; the existing `openspec-reviews.yml` workflow is
  left untouched.

In v0.1 scope: this is delivery infrastructure for the v0.1 SQL Server-only
CLI. Engines covered: SQL Server (integration tests run against a SQL Server
2022 service container; no engine behavior changes).

## Capabilities

### New Capabilities

None — this change is build/release infrastructure only. It declares
`skip_specs: true` in its `.openspec.yaml`: no spec-level behavior changes, so
no delta specs are written.

### Modified Capabilities

None.

## Impact

- Repo-only infrastructure: two new workflow files under `.github/workflows/`,
  plus new `.golangci.yml` and `.goreleaser.yaml` configs at the repo root and
  a `dist/` entry in `.gitignore` for goreleaser's output directory.
- No changes to CLI behavior, exit codes, or database-state handling. The
  binary's source receives only mechanical, behavior-preserving lint fixes
  (explicitly ignored error returns, dead-assignment removal, equivalent
  rewrites) required to make the new lint gate pass on the current tree.
- CI will require GitHub-hosted resources (SQL Server 2022 service container);
  the release workflow will need write permissions (contents: write —
  goreleaser's release creation and the CI-applied version tag), scoped to the
  release workflow only.
- The existing `openspec-reviews.yml` workflow (PR + push to main audit) is
  unaffected and continues to run independently.
