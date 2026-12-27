# Native control-plane acceptance

Run in an authorized test workspace with a source that holds a verified original R2 backup and a separately paired recipient. Use disposable connector records with known expected values, independent protected device state, and the production-shaped private bindings. Record the tested commit, plugin and Worker versions, source and recipient labels, each status transition and the type of evidence observed. Keep credentials, raw records and full device or key identifiers out of test artifacts.

## Evidence register (2026-12-25, WIB)

Status is evaluated **per item**, not by a green UI label. Passing a fixture or a
component test does not complete a live end-to-end scenario. The checkboxes are
intentionally cumulative: leave a row open if any required subcheck is missing.
No live database contents, credentials, key material or complete device IDs
are included here.

### Verified progress and remaining evidence

| Checklist item | Evidence obtained | Still required |
| --- | --- | --- |
| Rollout | Native [`ad972d0`](https://github.com/yogasw/wick/commit/ad972d0) Go vet, 14 package test suites and plugin build passed. Matching plugin SHA-256 `50e64a1f88b204328656504ebdb5045fd650faa3f9905b2ad1e152cb8dd03d23` installed on Kilo and light-node-test; current binary/process and DB health independently checked in that rollout. Both nodes now run core 1.21.0.21-source-build compiled from [`84046f4`](https://github.com/yogasw/wick/commit/84046f4), SHA-256 `944a1b993e3ca5465a4282d2340d259a5f8661995075ab04a679aeb4a749a283`; active `/proc` executables verified. Subsequent quota-protection native update and current plugin hash are recorded below. Gate/Security integrated at [`b2adac9`](https://github.com/yogasw/wick/commit/b2adac9), live versions `138b1839` / `2ada318c` at 100%; Storage remains `1b474bb9`. Ten existing DO namespaces and both Gate domains unchanged. Subsequent quota-protection Gate rollout is recorded below. | Verify the actual fresh passkey prompt/save and the new live Gate approval controls. The core rollout and earlier authenticated inventory are confirmed, but the latest action is not yet observed in the owner session. |
| Source/recipient isolation | Kilo remains source; light-node-test designated recipient. No Kilo restore initiated. | Live physical opt-in still off on Kilo; recipient restore not yet complete. |
| Independent status | Plugin process/health, paired device heartbeat, historical baseline receipt, prior RKMS registration, independent workspace-recovery deposit confirmed. | Valid current physical approval, physical runtime, signed incremental receipt, recipient detached validation/import receipt, and both-peer data match not yet proven. |
| Heartbeat | Go/Worker/UI fixtures cover bounded signed runtime observation, malformed/replayed requests, stale observation, and legacy heartbeat. Both live signed heartbeats confirmed at 11:19 WIB; both remained healthy at the 11:55 WIB status check. After core rollout both returned fresh signed heartbeat at 1.21.0.21-source-build, with healthy databases. After the quota patch, only local health was checked; no manual live DO request was made. | Record freshness during realistic transfer; exercise stale, offline-estimate and revocation on an isolated fixture without revoking production devices. |
| Original R2 backup | Existing original encrypted baseline receipt and original manifest verified independently in previous live recovery-deposit phase. | Record a fresh authorized *disposable* baseline fixture and interrupted upload status; do not replace the historical source backup merely to make this row pass. |
| Workspace recovery deposit | Actual Kilo deposit completed 09:34 WIB; native confirmed exact workspace recovery ciphertext acknowledged in private storage. Recipient workspace release capability deployed with exact owner-passkey requirement. | Record cancelled-passkey negative case and recipient's exact release/Join progression through R2. Deposit is not an import receipt or proof of remote unlock. |
| Physical DB delta | Owner proposal created/read back; historical basis preserved. Synthetic generation-two replay, authenticated target-size budgeting, insufficient quota and tampered/incomplete ciphertext tests passed at `ad972d0`. A no-change cycle is now distinct from a new receipt. Native follow-up returned sync unavailable; candidate present, no approved provisioning. | Enable the explicit native runtime first, then exact current owner policy approval; independently verify detached R2 recovery and generation >1 signed receipt. Exercise changed-page budget/revocation in test fixture, without full fallback. |
| Join / R2 restore | light-node-test native Join runtime enabled; private 320 MiB noswap tmpfs configured; exact trust/key pins and historical ticket exist. Native proof-authenticated polling of the existing exact Join ticket returned `NO_PERMIT` (not a transport failure). Synthetic scratch and tampered/incomplete encrypted replay coverage is not a live recipient restore. | Authorize/reconcile exact recipient permit; verify cached chunk reuse through restart, detached SQLite validation, Gate acknowledgement and preserved recipient identity. No ciphertext cache or signed import receipt was present at last diagnostic. |
| Logical sync | Fixture tests exercise portable data, signed authorization, ciphertext delivery and scope/revocation rules; runtime code can infer profile after verified R2 import. | Both live mapping approvals, discover profiles, capture/apply a controlled approved connector edit, independently verify cursor movement and excluded/local credential behavior. |
| Data match | Signed-evidence, competing-head/conflict and stale recheck tests use fixture data. UI distinguishes advisory node attestations from authoritative match. | Both peers' current signed evidence for identical approved scope, expected counts, controlled mismatch/recheck with no auto-overwrite. No live verified match yet. |
| RKMS | Earlier live per-device registration reported on both devices. Separate native/Workerd synthetic key recovery and revocation checks passed in prior pilot. | Full independent current-state/revocation/read-only owner UI matrix and production remote unlock remain unverified. Never infer remote unlock from registration or recovery deposit. |
| Owner UI | At `b2adac9`: 195/195 Worker, 58/58 Dashboard tests, 43 Chromium browser cases (42 normal plus one disabled-enrollment), typecheck/build passed. Earlier authenticated Workerd fixture bounded an 11-second Join RPC at 4.0s. New exact no-permit Workerd fixture preserved the verified recipient R2 action despite an unrelated 11-second mapping stall, in approximately 4.1s. At 13:05 WIB the owner's live screenshot demonstrated reachable authenticated inventory, still showing Join status unavailable. | Confirm the latest deployed authoritative restore action in the live owner session, exact passkey flow and read-only controls; no permit or match is inferred from the earlier screenshot. |
| Realistic transfer | Prior source baseline receipt and aggregate transfer progress available; protected replay capacity now uses authenticated per-image length without changing historical quota. | Capture recipient verified chunk throughput, reused chunk counts, validation time and longest heartbeat gap under throttled realistic restore; no silent full snapshot fallback. |
| Completion evidence | Native code checks passed and matched binary deployed; Worker/dashboard test evidence is separate from live system state. | Verify actual live owner-session recovery, finish all live scenarios and link/reproduce evidence. |

### 2026-12-26 live follow-up (11:05 WIB)

- The daily request limit reset was demonstrated by a real accepted signed Kilo heartbeat at 07:35 WIB. The December 25 read-only account analytics reported 103,602 Durable Object requests (account-wide, not attributed exclusively to Wick). Today's account-level usage has not been measured. No paid upgrade or repeated analytics query was made.
- Both devices now run core 1.21.0.22-source-build and native plugin from [`d1eb813`](https://github.com/yogasw/wick/commit/d1eb813f04d288f008ae905dfce6a37728d63779). Active core SHA-256 `024baad6f0b12966c941dda8bfe49d01cfcec354219d68982bff997d74e6cd8d` and plugin SHA-256 `efd169c89702ba78ad62bd71d4c03e590b0eb3b0b72c6b765107615afe4a3108` were verified on both; full frontend, app and 14 native suites, vet and builds passed. Actual signed heartbeats were accepted on both installed versions. Both databases remain healthy. Rollback artifacts remain available.
- The owner confirmed reachable Gate inventory and enabled Kilo physical runtime; the exact approved policy was initially rejected by native canonical JSON validation despite an HTTP 200 response. The Gate producer was corrected without relaxing proof or policy checks. The combined restore-authority optimization and canonical JSON fix at [`0dcd5e96`](https://github.com/yogasw/wick/commit/0dcd5e96f74f7dcf8ddba073ca975a292593b09e) passed 200 backend and 64 dashboard tests, strict TypeScript checks and Vite build. A fresh Chromium run was unavailable. Gate `68fc5b73` and Security `273f966a` are deployed at 100%; Storage `1b474bb9` is unchanged. Existing bindings, domains and DO namespaces were preserved. Idle dashboard refresh is now manual; active progress polling is bounded. This is not a measured DO quota reduction.
- At 10:29 WIB, Kilo's managed runtime actually wrote its verified physical provisioning marker after accepting the exact approved policy and encrypted key acknowledgement. At 11:05 WIB, provisioning remains present and `physical_delta_runtime=true`; no physical chain checkpoint, detached recovery marker or verified generation >1 receipt has been observed. Recovery initialization is being diagnosed. Do not request duplicate approval or force an upload; no incremental receipt is inferred.
- The live owner screenshot before the final Gate/Security deployment showed a restore-authority timeout, not a pairing failure. The final owner restore action and recipient permit/import acknowledgement have not yet been observed. At 11:05 WIB light-node-test has no R2 import-ready marker in the inspected device state. Logical capture/apply and both-peer signed match remain unverified.

This dated evidence supersedes earlier observations above where they differ. No additional acceptance checkbox is marked: the current cumulative result remains 22/40 until the remaining required live evidence is recorded.

### 2026-12-26 live follow-up (11:55 WIB)

- The managed Kilo physical provisioning marker remains intact. Code-only physical RPC canonicalization (`54291ae`) was deployed at 11:18 WIB; a single independently executed native proof-bound **Status** diagnostic then returned HTTP 200 and exact remote generation 1. The diagnostic never initialized, published, downloaded, or altered the live database. No further manual proof was issued.
- Kilo's permanent physical recovery stage diagnostics (`510cc1a`) were installed via the official local plugin package at 11:40 WIB. Active core .22 SHA-256 remains `024baad6f0b12966c941dda8bfe49d01cfcec354219d68982bff997d74e6cd8d`; compact native plugin SHA-256 `8c390103be787f2d7b178b7768ab45a3afc82ce5096c816d17cff91ad1e9e20a` and manifest SHA-256 `14dd0970e2d82c691005f2bccbed80a42af5af8caa353439834bcc9018dfce86` were independently verified active. Existing core and paired identity/configuration remained unchanged, old generation drained and prior plugin/manifest rollback retained. Actual root filesystem has approximately 481 MiB free; the protected scratch mount is separately 320 MiB. No source build ran on Kilo. Light-node remains on the prior .22 plugin.
- Managed diagnostic metadata showed `chain-initialize` at 11:41 and 11:44 WIB despite exact authorized Status succeeding. The native initialization path redundantly traversed the same complete root/current authorization twice. The integrated synthetic test reproduced two root checks, while the corrected exact combined verifier performed one fresh root/current graph check, plus final local signed policy check, with exact proof, distinct generic authorization fallback, and revocation/atomic chain checks retained. 202/202 backend tests and strict TypeScript passed.
- Security-only code at [`bd110f24`](https://github.com/yogasw/wick/commit/bd110f24d465139cf4666fcea27dff24ba3821a9) is live at 100% version `92e24b76`. Gate remains `cb8d99e2`, Storage `1b474bb9`; exact previous code and rollback versions were preserved. At 11:55 WIB, Kilo's managed runtime had created the local encrypted physical checkpoint, generation 1, with the device operation lock held. This proves successful historical local bootstrap under the approved scope; detached R2 recovery marker and a signed independent generation >1 receipt are still outstanding. A local checkpoint or a diagnostic label is not interchangeable with a signed incremental receipt.
- Actual authenticated Gate owner session at 11:22 showed expired permit and restore-authority timeout; at 11:32 after `38db5c5`, the reason advanced to backup-evidence timeout. The duplicate source lookup was removed using same-request exact current verified source evidence in [`98df62d`](https://github.com/yogasw/wick/commit/98df62d80b0545096cc12310f750302d641df197); source/recipient mutation checks remain independent, and the workspace recovery challenge now uses the same exact typed validator as the server. 201 backend, 65 dashboard, strict TypeScript, Vite, and a direct Workerd real source-custody/SQLite DO fixture with synthetic backup/owner/identity, expired renewal and recipient proof/preview/revocation passed. Gate `cb8d99e2` is deployed. No current owner result after that version is yet verified: the temporary authenticated browser session ended; the owner was asked to use the exact recipient action if available. No recipient import receipt, mapping/cursor or Data Match proof is recorded.

These observations supersede earlier entries where they differ. Cumulative checklist remains **22/40**, since the full live scenarios are not yet complete.

### 2026-12-26 verified detached source recovery (12:10 WIB)

- At 12:05 WIB native diagnostics reported a prior `provider-recovery` failure at 12:01:21, with the encrypted generation-one checkpoint intact and a later managed retry holding the device lock. Root storage on the actual Wick data filesystem fell to about 341 MiB free. The inactive, reproducible Go compilation cache was cleared using `go clean -cache` only; approximately 506 MiB reclaimed, database health remained OK, and module cache, keys, configuration, original backup, and rollback artifacts were not removed.
- At 12:08 WIB all 154 retained baseline ciphertext chunks were observed at exactly the signed expected indices and lengths, for 160,518,536 bytes total; cache files were private mode 0600 and owned by root. The native cache only publishes these files after independent digest/length verification and current authorization. The previous diagnostic error predates the successful later cache writes.
- At 12:10 WIB the managed runtime's normal setup return was independently observed with a generation-one checkpoint and both generation-one recovery verification markers recorded (12:08:21 WIB). The fully verified ciphertext cache and detached plaintext scratch were cleaned by the existing runtime; scratch contains zero files, journal retains the encrypted checkpoint and lock only, and root data filesystem has about 986 MiB free. The marker is written only after the detached R2 reconstruction, authenticated receipt, schema/integrity and exact-chain recovery verification; the diagnostic label by itself is not evidence. This confirms **source backup recoverability**, not a generation >1 incremental receipt, recipient import or two-peer Data Match.
- Ari reported that the Devices UI still looks unchanged at 12:06 WIB. The temporary owner browser session was no longer available after its environment restarted; the actual latest owner-visible diagnostic remains unknown. Independent source audit of the deployed exact Join evidence adapter and its Gate status conversion found no additional deterministic mismatch. Do not deploy speculative changes or infer an authorization; the recipient must show the current correct action and complete fresh owner passkey approval before import.

No additional acceptance checkbox is marked: the cumulative checklist remains 22/40 until the full live incremental and recipient scenarios have independent evidence.

### 2026-12-26 live follow-up (16:41 WIB)

- The owner-authorized exact `4f7cc95` rollout is live. Both Kilo and light-node-test run
  core 1.21.0.23-source-build and the matching Control Plane plugin. The active binaries and
  healthy local databases were verified on both; Kilo handed over gracefully and
  light-node-test restarted separately. Exact rollback artifacts were retained.
- Gate, private Security and R2 Storage were deployed at 100% before enabling the new graph.
  The existing original bindings, two Gate domains and ten SQLite Durable Object namespaces
  were verified unchanged. Security's whitespace-only compact build preserved the executable
  semantics and legacy passkey module. Public RKMS pins and distinct existing
  source/validator identities were installed while feature flags were off. The two exact
  rebaseline flags were then enabled without altering key material or granting upload
  authorization.
- Kilo's read-only physical sync preflight returned success without requesting upload. The
  old independently verified physical checkpoint remains generation 1. The production source
  has grown by more than the old signed changed-page budget. The independently calculated
  current SQLite catalog digest differs from the historical signed schema, while foreign-key
  checks report no violations. Exact old-schema capture therefore correctly fails closed
  before a budget-triggered successor can be prepared. No new R2 backup, live restore or
  incremental generation >1 was verified.
- The next rebaseline candidate must bind the independently configured exact target schema
  to the retained historical source pin and signed proposal. An old-schema mismatch alone is
  not authorization. The new target must pass detached SQLite schema, integrity and
  foreign-key checks; the owner must explicitly approve the exact scope, and the
  independently enrolled validator must verify the staged successor before activation. Do
  not request another pairing or overwrite the historical backup. Source, recipient and
  matching checkboxes remain open.

### Completed component/fixture subchecks

These are the previously passed Go/Worker/browser suites, not a declaration of
live acceptance. Native checks at `ad972d0` and Worker/dashboard checks at
`8cdec276` cover the following cases:

- [x] Proof-bound heartbeat, malformed/replayed observation and legacy fallback; current, stale, offline-estimate and revoked device presentation (`worker/test/registry.test.ts`, `internal/nodeclient/client_test.go`, `dashboard/e2e/device-list.spec.ts`).
- [x] Exact per-index chunk receipt, bounded manifest, durable retry and revocation (`sync/chunk-progress.test.ts`).
- [x] Exact recovery witness and private R2 replica, expired/revoked witness denial, per-device approval and read-only UI (`sync/workspace-recovery-deposit.test.ts`, `dashboard/e2e/workspace-recovery-deposit.spec.ts`).
- [x] Exact physical policy passkey, durable result resume, same-scope expiry renewal and no repeat prompt in fixtures (`sync/owner-policy-legacy-stepup.test.ts`, `dashboard/e2e/physical-approval.spec.ts`).
- [x] Synthetic signed historical baseline/receipt chain, native capture/retry/replay, exact authenticated target capacity and tampered/incomplete delta denial (`sync/physical-delta-runtime.test.ts`, `internal/sqlitepages/runner_linux_test.go`, `internal/sqlitepages/sealed_delta_test.go`, `node_physical_restore_linux_test.go`).
- [x] Reopened verified Join chunk cache, revocation and corrupt-cache denial, exact historical ticket selection/renewal and signed preview distinct from match (`internal/snapshotstream/join_chunk_cache_linux_test.go`, `sync/join-r2-restore-policy.test.ts`).
- [x] Signed per-component match with deleted records, stale/wrong scope, concurrent head change, competing heads and conflict denial (`sync/logical-data-match.test.ts`).
- [x] Exact scoped RKMS approval, disabled/read-only device controls, expiry/revocation and no automatic legacy registration upgrade (`kms/approvals.test.ts`, `dashboard/e2e/device-kms-approvals.spec.ts`).

The actual cancelled-passkey browser case, live timed transfer with an actual
recipient process restart, both-device signed cursor/match proof and current
independent RKMS evidence remain outstanding; a component test alone does not
satisfy these live requirements.

### Latest Gate regression and local Manager checks

- [x] Reproduce populated owner inventory with stalled private Join status in a local authenticated Workerd fixture.
- [x] Verify bounded response, unknown Join/match state and unauthorized inventory rejection in the fixture.
- [x] Deploy and verify Gate revision/version at 100% without changing existing DO namespaces or domain routes.
- [x] Confirm real authenticated owner session can see the device inventory (13:05 WIB screenshot, before latest action rollout; Join still unavailable then).
- [x] Verify a populated Workerd no-permit case preserves the exact actionable restore scope while unrelated mapping reads stall; unknown match remains unverified.
- [x] Deploy Gate/Security code and a sole owner-deployed exact device navigation origin pin at 100%; validate existing namespaces/domains and the unchanged Storage Worker. Kilo's fixed Control Plane link is configured; no origin is guessed for light-node-test.
- [x] Owner screenshot of local Wick Manager settings update showed HTTP 428, confirming the existing passkey-proof requirement was enforced, not bypassed.
- [x] Generic Manager/Common API FE update [`d464b154`](https://github.com/yogasw/wick/commit/d464b154) passed 11/11 and 10/10 unit tests respectively, Manager check/build, and existing Go passkey/service authorization tests.
- [x] Build and install matching core 1.21.0.21-source-build on both Kilo (graceful handoff) and light-node-test (systemd restart), retaining prior core rollback. Verify active executable SHA-256 and unchanged plugin binary independently, database health and fresh signed heartbeat from both nodes.
- [x] Verify embedded Manager asset bundle SHA-256 `14a206325dce410e4028bd561db264f3052e0abddc2c17bc83ed64846a7c30b7` and unauthorized Kilo Manager asset/admin GET remains HTTP 403. This verifies the deployed protected surface, not authenticated save behavior.
- [ ] Confirm actual fresh passkey prompt/save in the owner's authenticated local Manager, then exact local physical opt-in and Gate approval. No passkey enforcement was removed.
- [ ] Confirm the latest live Gate recipient action, approval and resulting signed permit, not just the inventory or fixture status. No route gains authority from navigation metadata.

### Durable Object daily quota incident and request-pressure mitigation

The owner reported a Cloudflare notice that the account exceeded 100,000
Durable Object requests for the day. The notice indicated reset at December
26, 00:00 UTC (07:00 WIB). At the incident, account-wide usage and attribution were not yet verified.
After the reset, the authorized read-only analytics query measured 38,960 raw
requests at 15:12 WIB (Gate 22,390; Security 16,570; Storage 0 in the returned
Durable Object namespace groups). This is adaptive account analytics, not an
exact billable limit balance or guarantee of headroom. No paid upgrade was
performed.

- [x] Implement bounded native per-device shared outage backoff and reduced idle cadence at [`1cc9d63`](https://github.com/yogasw/wick/commit/1cc9d63). Fourteen Go suites, vet, build, single half-open probe/race guards, Retry-After bounds and retained receipt replay tests passed.
- [x] Install matching quota-protection native plugin on Kilo and light-node-test, SHA-256 `d9a4b98a936401437b0ccc1b4cb23a18e2429c193046692bdad4fb11dd7772a4`; core 1.21.0.21-source-build unchanged. Verify local service and database health only, without generating a new manual live DO request.
- [x] Implement dashboard polling reductions at [`1e670832`](https://github.com/yogasw/wick/commit/1e670832) and final guard update [`8e9f830b`](https://github.com/yogasw/wick/commit/8e9f830b): hidden/offline auto-poll suspension, single-flight backoff, deferred Audit, reduced summary/idle cadence. Typecheck, build, 61 unit tests and 44 Chromium browser cases passed for the prior quota commit; four targeted browser cases passed for the final change.
- [x] Deploy final Gate asset-only quota update at version `24c9b197` (100% traffic). Exact local Workerd asset-only checks passed; all 65 bindings, ten DO namespaces and both Gate domains preserved. Security `2ada318c` and Storage `1b474bb9` unchanged.
- [x] Confirm provider quota reset with a real signed heartbeat (07:35 WIB) and measure account analytics after reset (38,960 raw requests at 15:12 WIB). This does not prove the limit can never be reached again.
- [ ] After service recovery, verify current authenticated owner status and exact native proof; complete local opt-in/passkey, recipient permit and verified receipts. No new receipt, restore, data match or production upload was verified during this incident.

Illustrative per-day request model for the previously observed idle setup:

| Modeled traffic, not metered DO units | Before | After |
| --- | ---: | ---: |
| Visible inventory, Audit, and bounded device summaries (two devices) | 28,800 browser GETs | at most 2,448 browser GETs |
| Idle native ingress, both devices, physical runtime disabled | ~11,520 HTTP requests | ~4,080 HTTP requests |

This is not a guarantee of free-tier headroom. Additional tabs, active
transfers, open setup panels, nested private RPCs, other Workers and device
activity may consume additional quota; actual account metrics are still
needed. The native breaker is process-local and retries are bounded, not a
persistent account-wide reset tracker. No automatic approval or receipt bypass
was introduced.

**Safe next sequence:** The provider quota reset and Kilo's local physical
opt-in are confirmed. Preserve the old signed recovery scope and independently
verify the schema-transition candidate before requesting the new exact owner
passkey in Gate Devices. A successful preflight is not a new incremental
receipt. The separately enrolled validator must confirm the staged successor
before it is activated. Do not repeatedly stage manually, bypass the schema
check or re-pair a device.
Preserve Kilo's historical root and exact candidate. The protected 320 MiB
scratch now budgets each authenticated base/target length plus headroom within
the signed quota; it still fails closed if a generation cannot fit.
Complete recipient-only R2 restore, exact mappings and two-peer signed match;
then verify repeatable physical increment and detached recovery against a
new signed generation. Keep each remaining checkbox open until its entire
scenario is recorded.

## Rollout and status sign-off

- [ ] Run and record the Go tests, vet and plugin build before rollout. Deploy and verify the Gate Worker and dashboard first, then install the matching native plugin in the authorized test environment. Confirm version, enabled state, running process and health independently.
- [ ] Use only an isolated recipient for restore. Kilo is the source and must never receive a restore. Kilo's physical runtime is now enabled; the independently approved successor scope and recipient restore are still pending.
- [ ] Record each status independently: (1) plugin installed, enabled, running and healthy, (2) verified heartbeat, (3) physical runtime state, (4) authoritative data match, (5) recipient restore state, (6) verified original baseline receipt, (7) currently valid physical policy, and (8) separately verified Join/import receipts. An expired historical baseline trust window does not establish expiry of the current incremental policy. Missing evidence leaves the corresponding status unchecked.

## Acceptance scenarios

- [ ] **Heartbeat.** A fresh signed heartbeat makes the correct device Online and updates Last ping. An unsigned or replayed observation cannot update runtime evidence. A legacy heartbeat can update Last ping without extending the lifetime of its previous runtime observation. When a device crosses the five-minute threshold, remove current runtime text and show Stale. Verify the offline estimate and revocation state separately.
- [ ] **Original R2 backup.** With no completed backup, show pending or unavailable. Upload and verify a test baseline through the authorized source. Confirm the independent signed receipt for the selected manifest before treating that baseline as verified. An interrupted or incomplete multipart upload must keep the incomplete status.
- [ ] **Workspace recovery deposit.** Select the exact verified backup. The source recovery panel shows owner action only when the authoritative deposit state requires it. Cancel authentication and verify that no deposit completes. Complete owner approval and verify the committed recovery envelope for the selected backup. Confirm that Join unblocks for that backup.
- [ ] **Physical DB delta.** Observe setup pending, confirm that exact physical-policy approval requires the owner's passkey, and verify that approval alone leaves sync unverified. Change one supported SQLite page and verify the independent incremental receipt. A successful no-change cycle must not be counted as a new incremental receipt. Remove authorization or exceed the changed-page budget and require a paused or review state with no full backup fallback.
- [ ] **Join and R2 restore.** Start Join for the recipient. Only the recipient can offer the restore approval for that exact source, recipient and backup. The source can prepare the approved envelope and link to the recipient. Confirm the source makes no recipient chunk reads and exposes no restore approval button. While downloading on the recipient, restart the runtime and confirm existing authenticated chunks are reused. Exercise insufficient disk or protected scratch, stale authorization, interruption, and a modified cache file. Confirm retry or blocked UI and no preview acknowledgement. On success, check the recipient's detached SQLite validation and Gate acknowledgement. Verify recipient identity is preserved and the source never performs recipient restore.
- [ ] **Logical sync.** Confirm restore acknowledgement alone leaves portable sync pending. Approve the exact source and recipient mapping and verify that each runtime discovers its profile without a manual profile override. Edit a supported connector record and verify signed capture, authorized apply and cursor movement. Confirm an invalid cohort or mismatched mapping blocks apply. Inspect excluded records and local credentials on both nodes.
- [ ] **Data match.** While one peer has not submitted current signed evidence, require pending or unverified UI even when the other peer reports local attestation. After both peers submit evidence for the same approved scope, verify the dashboard reports matched with the expected component counts. Introduce a controlled mismatch and verify conflict without automatically overwriting the record. Recheck after resolving it and verify that stale evidence cannot satisfy a fresh request.
- [ ] **RKMS.** Verify unavailable, pending and registered states against the independent KMS authority. Check that a verified R2 deposit or detached restore cannot advance RKMS registration or demonstrate remote unlock. Verify revocation and that a read-only owner session sees the appropriate status without write controls.

## Completion evidence

- [ ] Exercise the owner UI with a write-capable passkey session and a read-only session. Record which device, approval card and evidence appeared at each step. Test disabled bindings and malformed, absent or stale node observations with no positive status inferred from them.
- [ ] Use a realistic backup and throttled storage. Capture per-tick verified bytes and chunks, requests for retained chunks, time to preview, and the longest gap between verified heartbeats. If a protected load holds the device lock long enough to make heartbeat stale, verify the UI reflects that gap and recovers after the next verified heartbeat.
- [ ] Run the changed Go package tests, vet and plugin build, and the Worker and dashboard tests. Link successful output and list outstanding scenarios with their concrete blockers. Live scenarios are pending until their evidence has been recorded.
