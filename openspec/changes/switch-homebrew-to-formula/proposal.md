# Proposal

## Why

Homebrew cask installations are quarantined on macOS, so Gatekeeper refuses to
run the unsigned strata binary ("could not verify it is free of malware") — the
cask path delivered by the archived `add-homebrew-tap` change is broken for
every user on current macOS. Homebrew has removed `--no-quarantine` for casks
(homebrew/brew#20755) and, from 2026-09-01, stops shipping casks that fail
Gatekeeper, so the cask cannot be fixed in place; formula installations are not
quarantined, and an unsigned binary installed via a formula runs without any
Gatekeeper check — a free fix versus $99/year Developer ID signing plus
notarization for the cask route.

## What Changes

- **Replace the `homebrew_casks` section in `.goreleaser.yaml` with a `brews`
  section**: a formula named `strata` generated into a `Formula/` directory,
  multi-platform (`on_macos`/`on_linux` blocks with Intel/arm guards, per-platform
  `url` + `sha256`, install via `bin.install "strata"`), keeping the same
  repository (owner `codentient`, name `homebrew-tap`), `HOMEBREW_TAP_TOKEN`
  token, homepage, description, and license string ("Apache-2.0 with Commons
  Clause"). `skip_upload: auto` stays: only stable releases reach the tap.
- **Update `codentient/homebrew-tap`**: delete `Casks/strata.rb`; add
  `Formula/strata.rb` for v0.1.0 with sha256 values taken from the v0.1.0
  release `checksums.txt` (release artifacts are the source of truth — a local
  rebuild is not reproducible); update the tap README install instructions.
- **Update strata docs** (`README.md`, `docs/user-guide.md`): the install
  command becomes `brew install codentient/tap/strata` (no `--cask`); reword
  prose that says "cask"; note that users who previously installed the cask
  should run `brew uninstall --cask codentient/tap/strata` first.
- **No change to `.github/workflows/release.yml`**: same `HOMEBREW_TAP_TOKEN`
  env and same goreleaser-action invocation.
- Accepted tradeoff: goreleaser's `brews` section was deprecated in v2.10 in
  favor of casks; deprecated options are only removed on major versions, and the
  pinned v2.20.6 emits a deprecation warning while still generating a valid
  formula (verified locally). Casks simply cannot serve unsigned binaries on
  current macOS, so the deprecation is the price of a working install.

Does NOT change: the CI gate, versioning and tag derivation, prerelease
behavior, the Windows distribution channel (GitHub Releases), CLI commands,
exit codes, artifacts, or any engine logic.

In v0.1 scope: this is distribution/packaging infrastructure for the v0.1
SQL Server-only CLI. Engines covered: none; distribution-only change — SQL
Server engine behavior is untouched. No deferred features are smuggled in.

## Capabilities

### New Capabilities

None — distribution-only change. This change declares `skip_specs: true` in
its `.openspec.yaml`: the specs (`schema-alignment-workflow`,
`schema-declaration`, `sql-server-schema-diff`) describe CLI commands,
declaration semantics, and diff/apply behavior, none of which change here. The
install channel is packaging, not behavior, so no delta spec is written.
(Precedent: archived changes `add-homebrew-tap` and `add-ci-release-pipeline`,
both `skip_specs: true`.)

### Modified Capabilities

None — no spec-level requirement changes; engine coverage is none (zero engine
impact).

## Impact

- Repository-only config and docs changes: `.goreleaser.yaml` (`homebrew_casks`
  replaced by `brews`), `README.md` and `docs/user-guide.md` (install
  instructions and prose). `.github/workflows/release.yml` unchanged.
- One external repository updated: `codentient/homebrew-tap` (remove
  `Casks/strata.rb`, add `Formula/strata.rb` for v0.1.0 from release
  checksums, update README).
- User-visible install change: `brew install codentient/tap/strata`; existing
  cask installs must be uninstalled first (documented). No API, CLI, or
  artifact-format change — the formula serves the same release archives the
  cask did.
- The tap is updated only on stable releases; prereleases never touch it.
- No changes to CLI behavior, exit codes, or database-state handling.
