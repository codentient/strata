---
description: Plan, implement, or archive a reviewed Strata OpenSpec change.
argument-hint: <plan|apply|archive> <change> [approved intent]
---

Use the Strata workflow below for: $ARGUMENTS

Run commands from the repository root. Read `openspec/config.yaml`. Use the change name and approved intent from the user or prior decisions; clarify only unresolved decisions that affect scope. Use `openspec status --change <name> --json` and `openspec instructions <artifact> --change <name> --json` for artifact state, paths, and rules. If a delegate is unavailable, reports findings or insufficient evidence, or fails to complete, do not substitute your own approval. Resolve the cause and get a clean review before proceeding.

## Plan

1. If this is a new change, scaffold it with `openspec new change <name>`. For a missing proposal, dispatch `strata-proposer` with the scaffolded name and the user's approved intent, v0.1 scope, and engine coverage. Check the returned file against the brief. Do not write the proposal yourself.
2. Draft the delta specs from the proposal and instructions. For each new or changed delta, capture its SHA-256, dispatch `strata-redteam` with the exact path and any affected main spec paths, and wait for its result. Fix findings and re-review the new revision. Record clean results in `reviews.json` under `specs`, keyed by change-relative path (e.g. `specs/migration-apply/spec.md`). Each value is the reviewer's `outcome` and `summary` plus `sha256` from before review. Never copy a receipt to a new revision without re-review.
3. For a change with no spec-level impact, use OpenSpec's `skip_specs: true` marker and do not invent a delta. Run `node openspec/review.mjs specs <name>` to confirm that every delta has current evidence (or that specs are explicitly skipped). Only then write design and tasks from OpenSpec's instructions. Use stable IDs such as `1.1`, one checkbox per line, and include verification in that line. Run `openspec validate <name> --type change --strict` before presenting the plan.

## Apply

1. Obtain `openspec instructions apply --change <name> --json`, read the named artifacts, and run `node openspec/review.mjs specs <name>` before implementation. Save the returned digest as `specsSha256` for the task review. Do not proceed on stale or missing spec reviews.
2. Take Git tree snapshots immediately before and after each task using a temporary index (`GIT_INDEX_FILE` pointing at a new path; `git read-tree HEAD`, `git add -A`, then `git write-tree`). Diff the two trees with `git diff --binary <before> <after> -- <task paths>`, including additions and deletions. Inspect the diff for unrelated edits; never stage work in the user's index. Store the exact diff in a shared `local://` artifact and hash those bytes. For a verification-only task the snapshot may be empty; still send the reviewer the tested source or artifact paths.
3. Run the task's checks for every engine it covers. Dispatch `strata-redteam` with the exact diff snapshot, numbered task text, governing spec paths and scenarios, and actual test commands and results per engine. Fix findings, rerun affected checks, and have the final diff reviewed. A missing engine test or missing review keeps the checkbox open.
4. Confirm the task text and spec digest did not change during the review. Add the receipt below under `tasks` in `openspec/changes/<name>/reviews.json`, keyed by task ID. Preserve other receipts. Use only commands that passed, with actual result summaries, and an empty engine list for a non-engine check. Use canonical engine names from `openspec/config.yaml`.

   ```text
   reviews.json
     specs: { "<change-relative spec path>": { outcome, summary, sha256 } }
     tasks: { "<task ID>": { outcome, summary, task, specsSha256, diffSha256, checks } }
   ```

   `task` is the exact checkbox text after the brackets, including the ID. `outcome` and `summary` come from the reviewer. Each entry in `checks` has `command`, `exitCode`, `engines` (array), and `result`. The parent writes receipts; never invent review or test evidence.
5. Run `node openspec/review.mjs complete <name> <task-id>` to mark the task done. Do not edit completion markers directly. If implementation changes after approval, reopen the affected tasks and re-review. Review all affected completed tasks again if their delta specs change. Report the engines actually tested.

## Archive

1. Archive only when authorized by the user. Read `openspec instructions archive --change <name> --json`. Examine affected requirements in the current main specs and reviewed deltas; ensure the result will retain engine coverage. Do not merge specs or move the change by hand.
2. Run `node openspec/review.mjs archive <name>`. It refuses missing or stale evidence, incomplete tasks, and strict validation failures before calling OpenSpec to merge and archive. Do not fall back to `openspec archive` if the gate fails.
3. Verify engine coverage in the resulting main specs and run `node openspec/review.mjs audit`. Report the archive path and check results. The `review-evidence` CI job also audits completed and archived work, including archives created outside this workflow. Make that job a required check to enforce the policy on merges.
4. Update the developer and user documentation to match the merged main specs — aligned once, here, when the change is archived and proven (nothing mid-flight, no redos: docs never lag the source of truth at the one moment it becomes final). Verify that the docs cover the merged commands, exit codes, review gate, artifacts and history, supported scope, and engine names; update them or, if none exist, name that gap explicitly in the report. Never invent documentation to satisfy this step.
