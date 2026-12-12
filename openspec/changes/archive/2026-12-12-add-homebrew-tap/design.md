# Design

## Context

See proposal.md — Why. Current state that shapes the approach (verified
2026-12-12):

- Release pipeline: `.github/workflows/release.yml` runs on `release/**`
  pushes — CI gate, then goreleaser-action v2.20.6 with `GITHUB_TOKEN` and
  `GORELEASER_CURRENT_TAG` derived from the branch name. `.goreleaser.yaml`
  builds `strata` for darwin/linux/windows × amd64/arm64 into
  `strata_<version>_<os>_<arch>` archives (windows zip) plus `checksums.txt`,
  with `release.prerelease: auto`.
- No git tags and no GitHub Releases yet; no `homebrew-*` repository exists
  under the `codentient` org (checked via `gh repo list`).
- homebrew/core requires a DFSG-compatible licence
  (docs.brew.sh/Licence-Guidelines); strata is Apache-2.0 WITH Commons Clause
  (LICENSE), which restricts Selling — incompatible. A project tap carries no
  such restriction.
- goreleaser deprecated the `brews` (formula) config in v2.10 in favor of
  `homebrew_casks` (Homebrew team guidance: formulas build from source;
  prebuilt binaries belong in casks). Verified against the pinned v2.20.6:
  `goreleaser check` fails a config carrying a `brews` section ("uses
  deprecated properties") and passes one carrying `homebrew_casks`.
- Cask `binary` artifacts work on macOS and Linux (docs.brew.sh/Cask-Cookbook)
  — the cask covers the darwin/linux × amd64/arm64 matrix; Windows has no
  Homebrew and stays on GitHub Releases.
- goreleaser pushes to a tap with a token; the workflow's `GITHUB_TOKEN` is
  scoped to `codentient/strata` only and cannot write another repository
  (goreleaser docs, homebrew_casks "GitHub Actions"). A separate token is
  required.
- Dev host: Linux (Arch), no Homebrew installed, `ruby` available (cask syntax
  check), `gh` authenticated with `repo` scope.
- OpenSpec gate: the change declares `skip_specs: true`; `node
  openspec/review.mjs specs add-homebrew-tap` returns `4f53cda1…` (sha256 of
  the empty snapshot) — the `specsSha256` for task receipts.

## Goals / Non-Goals

**Goals:**

- Users install strata through Homebrew from a project-owned tap: one
  documented command, stable releases only.
- The tap's cask is generated and pushed by the existing goreleaser release
  pipeline — no second maintenance path, no manual sha256 upkeep.
- The mechanism is proven locally before merge (config check, cask content,
  push, install) and cleaned up.

**Non-Goals:**

- Scoop (stays deferred, per the archived add-ci-release-pipeline change);
  homebrew-core submission; official homebrew-cask submission.
- Code signing/notarization (unchanged from today's release channel).
- Versioned casks (goreleaser Pro), `livecheck`, caveats, dependencies.
- Any change to CI, versioning/tag derivation, prerelease behavior, Windows
  distribution, CLI behavior, or engine logic.

## Decisions

1. **Vehicle: project-owned tap `codentient/homebrew-tap`.** homebrew/core is
   foreclosed by the licence (Context); a tap is goreleaser-native and follows
   the org convention (goreleaser's own tap is `goreleaser/homebrew-tap`).
   Public, seeded with a README; `Casks/strata.rb` is generated per release.
   Rejected: homebrew-core submission (DFSG incompatibility; core's review
   process targets established open source); official homebrew-cask
   (Acceptable-Casks process, app-oriented — still a separate submission).

2. **Package type: cask via `homebrew_casks`, not a hand-written formula.**
   The pinned goreleaser v2.20.6 rejects `brews` (verified) and natively
   generates and pushes casks; a cask `binary` artifact covers macOS and
   Linux. A hand-written `Formula/strata.rb` would work in Homebrew, but
   nothing in the pinned toolchain generates or maintains it — manual
   per-release version+sha256 upkeep, the exact pattern the Homebrew team
   deprecated. Rejected: hand-written formula (maintenance without tooling).

3. **Cask config** (`.goreleaser.yaml`, `homebrew_casks` section):
   `name: strata`; `directory: Casks` (explicit default);
   `repository: {owner: codentient, name: homebrew-tap, token:
   '{{ .Env.HOMEBREW_TAP_TOKEN }}'}`; `homepage:
   https://github.com/codentient/strata`; `description: Declarative schema
   alignment for SQL Server` (README tagline); `skip_upload: auto` — a tag
   carrying a prerelease component (the existing `-rcN` flow) never touches
   the tap; only stable releases publish. `binaries` omitted: the default is
   the cask name = `strata` = the binary at the archive root. No `license`
   field — the cask language has no licence stanza; disclosure stays in
   README/docs/LICENSE. No `caveats`/`dependencies` — the binary is static
   (`CGO_ENABLED=0`) with no runtime dependency. goreleaser derives the
   per-OS/arch `url`+`sha256` blocks from the existing archives; windows
   archives are not part of the cask (verified in task 3.1).

4. **Token: fine-grained PAT as `HOMEBREW_TAP_TOKEN`.** Scope: repository
   access `codentient/homebrew-tap` only, permission Contents: Read and
   write. Created once by the maintainer through GitHub's web UI (fine-grained
   PATs have no API/CLI creation path) and stored as the `HOMEBREW_TAP_TOKEN`
   repository secret; `release.yml` passes it to the goreleaser step env and
   fails fast — before anything publishes — when the secret is empty. Failure
   mode when unset/wrong at release time: goreleaser's push fails loudly
   (its documented "resource not accessible by integration"); the guard keeps
   the release from half-publishing. Rejected: classic PAT (broader scope than
   needed); SSH deploy key (goreleaser's `git.url`+`private_key` path — more
   moving parts, no gain for a public tap); reusing `GITHUB_TOKEN` (repo-scoped;
   cannot write another repository).

5. **Tap repo seeding.** Create `codentient/homebrew-tap` public via `gh`,
   default branch `main`, seeded with a README (what the tap is, the install
   command, source link, licence note) before any goreleaser push — goreleaser
   clones and commits onto an existing branch; the seed push also proves the
   maintainer credential write access that task 3.2 relies on.

6. **User-facing install shape.** Documented command:
   `brew install --cask codentient/tap/strata` (fully qualified — no separate
   `brew tap` step). The exact form (flag necessity, tap-first variant) is
   verified against real Homebrew in task 3.3; docs quote the verified form.
   Until the first stable release the tap carries no cask — the tap README and
   strata docs state the command applies to stable releases (accepted; the tap
   is inert until then).

7. **End-to-end proof, local before merge.** Static (3.1): `goreleaser check`
   on the final config; rendered cask passes `ruby -c`; `url`/`sha256` blocks
   match archive naming + `checksums.txt`; darwin/linux coverage only. Live
   (3.2–3.3): throwaway stable release `v9.9.9` — built from a clean
   throwaway clone at HEAD with the worktree state overlaid and committed in
   the clone (goreleaser release refuses a dirty worktree, and the real
   v0.0.1 release+tag already exist and must not be touched) — via goreleaser
   with ambient `gh` credentials (`GITHUB_TOKEN` + `HOMEBREW_TAP_TOKEN` passed
   via env, never written to a file), proving the real publish+push path; verify
   the pushed `Casks/strata.rb` (version, resolvable URLs, sha256 vs the
   release's checksums); attempt a real `brew install --cask` + `strata
   --help` with a time-boxed Homebrew bootstrap on this host; then full
   cleanup (delete throwaway release+tag, reset the tap to the seed, verify).
   Snapshot mode is used first where it renders the cask (renders without
   publishing). Fallbacks are declared in-task; a limitation is reported, never
   silently passed.

8. **Docs land with the verified shape.** README gets an "## Install" section
   (Homebrew command; stable-releases-only note; Windows via GitHub Releases;
   build from source) and the user guide's Requirements lists the Homebrew
   route first — both quoting the command verified in 3.3, not a hoped-for
   form. Config edits keep the repo's hygiene standards (pinned versions, WHY
   comments where non-obvious, e.g. the fail-fast guard and `skip_upload`).

Engine note: no engine-specific logic is added — the engine registry is
untouched; this is delivery infrastructure. The SQL Server engine's coverage
is unchanged and remains guarded by the existing CI unit/integration gates
(no Go source changes in this change).

## Risks / Trade-offs

- **Throwaway public artifacts during proof**: the v9.9.9 release, its tag
  (which carries overlay commit 15ab5e1, left dangling on origin after
  deletion), and the tap's cask commit exist briefly on public org repos;
  task 3.3 deletes/resets them and verifies the cleanup — including that the
  real v0.0.1 release+tag (predating this change) remain untouched. Accepted
  for proving the real chain; the alternative (static-only) would leave the
  push path unproven.
- **Unsigned binaries**: macOS Gatekeeper — Homebrew-downloaded artifacts do
  not carry `com.apple.quarantine` (brew downloads without it), so a plain
  CLI cask installs and runs unsigned, as formula-era taps have always done;
  goreleaser's signing/notarization guidance targets `.app` bundles. Browser
  direct downloads keep today's behavior. Accepted.
- **`skip_upload: auto` prerelease behavior** is documented goreleaser
  behavior, not exercised locally (an rc proof would need a second throwaway
  release); the rc flow otherwise keeps its existing GitHub-release behavior.
  Noted, low risk.
- **PAT secret is user-side and web-UI-only**: if unset by the first stable
  release, the release job fails fast with a clear error (guard) and nothing
  half-publishes; the maintainer step is documented in the docs and the final
  report.
- **No Homebrew on the dev host**: the live install proof may not run
  locally; time-boxed bootstrap attempt, else the limitation is reported —
  cask content and push are still proven.
- **Command-form uncertainty** (`--cask` flag, fully-qualified resolution):
  resolved empirically in 3.3 before docs are written (4.1 depends on it).
- **Tool drift**: goreleaser stays pinned at v2.20.6 (existing pin); the
  `homebrew_casks` shape is verified against that exact version (check passes;
  task 3.1 re-verifies the final config).