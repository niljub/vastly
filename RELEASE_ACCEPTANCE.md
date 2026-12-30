# Release acceptance for PRs #21 and #22

A checked item names tests or CI jobs that cover every clause on synthetic fixtures. What was seen on real rentals is listed under Live evidence. Baseline for the findings: `6edee070527dc88783f6aaafc4da10f453c73207`.

Scope for 1.0: Vastly is a single-user CLI. The gate is no duplicate rental, no lost lease record and no signal to an unrelated process. Rarer recovery cases stop with an explanation and leave the decision to the user.

## Status

Reconciled on 2026-12-30 at `bbbb396`. Each remaining item is passed, waived or release-blocking.

**Release-blocking**

| # | Item | State |
|---|---|---|
| 1 | One ordinary live rental with verified cleanup on `bbbb396` | Pending. Run separately. Nothing merges before it reports PASS |
| 2 | `v1.0.0` cannot be tagged on the commit of its release candidate | Defect in the release script, not in the CLI. See Release procedure. The fix is prepared and tested, but not applied |
| 3 | Merge #22, #21 and #1 in that order, with green CI after each | Pending, needs Nico's approval |
| 4 | Release candidate tag checked with `.github/scripts/verify-release.sh` | Pending, needs Nico's approval. The attestation step and the public install have never run |

**Waived for 1.0 by Nico on 2026-12-30. These were not tested live and did not pass.**

| Scenario | Live status | What simulated tests show | What they do not show |
|---|---|---|---|
| The computer switches networks during a live session | **Never run** | TestDeadConnectionIsNotReused: a dead API connection is replaced. TestLiveSessionRecoversFromOutage: SSH and API fail together, the session keeps its lease, port and endpoint | A real change of interface, address or DNS |
| `vastly down` while the session reconnects | **Never run** | TestLiveSessionStopsAtOnceDuringOutage, case down: with every heartbeat failing, `down` ends the session with one verified delete | The same with the SSH host unreachable. The test's SSH host stays up |

The live SSH reconnects under Live evidence are a different test: the socket was killed while the network stayed the same.

**Passed**

