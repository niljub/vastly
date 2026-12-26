# Release acceptance for PR #21

Baseline `6edee070527dc88783f6aaafc4da10f453c73207`. Release blocked. Run all package tests under the race detector and exercise the packaged CLI after each lifecycle change. Preserve create counts, delete targets, surviving provider rows and journal contents in fixture assertions.

A pending create permits no replacement. A known ID and the unique lease label must agree before deletion. Only authoritative teardown clears recovery state. Explicit null provisioning status must stay distinct from an omitted or malformed field. Pin runtime image identities and test the launch payload.

Sources include [Claude’s findings](https://github.com/niljub/vastly/pull/21#issuecomment-8101395539), [CI](https://github.com/niljub/vastly/actions/runs/51966823630), the packaged CLI review and the [provider schema](https://github.com/vast-ai/docs/blob/main/api-reference/openapi.yaml).

## [#null](https://github.com/niljub/vastly/issues/null) P0: Make rental cancellation and interruption recovery-safe

Baseline status — partial. Regression fixture — undefined.

- [ ] Register one cancellation owner before any create; persist unique account/lease label before request and contract ID as soon as known.
- [ ] Use iterative retries and one bounded cleanup path; reconcile ambiguous creates by label.
- [ ] At each interrupt/timeout/restart point, guarantee confirmed absence or a durable unresolved record and nonzero exit; no second create while unresolved.
- [ ] Add deterministic local provider tests for interrupt before response, during replacement, during serving and restart; repeat under race detector.

## [#null](https://github.com/niljub/vastly/issues/null) P0: Require authoritative instance deletion verification

Baseline status — partial. Regression fixture — undefined.

- [ ] Validate provider response envelopes and IDs; only authoritative absence is success.
- [ ] Distinguish rejected/unknown/transient verification from absence; bounded retries and clear unresolved ID.
- [ ] Retain recovery state and return nonzero until deletion is verified; do not print success prematurely.
- [ ] Add fixtures for 200 failure envelope, 403, 503, malformed/missing status, still present, genuine 404.

## [#null](https://github.com/niljub/vastly/issues/null) P0: Block replacement rentals while create or cleanup is unresolved

Baseline status — partial. Regression fixture — undefined.

- [ ] Treat missing/ambiguous create ID as potentially active, reconcile uniquely labeled provider inventory and persist recovery record.
- [ ] No replacement create before confirmed absence of the prior rental; only retry definitive offer-specific refusals.
- [ ] Honor provider rate limits; use a single bounded attempt/deadline policy.
- [ ] Fixtures prove no duplicate create on unresolved cleanup, timeout, malformed success, 429 or lost response.

## [#null](https://github.com/niljub/vastly/issues/null) P1: Enforce exact hourly cost and consent across initial and fallback offers

Baseline status — partial. Regression fixture — undefined.

- [ ] Quote exact allocation, validate all cost fields and reject invalid/nonfinite/negative caps before side effects.
- [ ] Bind consent to offer, requested allocation and rate; explicit fallback budget or renewed consent required for higher price.
- [ ] Reconcile actual rate immediately, verify removal if outside consent; distinguish quote, actual rate and separately billed transfer/storage.
- [ ] Tests cover fallback, cap=0, cap exceeded, quote/actual discrepancy, decline and rate limits.

## [#null](https://github.com/niljub/vastly/issues/null) P1: Reject ambiguous down targets and isolate concurrent session ownership

Baseline status — partial. Regression fixture — undefined.

- [ ] Reject unsupported arguments or implement a documented explicit ID selector with verified account, exact label and contract identity before any signal/delete.
- [ ] Lock single-session state before side effects or use independent atomic journal records keyed by owner and lease; prevent cross-session overwrites/PID reuse errors.
- [ ] Validate inventory; preview broad `--all` targets and report every independently attempted unresolved ID, preserving recovery state.
- [ ] Tests for wrong ID, unrelated labels/PIDs, shared directory, concurrent down, corrupt state and malformed inventory with zero unintended deletes.

## [#null](https://github.com/niljub/vastly/issues/null) P1: Validate model artifact sizes, backend compatibility and GPU fit before renting

Baseline status — partial. Regression fixture — undefined.

- [ ] Build a validated, versioned manifest shared by pricing and launch; require complete sizes, conservative KV/runtime headroom and supported backend/artifact combination.
- [ ] Validate per-device memory, sharding, rentability, positive IDs and capacity fields before offering or creating a rental.
- [ ] Reject unknown, incompatible, overflow or insufficient fits with reason; neither small-GPU regression reaches consent.
- [ ] Test shipped model/backend combinations, missing config, utilization headroom, multiple GPUs and sparse provider rows.

## [#null](https://github.com/niljub/vastly/issues/null) P1: Resolve complete model shards and gated access before a paid rental

Baseline status — partial. Regression fixture — undefined.

- [ ] Follow trusted pagination, require complete ordered shard family, immutable artifact revisions and access validation before offer search/rental.
- [ ] Distinguish access failures from optional metadata; support gated downloads with appropriately scoped temporary credentials or reject them clearly before renting.
- [ ] Test missing shards, pagination, gated and public artifacts, redirects, authorization failure and access loss without real keys.

## [#null](https://github.com/niljub/vastly/issues/null) P1: Isolate provider and model credentials from unrelated processes

Baseline status — partial. Regression fixture — undefined.

- [ ] Define least-privilege credential boundaries for launch, model access and connectors; do not forward provider credentials to unrelated processes by default.
- [ ] Do not send model-host credentials for public artifacts; use scoped temporary credentials and explicit lifecycle for gated access.
- [ ] Protect credential files, avoid secret-bearing diagnostics and redact all provider error/output paths; default to private storage.
- [ ] Negative tests verify synthetic credential canaries never reach unauthorized payloads, child environments, output or files.

## [#null](https://github.com/niljub/vastly/issues/null) P1: Authenticate SSH host identity and bound handshake/session deadlines

Baseline status — partial. Regression fixture — undefined.

- [ ] Validate expected host key or verified fingerprint using a trusted control channel; reject mismatch before any model credential is transmitted.
- [ ] Apply cancellation/deadlines to connect, handshake, channel open and command execution; bound command output.
- [ ] Test silent peer, mismatched key, expired deadline, failed channel and cleanup; retain local loopback-only tunnel binding.

## [#null](https://github.com/niljub/vastly/issues/null) P1: Fix direct-mode port mapping, transport security and lease lifetime

Baseline status — partial. Regression fixture — undefined.

- [ ] Resolve actual provider port mapping and capacity, validate expected endpoint identity and authenticated transport before connecting.
- [ ] Reject missing mappings and ambiguous endpoints; avoid direct mode by default until proven safe.
- [ ] Define direct session lifetime/heartbeat/cleanup semantics and test them. If disabled for 1.0, update help/README and explicitly reject direct mode before rental.

## [#null](https://github.com/niljub/vastly/issues/null) P1: Prove model endpoint readiness with authenticated completion and tool validation

Baseline status — partial. Regression fixture — undefined.

- [ ] Parse response JSON, verify expected model ID/explicit alias and a valid authenticated completion using exported MODEL before publishing endpoint.
- [ ] Treat warmup failure as bounded actionable failure with verified cleanup, not tool unreliability alone.
- [ ] Track optional tool capability separately; validate tool name and structured arguments; distinguish transport failure from unsupported.
- [ ] Tests for empty model list, all completion failures, wrong model, malformed JSON, invalid tool arguments and successful control.

## [#null](https://github.com/niljub/vastly/issues/null) P1: Preserve unrelated dotenv data and atomically manage endpoint configuration

Baseline status — partial. Regression fixture — undefined.

- [ ] Prefer a dedicated private endpoint file; otherwise obtain explicit consent, preserve unrelated bytes, surface all read errors, and safely encode values.
- [ ] Restrict permissions and atomically replace; avoid unsafe/symlink paths, preserve previous data on failure/interruption.
- [ ] Validate freshness; only remove endpoint fields belonging to the ended session.
- [ ] Test long lines, duplicate fields, spaces/quotes, corrupt/unreadable files, permission changes, concurrent writes, symlinks, stale endpoints and rollback.

## [#null](https://github.com/niljub/vastly/issues/null) P1: Make watchdog leases, tunnel loss and startup recovery observable

Baseline status — partial. Regression fixture — undefined.

- [ ] Explicit lease state and heartbeat contract per supported mode; bound retry, verify cleanup, persist unresolved records and surface warnings.
- [ ] Monitor tunnel loss, missed heartbeat and startup/crash recovery without assuming the remote watchdog always runs.
- [ ] Fake-clock tests for expired and healthy leases, failed callback, interrupted startup, unavailable watchdog and reattachment/restart; do not perform live rental tests without separate authorization.

## [#null](https://github.com/niljub/vastly/issues/null) P1: Upgrade supported Go and dependencies; gate release on vulnerability checks

Baseline status — partial. Regression fixture — undefined.

- [ ] Choose supported pinned Go and patched dependencies; review compatibility and module checksums.
- [ ] Run `go test -race`, vet, lint, source and binary vulnerability checks, six cross-target builds, and review scanner findings before release.
- [ ] Add required CI release gate and document supported Go version; do not equate advisory counts with proof of exploitability.

## [#null](https://github.com/niljub/vastly/issues/null) P1: Gate v1.0 packaging, fresh installation and reproducible releases

Baseline status — partial. Regression fixture — undefined.

- [ ] Review/merge a verified implementation before tagging; fresh install and binary report exact version.
- [ ] Include applicable third-party license/runtime notices; produce provenance and authenticated checksums.
- [ ] Pin release tools/actions/runtime images/artifact revisions; normalize build paths with trimpath and archive metadata; compare artifacts from two clean paths.
- [ ] Require CI, vulnerability review, user-facing installation and all P0/P1 acceptance gates. Verify native Windows/macOS lifecycle or explicitly limit supported release targets; exercise upgrade/config recovery and rollback.

## [#null](https://github.com/niljub/vastly/issues/null) P2: Tighten catalog alias identity, host-ranking estimates and command performance

Baseline status — partial. Regression fixture — undefined.

- [ ] Reserve shipped names, use exact tier/quant identity, explicitly confirm replacement and only report success after save.
- [ ] Align measured speed, cached filtering, host-specific ETA and timeout/deadline semantics; warn before charging, cap log retries and preserve successful samples.
- [ ] Correct median/fastest datacenter labels; load tool records once and measure regression on a large synthetic catalog.
- [ ] Add fixtures for BF16/F16, split/flat tier, duplicate alias, hidden timeout/speed thresholds and performance.

## [#null](https://github.com/niljub/vastly/issues/null) P0 regression: Ctrl-C during a silent SSH handshake blocks cleanup

Baseline status — partial. Regression fixture — undefined.

- [ ] A canceled or expired handshake unblocks promptly and closes the underlying connection.
- [ ] Every interrupt path has a single cleanup owner and either verified deletion or a durable unresolved rental record.
- [ ] No replacement rental while cleanup is unresolved.
- [ ] Reproduce silent peer, Ctrl-C during handshake, deadline, and cleanup under the race detector and packaged CLI; verify bounded exit and no forgotten mock contract.

## [#null](https://github.com/niljub/vastly/issues/null) P0: Reject malformed direct endpoint addresses without panicking after rental

Baseline status — partial. Regression fixture — undefined.

- [ ] Validate and safely construct endpoint URLs/addresses before use; return a typed error for invalid address or mapping, never panic.
- [ ] If the provider accepted a rental before validation can complete, run bounded authoritative cleanup or retain a durable unresolved record and return a nonzero exit.
- [ ] Do not advertise readiness, write endpoint credentials, or issue a replacement create on invalid or unresolved endpoint.
- [ ] Add synthetic malformed/empty/invalid-address and mapped-port cases, including packaged CLI and interrupt/control cases. Retest both cleanup and durable recovery.

## Final gates

- [ ] Complete CLI replay and full race, vet, lint and build suite on final head.
- [ ] Green CI including native Windows and macOS and archive reproducibility under different permissions.
- [ ] Independent review after automated gates pass. Public tagged install, actual GPU behavior and provider billing remain separately unverified.

## First recovery batch

TestRecoveryContract in internal/vast/recovery_contract_test.go failed on the baseline and passed after correcting ambiguous 409 handling, explicit 404/410 no_such_ask, six incomplete inventory envelopes and explicit null provisioning. The full race suite, vet and build passed. The packaged three-regression replay and ID conflict gate remain open.
