# Tasks

## 1. goreleaser config

- [x] 1.1 Replace the `homebrew_casks` section in `.goreleaser.yaml` with a `brews` section (name `strata`, `directory: Formula`, `skip_upload: auto`, repository `codentient/homebrew-tap` with the `HOMEBREW_TAP_TOKEN` token, homepage, description, license "Apache-2.0 with Commons Clause"); verify with a goreleaser v2.20.6 `release --snapshot --skip=publish` run (exit 0) that writes `dist/homebrew/Formula/strata.rb` with four platform url/sha256 blocks and `bin.install "strata"`, plus `ruby -c` on the formula — `goreleaser check` reports the config valid but deprecated, the accepted `brews` tradeoff (design decision 2) (no production code; coverage N/A).

## 2. Tap

- [x] 2.1 In `codentient/homebrew-tap` delete `Casks/strata.rb`, add `Formula/strata.rb` for v0.1.0 with sha256 values from the v0.1.0 release `checksums.txt`, and update the tap README install and layout sections; verify the tap tree has no `Casks/`, `ruby -c` passes on the formula, and all four sha256 values equal the v0.1.0 `checksums.txt` entries (no production code; coverage N/A).

## 3. Docs

- [x] 3.1 Update `README.md` and `docs/user-guide.md` install sections to `brew install codentient/tap/strata` (no `--cask`), reword cask prose to formula, and add the cask-uninstall migration note; verify `grep -rn -- '--cask' README.md docs/` returns only the migration note (no production code; coverage N/A).