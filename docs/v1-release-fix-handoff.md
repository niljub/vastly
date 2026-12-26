# v1.0 release-fix handoff (2026-12-26)

**NO-GO. This commit is a handoff, not an implementation.** Start from the reviewed head `ddc776cf68f1572e81416020a1a9e4d95a20ed5a` of [PR #1](https://github.com/niljub/vastly/pull/1), source branch `cursor/build-vastly-cli-1542`. This branch is stacked on that feature branch; do not merge to main or publish a release while gates remain open.

## Prior partial work

Astra Ultra reported a separate **local-only** worktree branch `codex/v1-lease-safety`: session locking; durable create/reconciliation records and identity checks; preserved unresolved recovery state; initial race checks and compiled CLI SSH cancellation checks passing; private endpoint settings migration in progress. The session stopped due to the plan allowance before publishing. **Those code changes are not in this GitHub handoff branch and have not been independently verified.** Do not assume any ticket is fixed from the local progress report. If a patch becomes available, review and integrate only compatible changes after comparing against your current head; avoid duplicate work or overwriting another agent's commits.

## Priority 0 — release blockers

- [#2](https://github.com/niljub/vastly/issues/2), [#3](https://github.com/niljub/vastly/issues/3), [#4](https://github.com/niljub/vastly/issues/4), [#6](https://github.com/niljub/vastly/issues/6): enforce session ownership and concurrency before side effects. Durable account-scoped rental journal, reconcile ambiguous creation/restart before replacing, require reliable authoritative verification of cleanup and ownership, retain unresolved state. No accidental replacement or deletion of another live instance; refusal cannot destroy a session. Add positive and negative regression coverage.
- [#10](https://github.com/niljub/vastly/issues/10), [#18](https://github.com/niljub/vastly/issues/18): one bounded cancellation budget for create/waits/SSH handshake/channel open/probes/cleanup. Interrupted startup must not publish readiness or strand an untracked rented instance. Verify with disposable synthetic peer and provider fixtures.

## Priority 1

- [#5](https://github.com/niljub/vastly/issues/5) (open): enforce allocation-inclusive price/cap, fresh consent before changed terms, reconcile actual returned rate and estimated spend; reject invalid limits.
- [#9](https://github.com/niljub/vastly/issues/9): redact diagnostics consistently, send only necessary credentials, private state/config, preserve accepted maintainer tradeoffs.
- [#13](https://github.com/niljub/vastly/issues/13): preserve existing configuration on failed startup and unrelated session cleanup; no stale child-process endpoint. Verify the proposed private endpoint file against existing documented workflow.
- [#14](https://github.com/niljub/vastly/issues/14) (open): detect tunnel loss while the CLI is alive; surface it; make recovery/cleanup explicit and durable.
- [#7](https://github.com/niljub/vastly/issues/7), [#8](https://github.com/niljub/vastly/issues/8), [#12](https://github.com/niljub/vastly/issues/12): per-device fit and backend compatibility, complete pinned model artifacts/access, correct model identity and valid completion/tool readiness before publishing endpoint.
- [#15](https://github.com/niljub/vastly/issues/15), [#16](https://github.com/niljub/vastly/issues/16): pin toolchain and release-scanning inputs; independent binary advisory review and third-party notices; version/provenance parity, authentic checksums, tagged install and rollback. Reproducible snapshots were already observed at the audited head, but this alone is not release readiness.
- [#17](https://github.com/niljub/vastly/issues/17): exact catalog identity must not silently fall back to another repository; validate filters and reported download estimates.

## Review and verification

Prior audited disposition: #11 and #19 fixed; #5 and #14 open; #2–4, #6–10, #12–13, #15–18 partial (14). Preserve #11/#19 regressions. The audit used 75 synthetic scenarios on packaged and race builds and reported passing Go unit/race/vet/mod/build/CI and reproducible six-target snapshots. These results refer only to the audited revision. See [previous consolidated review](https://github.com/niljub/vastly/pull/1#issuecomment-8077739131) and the existing GitHub issues. The fresh audit/evidence are available from the owner.

Work in small verified commits on this handoff branch. Use disposable local fixtures only (no real provider calls, rentals, credentials, billing, or external security testing). Run actual CLI regression tests, unit/race/vet/build, and applicable distribution checks against the final exact head. Document limitations and obtain a fresh independent review before any release decision. Native Windows/macOS operation, live provider/GPU accounting and actual public tagged install remain outside synthetic verification and require separate authorization/release planning.

Do not force-push, modify PR #1 directly, close issues, merge or tag a release as part of this handoff.
