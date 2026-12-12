# Proposal

## Why

Strata has no Homebrew install path: today the only install routes are the
prebuilt binaries attached to GitHub Releases and building from source with Go.
The archived `add-ci-release-pipeline` change explicitly deferred Homebrew/Scoop
taps as a non-goal; this change delivers the Homebrew half (Scoop remains
out of scope).

`homebrew/core` is not viable: its licence guidelines require formulae to use a
licence compatible with the Debian Free Software Guidelines, and strata is
Apache-2.0 WITH the Commons Clause, which restricts Selling and is therefore
incompatible. A project-owned tap has no such restriction and is the standard,
goreleaser-supported distribution mechanism.

## What Changes

- **Create the tap repository** `codentient/homebrew-tap` under the
  `codentient` organisation (public, seeded with a README). No such repository
  exists today; it must exist before the first release can push to it.
- **Add a `homebrew_casks` section to `.goreleaser.yaml`**: a cask named
  `strata`, generated into a `Casks/` directory, with homepage and description,
  publishing the prebuilt release archives as `binary` artifacts (cask binary
  artifacts work on both macOS and Linux, covering the existing darwin/linux ×
  amd64/arm64 release matrix; Windows stays on GitHub Releases — Homebrew does
  not cover Windows). The cask is pushed to the tap repository on each release;
  the tap repository and token come from goreleaser config/environment.
  `skip_upload: auto` skips tags carrying a prerelease component, so
  `release/vX.Y.Z-rcN` never touches the tap — only stable releases are
  published, consistent with the existing prerelease behavior.
- **Pass the tap token through `.github/workflows/release.yml`**: goreleaser
  pushes with a token, and the workflow's default `GITHUB_TOKEN` is scoped to
  `codentient/strata` only and cannot write another repository. A separate
  fine-grained personal access token with `contents:write` on the tap
  repository, stored as a repository secret (e.g. `HOMEBREW_TAP_TOKEN`), must
  be passed to goreleaser. Creating the token is a one-time web-UI step the
  maintainer performs; the change documents the setup.
- **Add install instructions** to `README.md` and `docs/user-guide.md`: after a
  stable release, `brew tap codentient/tap` followed by installing the cask
  (exact command shape settled in design; stated as a tap-based install).

Does NOT change: the CI gate, versioning and tag derivation, prerelease
behavior, the Windows distribution channel, CLI behavior, exit codes, or any
engine logic. The archived change's deferral of Scoop stands.

In v0.1 scope: this is delivery infrastructure for the v0.1 SQL Server-only
CLI. Engines covered: SQL Server — no engine behavior changes.

## Capabilities

### New Capabilities

None — delivery infrastructure only. This change declares `skip_specs: true`
in its `.openspec.yaml`: no spec-level behavior changes, so no delta specs are
written.

### Modified Capabilities

None.

## Impact

- Repository-only config and docs changes: `.goreleaser.yaml` (new
  `homebrew_casks` section), `.github/workflows/release.yml` (tap token
  plumbing), `README.md` and `docs/user-guide.md` (install instructions).
- One new external repository: `codentient/homebrew-tap`, created once, public,
  seeded with a README.
- One one-time user-side secret: a fine-grained PAT stored as `HOMEBREW_TAP_TOKEN`
  with `contents:write` on the tap repository.
- The tap is updated only on stable releases; prereleases never touch it.
- No changes to CLI behavior, exit codes, or database-state handling.