- Every checked item below, on synthetic fixtures.
- CI on `bbbb396`: all 11 jobs of [the pull request run](https://github.com/niljub/vastly/actions/runs/52590073081). The parallel [push run](https://github.com/niljub/vastly/actions/runs/52590063153) is marked failed only because GitHub had no macOS runner for one job.
- Review of `1482052..bbbb396`, the only change since the last independent review: no release-blocking finding. See Review of the SSH limit.

**Unchecked items below**

| Item | Class | Basis |
|---|---|---|
| #10 host key verification | Waived | Accepted limitation, confirmed by Nico |
| #6, #7, #9, #13, #17, #19 open tests and polish | Waived | Deferred until after 1.0 in this document since `34c410b`. Nico has not named them one by one. No known safety defect among them |
| #16 merged commit, public install, attestations, final gates | Release-blocking | Items 1 to 4 above |

**Accepted limitations of 1.0**

- The hourly cap does not limit transfer, storage or total spend. Transfer estimates cover the model files only.
- Without `VASTLY_SSH_HOST_FINGERPRINT`, any SSH host key is accepted. Vast supplies no fingerprint that we know of.
- If a create reply is lost and the computer also fails before the container watchdog starts, a GPU can keep running. Check `vastly ls` and the Vast console after a crash.
- The inventory check and the create are not atomic across machines or configuration directories. A managed instance started elsewhere on the account blocks `up`.
- A record that `down` cannot clear needs the Vast console and `down --forget`. That includes a lost create reply whose label never appears, and a replaced API key.
- Ctrl-C right after a create, before Vast lists the instance, can end cleanup early. Ctrl-C in the `up` terminal after `vastly down` was started can cut cleanup short. The record is kept in both cases, and another `vastly down` finishes the job.
- Tool calling depends on the model. `up` reports `tools: unreliable` when automatic calls fail, as `qwen2.5-coder-7b` did live.
- A host that keeps rejecting the SSH key is held for the full three-minute SSH limit, because Vast can install the key a few seconds after SSH starts. It is then deleted, and no other host is tried.
- A connection loss during the first completion request, just before readiness, ends the startup and deletes the loaded rental.
- `vastly down` can refuse with `foreground lease is not visible` during the short moment in which `up` moves from a deleted host to the next one. It exits nonzero and `up` continues. Run it again, or press Ctrl-C in the `up` terminal. Retries after a slow download or a stalled pull already behaved this way. The SSH limit adds another way to get there. Found on 2026-12-30, not yet accepted by Nico.
- One failed download measurement switches off slow-host detection for the rest of that startup, which the 45-minute limit still bounds.

**Not observed live**

- A network switch, and `down` during a reconnect (both waived above).
- `qwen2.5-coder-32b`, `qwen4-35b-abliterated`, an inventory with several pages, a shutdown triggered by the watchdog, the watchdog's own API key, and any rental from Windows or macOS.

**Deferred until after 1.0**

- Stopped-first provisioning. Ranking or capping by transfer cost.
- GGUF repositories that hold the same quant as one file and in parts. Vast's search returns at most 64 offers, so a high cap can hide cheaper ones. An empty `endpoint.env` stays after `down`.
- The open test and polish items below, under #6, #7, #9, #13, #17 and #19. The one known defect among them is in #17: a machine and a host with the same number share a cached download speed, which can skew an estimate or skip an offer.

## Live evidence

| Test | Commit | Result |
|---|---|---|
| [llama.cpp, a 7B GGUF model](https://github.com/niljub/vastly/pull/22#issuecomment-8149162910) | `2123fa8` | Passed: ready in 6 minutes, inference, watchdog and heartbeat, refused second `up`, two SSH reconnects, verified teardown. $0.03 |
| [vLLM, `qwen2.5-coder-7b`](https://github.com/niljub/vastly/pull/22#issuecomment-8156877698) | `57b5c75` | Stopped at the 7-minute pull limit, cleaned up, retry declined |
| [vLLM, `qwen2.5-coder-7b`](https://github.com/niljub/vastly/pull/22#issuecomment-8158846302) | `57b5c75` | Passed: ready in 24 minutes with longer limits, inference, SSH reconnect, verified teardown. $0.56, of which $0.52 was download |
| [llama.cpp, a 7B GGUF model](https://github.com/niljub/vastly/pull/22#issuecomment-8186761088) | `1482052` | Failed: Vast reported the host running, but its SSH installation was broken (`ssh: command not found`). `up` waited silently for 13 minutes until `down` was run. Cleanup took 4 seconds and was verified: null detail, two empty inventories, no lease record, settled billing. $0.031. Readiness, inference and the network switch were not reached |
| Ordinary rental and cleanup | `bbbb396` | **Pending** |

The test on `1482052` also confirmed HTTP/1.1 against the real API for `ls`, `price`, the rental and its deletion. The displayed download prices matched Vast's `inet_down_cost` on all five offers checked.

Still run only on fixtures: a session that becomes ready over HTTP/1.1, retries just before readiness, and the SSH limit below, which was added after that test.

**SSH limit.** After Vast reports a host running, it has three minutes to accept SSH, within the overall startup limit. `up` shows the wait and the last error. When the limit passes, it prints the last container log line, deletes the rental, verifies the deletion and only then offers the next host. Interactive use asks again, and `--yes` covers retries up to the price cap as before. A rejected SSH key, a wrong host key, an incompatible SSH version and the overall limit never lead to another rental. No download speed is recorded. Image and model download limits are unchanged. TestLiveSessionOffersNextHostWithoutSSH, TestLiveSessionConnectsAfterSlowSSHStart, TestLiveSessionStopsAtOnceWhileWaitingForSSH, TestLiveSessionKeepsLeaseWhenHostWithoutSSHCannotBeDeleted, TestLiveSessionNeverReplacesHostForOtherSSHErrors. They also run in the native macOS and Windows jobs.

**Review of the SSH limit** (`1482052..bbbb396`, by a session that did not write it):

- Deadline: with the real three minutes, a host that closes every connection was given up after 180 seconds, then one verified delete, then one replacement.
- Cancellation: Ctrl-C at six points from the end of the limit through cleanup and the next rental always ended with as many deletes as creates and no lease left. `down` at the same points did too, except for the refusal listed under Accepted limitations.
- Retry restrictions: a rejected key, a wrong host key, no common algorithm and the overall timeout never rent another host.
- Teardown: the next offer appears only after the deletion is verified. If it fails, the lease stays and nothing is rented.
- Six deliberate breaks of these rules each made the tests fail. The new tests passed ten times in a row under the race detector, and so did the full suite once.

**Pull limits.** The vLLM image has 10.9 GB in 32 layers. The status text appears to change only per layer, so a large layer can look idle while it downloads or unpacks. At the minimum accepted 200 Mb/s the download alone takes more than 7 minutes. The defaults are 15 minutes without a new status, 25 minutes per pull and 45 minutes for the whole startup. A stuck host is still given up and deleted, but after a full 25-minute attempt the overall limit may be too short for a second vLLM host. `--timeout` raises it.

A pending create permits no replacement. A known ID and the unique lease label must agree before deletion. Only authoritative teardown clears recovery state. Explicit null provisioning status must stay distinct from an omitted or malformed field. Pin runtime image identities and test the launch payload.

Sources include [Claude’s findings](https://github.com/niljub/vastly/pull/21#issuecomment-8101395539), [CI](https://github.com/niljub/vastly/actions/runs/51966823630), the packaged CLI review and the [provider schema](https://github.com/vast-ai/docs/blob/main/api-reference/openapi.yaml).

## [#2](https://github.com/niljub/vastly/issues/2) P0: Make rental cancellation and interruption recovery-safe

Status — fixed on tested paths.

- [x] Register one cancellation owner before any create; persist unique account/lease label before request and contract ID as soon as known.
  Evidence: upOnce saves the label before the request and the ID after it. TestInterruptDuringDelayedCreateCleansLabel, TestDocumentedCreateReplies.
- [x] Use iterative retries and one bounded cleanup path; reconcile ambiguous creates by label.
  Evidence: Up retries in a loop and only destroyRecorded cleans up. TestCreateWithoutIDDoesNotRentReplacement.
- [x] At each interrupt/timeout/restart point, guarantee confirmed absence or a durable unresolved record and nonzero exit; no second create while unresolved.
  Covered by #22: a hard kill during startup, a record left before the create reply, and a lost record each block the next up (CLI case crash, TestUpStopsBeforeRentingWhenSomethingExists).
  Serving phase: TestLiveSessionEndsWithVerifiedCleanup, TestLiveSessionKeepsLeaseWhenDeletionFails, CLI cases ready and ready-crash.
- [x] Add deterministic local provider tests for interrupt before response, during replacement, during serving and restart; repeat under race detector.
  Evidence: TestInterruptDuringDelayedCreateCleansLabel, TestInterruptDuringReplacementDoesNotLeaveSecondRental, TestRestartReconcilesRecordedRental, TestLiveSessionEndsWithVerifiedCleanup.

## [#3](https://github.com/niljub/vastly/issues/3) P0: Require authoritative instance deletion verification

Status — fixed on tested paths.

- [x] Validate provider response envelopes and IDs; only authoritative absence is success.
  Evidence: TestInvalidInventoryCannotProveAbsence, TestDetailRequiresExactlyOneExpectedInstance, TestRecoveryContract, TestListInstancesReadsEveryPageOrFails, TestListInstancesRejectsReusedCursor.
- [x] Distinguish rejected/unknown/transient verification from absence; bounded retries and clear unresolved ID.
  Evidence: TestVerifyGoneAuthoritativeCases, TestRecoveryAfterOwnerExit.
- [x] Retain recovery state and return nonzero until deletion is verified; do not print success prematurely.
  Evidence: TestDownKeepsStateWhenVerificationUnavailable, TestUpInterruptKeepsEnvWhenDestroyUnresolved.
- [x] Add fixtures for 200 failure envelope, 403, 503, malformed/missing status, still present, genuine 404.
  Evidence: TestVerifyGoneAuthoritativeCases, TestFailedInventoryEnvelopeDoesNotVerifyDeletion. Read-only checks on five destroyed contracts returned 200 with `"instances": null`, never 404, and an invalid key returned 404 (see the comment on #22). TestDownAllRecoversVanishedLease uses those replies.

## [#4](https://github.com/niljub/vastly/issues/4) P0: Block replacement rentals while create or cleanup is unresolved

Status — fixed on tested paths.

- [x] Treat missing/ambiguous create ID as potentially active, reconcile uniquely labeled provider inventory and persist recovery record.
  Evidence: TestCreateWithoutIDDoesNotRentReplacement; CLI cases conflict-200, conflict-409 and accepted-409.
- [x] No replacement create before confirmed absence of the prior rental; only retry definitive offer-specific refusals.
  Evidence: TestDocumentedCreateReplies uses the documented 400, 404, 410 and 429 bodies. TestFailedCleanupDoesNotRentReplacement. TestUpStopsBeforeRentingWhenSomethingExists and TestIncompleteInventoryStopsUpAndList cover the inventory check before the first create.
- [x] Honor provider rate limits; use a single bounded attempt/deadline policy.
  Evidence: a 429 on create is never retried. Polling and cleanup honor `Retry-After` within 120 seconds. TestRetryHonorsRetryAfterAndGrace.
- [x] Fixtures prove no duplicate create on unresolved cleanup, timeout, malformed success, 429 or lost response.
  Evidence: TestDocumentedCreateReplies covers a timeout, a dropped connection, a truncated success and 429, each followed by a second up. TestFailedCleanupDoesNotRentReplacement.

## [#5](https://github.com/niljub/vastly/issues/5) P1: Enforce exact hourly cost and consent across initial and fallback offers

Status — fixed on tested paths.

- [x] Quote exact allocation, validate all cost fields and reject invalid/nonfinite/negative caps before side effects.
  Evidence: TestPriceDryRunWithMocks checks allocated_storage. TestInvalidRentalInputsStopBeforeRequests, TestFilterRejectsSparseAndUnrentable.
- [x] Bind consent to offer, requested allocation and rate; explicit fallback budget or renewed consent required for higher price.
  Evidence: TestFallbackConsentAndPriceCap.
- [x] Reconcile actual rate immediately, verify removal if outside consent; distinguish quote, actual rate and separately billed transfer/storage.
  Evidence: TestStartupRejectsUnapprovedRateOrIdentity, TestStatusReportsActualAndOriginalQuote, TestTransferCostIsShownBeforeRenting.
- [x] Tests cover fallback, cap=0, cap exceeded, quote/actual discrepancy, decline and rate limits.
  Evidence: TestFallbackConsentAndPriceCap, TestInvalidRentalInputsStopBeforeRequests, TestStartupRejectsUnapprovedRateOrIdentity, TestCreate429DoesNotRetry.

## [#6](https://github.com/niljub/vastly/issues/6) P1: Reject ambiguous down targets and isolate concurrent session ownership

Status — partial.

- [x] Reject unsupported arguments or implement a documented explicit ID selector with verified account, exact label and contract identity before any signal/delete.
  Evidence: TestDownIDDeletesOnlyThatInstance, TestDownWrongIDLeavesLiveSession, TestDamagedRecoveryFilesStopEverySideEffect (other account).
- [x] Lock single-session state before side effects or use independent atomic journal records keyed by owner and lease; prevent cross-session overwrites/PID reuse errors.
  Evidence: TestConcurrentUpRentsOnce, TestStalePIDFilesAreOnlyDiagnostic, TestLockRecordsHolder. The CLI case crash runs a second up process against a live session and again after a hard kill.
- [x] Validate inventory; preview broad `--all` targets and report every independently attempted unresolved ID, preserving recovery state.
  Evidence: TestDownAllAttemptsAndRecordsEachTarget, TestDownAllRecoversVanishedLease.
- [ ] Tests for wrong ID, unrelated labels/PIDs, shared directory, concurrent down, corrupt state and malformed inventory with zero unintended deletes.
  Open: corrupt state, unrelated labels and malformed inventory are covered. A shared directory, stale PIDs and concurrent up are covered by #22. Concurrent down is not.

## [#7](https://github.com/niljub/vastly/issues/7) P1: Validate model artifact sizes, backend compatibility and GPU fit before renting

Status — partial.

- [ ] Build a validated, versioned manifest shared by pricing and launch; require complete sizes, conservative KV/runtime headroom and supported backend/artifact combination.
  Open: preflight validates sizes, headroom and backend. The manifest has no version.
- [x] Validate per-device memory, sharding, rentability, positive IDs and capacity fields before offering or creating a rental.
  Evidence: TestSingleDeviceFitAndMissingCapacity, TestFilterRejectsSparseAndUnrentable, TestDefaultFilterMeetsImageCUDA.
- [x] Reject unknown, incompatible, overflow or insufficient fits with reason; neither small-GPU regression reaches consent.
  Evidence: TestValidateFitRejectsUnknownAndOverflow, TestOfferBelowExactVRAMBoundaryIsRejected, TestMixedWeightsRejectEightGiBAndHonorBoundary.
- [ ] Test shipped model/backend combinations, missing config, utilization headroom, multiple GPUs and sparse provider rows.
  Open: launch scripts for shipped models are tested, and `qwen2.5-coder-7b` was loaded live by its pinned vLLM image. The other two shipped models were not.

## [#8](https://github.com/niljub/vastly/issues/8) P1: Resolve complete model shards and gated access before a paid rental

Status — fixed on tested paths.

- [x] Follow trusted pagination, require complete ordered shard family, immutable artifact revisions and access validation before offer search/rental.
  Evidence: TestPreparePublicPinnedSafetensors, TestRefuseUntrustedOrRepeatedPagination, TestShardFamilyIntegrity.
- [x] Distinguish access failures from optional metadata; support gated downloads with appropriately scoped temporary credentials or reject them clearly before renting.
  Evidence: gated and private repositories are rejected before an offer search. TestPreparePublicPinnedSafetensors.
- [x] Test missing shards, pagination, gated and public artifacts, redirects, authorization failure and access loss without real keys.
  Evidence: TestPreparePublicPinnedSafetensors (gated, denied second shard, foreign redirect), TestTreeFollowsPagination.

## [#9](https://github.com/niljub/vastly/issues/9) P1: Isolate provider and model credentials from unrelated processes

Status — partial.

- [x] Define least-privilege credential boundaries for launch, model access and connectors; do not forward provider credentials to unrelated processes by default.
  Evidence: TestLaunchPinsPreparedModel, TestGooseEnvDropsProviderCredentials.
- [x] Do not send model-host credentials for public artifacts; use scoped temporary credentials and explicit lifecycle for gated access.
  Evidence: TestPreparePublicPinnedSafetensors fails if a public request carries a credential. Gated models are rejected.
- [ ] Protect credential files, avoid secret-bearing diagnostics and redact all provider error/output paths; default to private storage.
  Open: provider errors are redacted and the endpoint file is private. Container logs and pull messages have no canary test.
- [ ] Negative tests verify synthetic credential canaries never reach unauthorized payloads, child environments, output or files.
  Open: payload, child environment and error output are covered. Files written by the CLI are not.

## [#10](https://github.com/niljub/vastly/issues/10) P1: Authenticate SSH host identity and bound handshake/session deadlines

Status — partial, host identity accepted as a documented 1.0 limitation.

- [ ] Validate expected host key or verified fingerprint using a trusted control channel; reject mismatch before any model credential is transmitted.
  Open: without VASTLY_SSH_HOST_FINGERPRINT the host key is accepted unverified. Vast supplies no fingerprint that we know of. Accepted as a documented 1.0 limitation in the README.
- [x] Apply cancellation/deadlines to connect, handshake, channel open and command execution; bound command output.
  Evidence: TestSilentHandshakeHonorsDeadline, TestSilentHandshakeCancelClosesConn, TestCommandOpenAndExecutionAreBounded.
- [x] Test silent peer, mismatched key, expired deadline, failed channel and cleanup; retain local loopback-only tunnel binding.
  Evidence: TestFingerprintMismatch, TestCommandOpenAndExecutionAreBounded, TestTunnelNoticesLostConnection (loopback bind), CLI handshake and session-open cases.

## [#11](https://github.com/niljub/vastly/issues/11) P1: Fix direct-mode port mapping, transport security and lease lifetime

Status — closed by removing direct mode.

- [x] Resolve actual provider port mapping and capacity, validate expected endpoint identity and authenticated transport before connecting.
  Evidence: not applicable, direct mode is removed. TestUpRejectsDirectFlag.
- [x] Reject missing mappings and ambiguous endpoints; avoid direct mode by default until proven safe.
  Evidence: not applicable, direct mode is removed. TestUpRejectsDirectFlag.
- [x] Define direct session lifetime/heartbeat/cleanup semantics and test them. If disabled for 1.0, update help/README and explicitly reject direct mode before rental.
  Evidence: TestUpRejectsDirectFlag checks refusal and help. TestOnstartLlamaAndVLLM checks that the server binds to loopback.

## [#12](https://github.com/niljub/vastly/issues/12) P1: Prove model endpoint readiness with authenticated completion and tool validation

Status — fixed on tested paths.

- [x] Parse response JSON, verify expected model ID/explicit alias and a valid authenticated completion using exported MODEL before publishing endpoint.
  Evidence: TestConfirmReadyRequiresAuthenticatedCompletion, TestConfirmReadyRejectsInvalidResponses.
- [x] Treat warmup failure as bounded actionable failure with verified cleanup, not tool unreliability alone.
  Evidence: TestReasoningWarmupNeedsFinalAnswer bounds the retry. TestWarmupFailureNeverPublishesEndpoint follows a failure through to verified cleanup.
- [x] Track optional tool capability separately; validate tool name and structured arguments; distinguish transport failure from unsupported.
  Evidence: TestToolProbeValidation.
- [x] Tests for empty model list, all completion failures, wrong model, malformed JSON, invalid tool arguments and successful control.
  Evidence: TestEmptyModelsAndFailedCompletionAreNotReady, TestConfirmReadyRejectsInvalidResponses, TestToolProbeValidation.

## [#13](https://github.com/niljub/vastly/issues/13) P1: Preserve unrelated dotenv data and atomically manage endpoint configuration

Status — partial.

- [x] Prefer a dedicated private endpoint file; otherwise obtain explicit consent, preserve unrelated bytes, surface all read errors, and safely encode values.
  Evidence: TestOwnedRoundTrip, TestOwnedQuotedShellValues, TestOwnedRefusesCollisionsAndCorruption.
- [x] Restrict permissions and atomically replace; avoid unsafe/symlink paths, preserve previous data on failure/interruption.
  Evidence: TestOwnedPreservesEditsAndFailedWrites, TestOwnedRefusesLinkAndNonFile, TestOwnedInterruptedWriter.
- [x] Validate freshness; only remove endpoint fields belonging to the ended session.
  Evidence: TestOwnedRoundTrip, TestOwnedRefusesDuplicateCleanup.
- [ ] Test long lines, duplicate fields, spaces/quotes, corrupt/unreadable files, permission changes, concurrent writes, symlinks, stale endpoints and rollback.
  Open: unreadable files and permission changes during a session are not covered.

## [#14](https://github.com/niljub/vastly/issues/14) P1: Make watchdog leases, tunnel loss and startup recovery observable

Status — fixed on tested paths.

- [x] Explicit lease state and heartbeat contract per supported mode; bound retry, verify cleanup, persist unresolved records and surface warnings.
  Evidence: TestLiveSessionRecoversFromOutage and TestLiveSessionEndsWithVerifiedCleanup run the serving loop with a shortened interval. TestLiveSessionKeepsLeaseWhenDeletionFails.
- [x] Monitor tunnel loss, missed heartbeat and startup/crash recovery without assuming the remote watchdog always runs.
  Evidence: the tunnel lost, heartbeat keeps failing, heartbeat hangs and instance vanished cases of TestLiveSessionEndsWithVerifiedCleanup. CLI case ready-crash.
- [x] Fake-clock tests for expired and healthy leases, failed callback, interrupted startup, unavailable watchdog and reattachment/restart; do not perform live rental tests without separate authorization.
  Evidence: TestWatchdogLease covers healthy, expired, failed callback and unavailable watchdog. Only 200 with `"instances": null` confirms a deletion. Authentication failures, any 404 and malformed replies are retried once a minute for an hour. The process and heartbeat were seen running in both live tests, a shutdown was not. TestWatchdogCheck, TestLiveSessionRequiresWatchdog and TestLiveSessionRepeatsWatchdogCheckAfterOutage: no ready endpoint without a running watchdog. TestInterruptDuringDelayedCreateCleansLabel, TestRestartReconcilesRecordedRental.

## [#15](https://github.com/niljub/vastly/issues/15) P1: Upgrade supported Go and dependencies; gate release on vulnerability checks

Status — fixed on tested paths.

- [x] Choose supported pinned Go and patched dependencies; review compatibility and module checksums.
  Evidence: Go 1.26.12 is pinned, and CI runs go mod verify.
- [x] Run `go test -race`, vet, lint, source and binary vulnerability checks, six cross-target builds, and review scanner findings before release.
  Evidence: CI jobs test and cross-compile. govulncheck reports no reachable advisory in source or in six unstripped binaries.
- [x] Add required CI release gate and document supported Go version; do not equate advisory counts with proof of exploitability.
  Evidence: release.yml requires ci.yml. CONTRIBUTING.md states the Go version and how to review advisories.

## [#16](https://github.com/niljub/vastly/issues/16) P1: Gate v1.0 packaging, fresh installation and reproducible releases

Status — partial.

- [ ] Review/merge a verified implementation before tagging; fresh install and binary report exact version.
  Open: needs a merged commit and a public tag. The isolated install in check-packages.sh passes, and verify-release.sh checks the public one.
- [ ] Include applicable third-party license/runtime notices; produce provenance and authenticated checksums.
  Open: notices are packaged. The attestation step has never run. A release candidate tag exercises it, and verify-release.sh checks the result.
- [x] Pin release tools/actions/runtime images/artifact revisions; normalize build paths with trimpath and archive metadata; compare artifacts from two clean paths.
  Evidence: actions, GoReleaser, govulncheck, model revisions and runtime images are pinned. check-packages.sh compares two builds, and check-images.sh verifies the image digests.
- [ ] Require CI, vulnerability review, user-facing installation and all P0/P1 acceptance gates. Verify native Windows/macOS lifecycle or explicitly limit supported release targets; exercise upgrade/config recovery and rollback.
  Open: depends on every other gate. Rollback was rehearsed once against a mock provider: a build of #21 read a record written in the current format, refused to rent and recovered it with `down`. There is no earlier public release.

## [#17](https://github.com/niljub/vastly/issues/17) P2: Tighten catalog alias identity, host-ranking estimates and command performance

Status — partial.

- [ ] Reserve shipped names, use exact tier/quant identity, explicitly confirm replacement and only report success after save.
  Open: TestAddRejectsShippedName, TestReplacingUserAliasRequiresConsent and TestExactQuantAcrossFlatAndFolderTiers pass. A failed save is not tested.
- [ ] Align measured speed, cached filtering, host-specific ETA and timeout/deadline semantics; warn before charging, cap log retries and preserve successful samples.
  Open: host measurements are keyed by machine and host ID in one map, so equal numbers can collide.
- [ ] Correct median/fastest datacenter labels; load tool records once and measure regression on a large synthetic catalog.
  Open: TestPriceSummaryCarriesActualDCMarkers covers labels. BenchmarkListToolStatus has no regression threshold.
- [ ] Add fixtures for BF16/F16, split/flat tier, duplicate alias, hidden timeout/speed thresholds and performance.
  Open: quant and alias fixtures exist. Hidden timeout and speed thresholds and performance do not have one.

## [#18](https://github.com/niljub/vastly/issues/18) P0 regression: Ctrl-C during a silent SSH handshake blocks cleanup

Status — fixed on tested paths.

- [x] A canceled or expired handshake unblocks promptly and closes the underlying connection.
  Evidence: TestSilentHandshakeHonorsDeadline, TestSilentHandshakeCancelClosesConn, CLI handshake case.
- [x] Every interrupt path has a single cleanup owner and either verified deletion or a durable unresolved rental record.
  Evidence: covered for create, handshake, session open, hangup and serving. See #2.
- [x] No replacement rental while cleanup is unresolved.
  Evidence: TestFailedCleanupDoesNotRentReplacement, TestDocumentedCreateReplies.
- [x] Reproduce silent peer, Ctrl-C during handshake, deadline, and cleanup under the race detector and packaged CLI; verify bounded exit and no forgotten mock contract.
  Evidence: TestCLISilentHandshakeCleanup runs under the race detector in CI and against the packaged Linux binary in check-packages.sh.

## [#19](https://github.com/niljub/vastly/issues/19) P0: Reject malformed direct endpoint addresses without panicking after rental

Status — fixed on tested paths.

- [x] Validate and safely construct endpoint URLs/addresses before use; return a typed error for invalid address or mapping, never panic.
  Evidence: direct mode is removed. TestMalformedSSHEndpointIsCleanedUp covers the provider's SSH address.
- [x] If the provider accepted a rental before validation can complete, run bounded authoritative cleanup or retain a durable unresolved record and return a nonzero exit.
  Evidence: TestMalformedSSHEndpointIsCleanedUp.
- [x] Do not advertise readiness, write endpoint credentials, or issue a replacement create on invalid or unresolved endpoint.
  Evidence: TestMalformedSSHEndpointIsCleanedUp checks the output, endpoint file and create count.
- [ ] Add synthetic malformed/empty/invalid-address and mapped-port cases, including packaged CLI and interrupt/control cases. Retest both cleanup and durable recovery.
  Open: package-level cases exist. The packaged CLI has no malformed-address case.

## Final gates

- [ ] Green CI on the release commit: race, vet, lint, six builds, packaged CLI replay, native Windows and macOS, archive reproducibility. Read this from the checks on that commit.
  Open: green on `bbbb396`. Repeat after each merge.
- [ ] Independent review of the release commit.
  Open: covered up to `bbbb396`. The release script fix still needs a look.
- [ ] The four release-blocking items under Status.

## Release procedure

Every merge, tag and publication needs Nico's approval. Use Linux, with `gh` signed in as an owner.

**0. The live test has passed.** Product code must still be what was tested:

```bash
TESTED=bbbb396454b6b30c7b0733902ece8db5e8fd4b9b
git fetch origin
git diff --exit-code $TESTED origin/claude/pr21-blockers -- . ':!RELEASE_ACCEPTANCE.md' ':!.github'
```

Any output means that the live test no longer covers the code.

**1. Fix the release script in #22.** GoReleaser reads the version from the tags on the commit and prefers `v1.0.0-rc.1` over `v1.0.0`. In a synthetic repository with both tags on one commit, `check-packages.sh v1.0.0` built `1.0.0-rc.1` archives and failed. The smallest fix sets `GORELEASER_CURRENT_TAG` to the requested version in `check-packages.sh`. Its regression test is a CI step that packages `v0.0.0` on a commit that also has `v0.0.0-rc.1`. It failed without the fix and passed with it.

**2. Merge the stack.** Use merge commits, not squash or rebase, so that each result has exactly the files of #22. A local rehearsal gave the same tree at all three steps.

```bash
HEAD22=$(git rev-parse origin/claude/pr21-blockers)
same() { git fetch -q origin && [[ $(git rev-parse "origin/$1^{tree}") == $(git rev-parse "$HEAD22^{tree}") ]] && echo "$1 matches"; }
ci() { gh run list --workflow ci.yml --branch "$1" --commit "$(git rev-parse "origin/$1")"; }

gh pr ready 22 && gh pr merge 22 --merge --match-head-commit "$HEAD22"
same codex/v1-lease-safety && ci codex/v1-lease-safety
gh pr ready 21 && gh pr merge 21 --merge --match-head-commit "$(git rev-parse origin/codex/v1-lease-safety)"
same cursor/build-vastly-cli-1542 && ci cursor/build-vastly-cli-1542
gh pr merge 1 --merge --match-head-commit "$(git rev-parse origin/cursor/build-vastly-cli-1542)"
same main && ci main
```

Go on only when CI is green on the merged commit. If only the macOS job was cancelled for lack of a runner, use `gh run rerun RUN_ID --failed`. Keep the branches until 1.0 is published.

**3. Release candidate.**

```bash
git switch main && git pull --ff-only
git tag v1.0.0-rc.1 && git push origin v1.0.0-rc.1
gh run list --workflow release.yml --branch v1.0.0-rc.1
gh run watch RUN_ID --exit-status
gh release view v1.0.0-rc.1 --json isDraft,isPrerelease,assets
bash .github/scripts/verify-release.sh v1.0.0-rc.1
```

Expected: a draft prerelease with six archives and `checksums.txt`, and a last line starting with `OK:`. The script installs the exact public tag with an empty cache, checks the attestation of all seven files against `release.yml` and the tag, checks the checksums and starts the Linux binary. The draft job waits for CI, so a missing macOS runner also stops the release. Rerun it as above, and do not tag again.

**4. Final version, on the same commit.** Repeat step 3 with `v1.0.0`. Report the results, and publish only after approval:

```bash
gh release edit v1.0.0 --draft=false --latest
```

**5. Rollback.**

| When | Do |
|---|---|
| Before a tag | `git revert -m 1 MERGE_COMMIT` on `main` |
| The candidate fails | Delete its draft, keep the tag, fix it and tag `v1.0.0-rc.2` |
| `v1.0.0` is tagged but not published | Delete the draft and keep the tag. `go install` can already fetch it, so the fix is `v1.0.1` |
| `v1.0.0` is published | `gh release delete v1.0.0` without `--cleanup-tag`. Release `v1.0.1` with the fix and `retract v1.0.0` in `go.mod`. Until then `go install ...@latest` still gives `v1.0.0` |

Never move or reuse a tag, because module versions are cached publicly. Users run `vastly ls` and `vastly down` before they change versions, and never delete `state.json` or `cleanup.json`. There is no earlier release to return to.

## First recovery batch

TestRecoveryContract in internal/vast/recovery_contract_test.go failed on the baseline and passed after correcting ambiguous 409 handling, explicit 404/410 no_such_ask, six incomplete inventory envelopes and explicit null provisioning. The full race suite, vet and build passed. The subsequent recovery checkpoint below records the packaged replay and conflicting-ID fix.

## Additional recovery and release cases

- Passed at package level in TestRecoveryContract: explicit null provisioning, omitted or malformed status (companion inventory tests), definitive no_such_ask versus ambiguous 409, and partial inventories.
- Passed through compiled CLI: conflict-200 and conflict-409 in cmd/vastly/lifecycle_test.go retain the returned ID across down and a second up. Assert zero DELETEs, one create, nonzero exit and retained recovery after restart.
- Passed for previously ready contracts in TestRecoveryAfterOwnerExit. #22 extends this to any contract Vast has shown once (TestDownAllRecoversVanishedLease, TestFirstSightingIsPersisted). Require complete inventory and authoritative detail absence.
- Passed: initial inventory 502 followed by success, and SIGHUP during a silent SSH handshake. #22 replaces the PID and start-tick checks with the OS lock on every platform.
- Passed: TestReasoningWarmupNeedsFinalAnswer validates the larger retry budget and final text requirement.

## Recovery and interruption checkpoint

- TestRecoveryAfterOwnerExit covers a formerly ready, known contract, a transient initial inventory 502, an empty detail reply and repeated complete inventories. Label-only records still block replacement.
- The CLI suite exercises accepted-409 and partial-pages as well as both conflicting-ID envelopes, a silent handshake and a stalled session open. VASTLY_TEST_PACKAGED_CLI selects the archive binary for the same fixtures.
- Unix handles SIGHUP through the existing cancellation owner. The hangup fixture verifies the real signal terminates the CLI and confirms deletion.

## Readiness and packaged evidence

At the recovery checkpoint all six lifecycle cases passed against the Linux amd64 binary extracted from a GoReleaser snapshot. This included accepted-409, partial-pages, conflict-200, conflict-409 and both positive SSH interruption controls. TestReasoningWarmupNeedsFinalAnswer failed with a 64-token-only probe. The probe now makes one bounded retry for a reasoning-only response and still requires final assistant text. Full race, vet and build checks passed.

## Distribution evidence

The two-build comparison failed under umasks 022 and 077 before archive modes were normalized. All six archive pairs matched afterward. The isolated tagged-module install and version comparison also passed. 

## Provider contract and runtime images

- TestDocumentedCreateReplies failed before the fix on the documented 404, whose code is invalid_args and which names no_such_ask only in its message, and on the documented 400, which left a lease that blocked both up and down. Paged and short inventories were accepted. TestDownAllRecoversVanishedLease failed for ready leases and pending deletions. Leases that Vast never listed still stay unresolved.
- Both images are pinned to index digests. The runtime-images CI job fetches each manifest by digest, hashes it, requires a linux/amd64 image and compares the tag. The llama.cpp build is b13709. An older build, b9603, lacks qwen4exp and could not have loaded the shipped GGUF model.
- The images declare CUDA 12.9 (vLLM) and 12.8 (llama.cpp) in NVIDIA_REQUIRE_CUDA. The host filter accepted 12.0. TestDefaultFilterMeetsImageCUDA and TestMinCUDADefaultsToImageRequirement failed before the default was raised. An explicit --min-cuda still overrides it.
- Vast accepted both image references, with tag and digest, and each image served a model in the live tests.

## Simplified recovery scope (#22)

- `vastly ls` lists every active instance with its ID, status, hourly rate and whether Vastly manages it. TestListShowsEveryActiveInstance.
- `up` reads the inventory before renting. A managed instance, recorded lease, pending cleanup or incomplete inventory stops it with zero creates and zero deletes.
- `session.lock` holds the PID of the last holder for diagnostics. Only the OS lock decides whether a session is active. `up.pid`, liveness checks and start ticks are removed, and no code signals a process.
- `state.json` gains `seen`, set when Vast first returns the contract with its label. A vanished lease can be cleared only after that.
- Inventory comes from `GET /api/v1/instances/`, following `next_token` to the end. Duplicate rows, reused cursors, a page count other than `instances_found`, a collected or changing total other than `total_instances`, and any missing field make the whole inventory unknown.
- A vanished lease is cleared only if Vast had shown it to the same account, the detail call returns 200 with `"instances": null`, and two complete inventories contain neither its ID nor its label. A listed row with status `destroyed` still counts as present. 401, 403, 404 (including the `auth_error` Vast sends for an invalid key), 429, 5xx and malformed replies are unknown.
- internal/vasttest holds the exact replies observed read-only on 2026-12-27 for destroyed contracts, an empty account, an invalid key and a missing key. TestUnresolvedRecoveryNeverRentsAgain, TestDownAllRecoversVanishedLease, TestAuthFailuresAreNeverAbsence and the CLI cases vanished and invalid-key use them.
- Not verified against the real API: a v1 inventory with more than one page, and the DELETE reply for a contract that is already gone. Both follow the documentation or stay conservative.
- The serving phase runs against internal/mockssh, a loopback SSH host that forwards to a fake model server. Only the 30-second interval is shortened in tests. It exposed one defect, now fixed: stopping during a check reported a heartbeat failure instead of an interruption. Cleanup was correct in both cases.
- Transient failures (429, 5xx, network and SSH errors) get 120 seconds during startup, serving and cleanup, with delays from 1 to 15 seconds and `Retry-After` honored. A malformed reply gets three retries. The tunnel reconnects on the same local port, and a dead API connection is replaced after a network switch (TestDeadConnectionIsNotReused). A wrong instance, a rate above the quote, a rejected key, `down` and an interrupt stop at once. TestLiveSessionRecoversFromOutage, TestLiveSessionStopsAtOnceDuringOutage, TestCleanupSurvivesTransientFailures, TestRetryHonorsRetryAfterAndGrace, TestDownDuringReplacementStopsUp.
- `down --forget` drops the lease record only after a complete inventory and the detail call show no such instance and the user types the label. It never sends a write and nothing calls it automatically. TestForgetNeedsAbsenceAndTypedConfirmation.
