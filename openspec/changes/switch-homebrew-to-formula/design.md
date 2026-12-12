# Design

## Context

See proposal.md — Why. Current state: `.goreleaser.yaml` publishes a Homebrew
**cask** (`homebrew_casks`, directory `Casks`) to `codentient/homebrew-tap` on
each stable release using the `HOMEBREW_TAP_TOKEN` secret; v0.1.0 is released
and the tap carries `Casks/strata.rb`. Cask installations are quarantined on
macOS, so Gatekeeper refuses the unsigned strata binary; Homebrew removed
`--no-quarantine` for casks and stops shipping Gatekeeper-failing casks from
2026-09-01 (homebrew/brew#20755). Formula installations are not quarantined.
The release workflow pins goreleaser v2.20.6, whose `brews` section
(deprecated in v2.10, functional through v2.x) generates and pushes a formula.
Verified locally: a snapshot run of a `brews` config produces a valid
multi-platform `Formula/strata.rb` (`on_macos`/`on_linux` blocks with Intel/arm
`Hardware::CPU` guards, per-platform `url` + `sha256`, install guessed as
`bin.install "strata"`), ruby-syntax clean.

## Goals / Non-Goals

**Goals:**

- `brew install codentient/tap/strata` installs strata on macOS and Linux
  without a Gatekeeper warning, unsigned.
- Keep goreleaser generating and pushing the tap artifact on every stable
  release: same token, same stable-only policy (`skip_upload: auto`).
- Seed the already-released v0.1.0 into the tap so the formula works today.
- Align README and user guide with the new install command.

**Non-Goals:**

- No signing or notarization; no homebrew-core submission (strata is
  source-available, not OSI open source).
- No change to `.github/workflows/release.yml`, versioning, tag derivation, or
  prerelease policy.
- No Windows channel change (GitHub Releases remains the Windows channel).
- No CLI, exit-code, artifact-format, or engine behavior change.

## Decisions

1. **Formula instead of cask.** Cask installs are quarantined, so Gatekeeper
   blocks the unsigned binary; formula installs are not quarantined, so no
   Gatekeeper check runs. Alternatives rejected: Developer ID + notarization
   ($99/yr, and trust remains vendor-dependent); per-user `xattr` /
   Developer-Tools workarounds (friction, and Homebrew is moving against
   them); ad-hoc signing (free, but does not satisfy the notarization check —
   the warning stays).
2. **goreleaser `brews` section despite the v2.10 deprecation.** It preserves
   the existing generate-and-push automation and single-source formula
   generation; deprecated options are removed only on major versions, and the
   pinned v2.20.6 generates a valid formula (snapshot-verified). Alternatives
   rejected: hand-written formula plus a release-workflow update script
   (custom-script drift and a new failure mode; loses generation from the same
   artifact metadata goreleaser uploads); manual per-release bump
   (error-prone). The deprecation risk is accepted and recorded below.
3. **Seed the v0.1.0 formula manually from the release `checksums.txt`.**
   v0.1.0 predates the formula; waiting for the next release leaves installs
   broken today. The sha256 source of truth is the v0.1.0 release
   `checksums.txt` — a local rebuild is not reproducible (verified: snapshot
   shas differ from release shas). The file content matches goreleaser's own
   template output for v0.1.0 (structure verified via the snapshot run;
   version and archive names de-suffixed). `Casks/strata.rb` is deleted in the
   same tap commit so the tap serves exactly one artifact type and
   `brew install --cask` fails loudly instead of installing a quarantined
   binary.
4. **`release.yml` unchanged.** The `brews` pipe consumes the same
   `HOMEBREW_TAP_TOKEN` and `GORELEASER_CURRENT_TAG` environment and the same
   goreleaser-action invocation the cask pipe consumed.
5. **Migration note for existing cask users.** Docs instruct
   `brew uninstall --cask codentient/tap/strata` before
   `brew install codentient/tap/strata`: a leftover cask keeps a quarantined,
   Gatekeeper-blocked copy of the binary on PATH.

Engine coverage: none — distribution-only change. No engine-specific logic is
added or touched, so the engine-registry rule has no exception to justify.

## Risks / Trade-offs

- **goreleaser v3 may remove `brews`** (deprecated since v2.10). Mitigation:
  v2.20.6 is pinned in `release.yml` and upgrades are deliberate; if v3
  removes it, the fallback is a hand-written `Formula/strata.rb` plus a
  workflow update step.
- **Deprecation warning in every release log** ("you are using deprecated
  options"). Noise only; the formula is still generated and pushed.
- **Third-party tap only.** The formula will not enter homebrew-core (the
  license is not OSI open source); distribution stays tap-based, exactly as
  the cask was.
- **Existing cask installs need a manual migration** (documented in README and
  user guide).
- **v0.1.0 formula sha256 values come from the release `checksums.txt`,** not
  regenerated locally: they equal both the release `checksums.txt` entries and
  the retired cask's sha256 entries (cross-checked), so artifact integrity is
  unchanged by the switch.