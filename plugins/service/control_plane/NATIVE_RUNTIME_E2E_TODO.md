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
| Rollout | Native [`ad972d0`](https://github.com/yogasw/wick/commit/ad972d0) Go vet, 14 package test suites and plugin build passed. Matching plugin SHA-256 `50e64a1f88b204328656504ebdb5045fd650faa3f9905b2ad1e152cb8dd03d23` installed on Kilo and light-node-test; current binary/process and DB health independently checked. Gate fix [`8cdec276`](https://github.com/yogasw/wick/commit/8cdec276), deployment version `b0f628df`, live at 100%; all ten existing DO namespaces and both Gate domains unchanged. | Verify actual authenticated owner entrypoint in the live session; synthetic timeout regression is fixed, but owner session acceptance is pending. |
| Source/recipient isolation | Kilo remains source; light-node-test designated recipient. No Kilo restore initiated. | Live physical opt-in still off on Kilo; recipient restore not yet complete. |
| Independent status | Plugin process/health, paired device heartbeat, historical baseline receipt, prior RKMS registration, independent workspace-recovery deposit confirmed. | Valid current physical approval, physical runtime, signed incremental receipt, recipient detached validation/import receipt, and both-peer data match not yet proven. |
| Heartbeat | Go/Worker/UI fixtures cover bounded signed runtime observation, malformed/replayed requests, stale observation, and legacy heartbeat. Earlier live heartbeats and health checks independently confirmed. | Record live latest signed heartbeat on both nodes after rollout; exercise stale, offline-estimate and revocation states in an isolated fixture without revoking production devices. |
| Original R2 backup | Existing original encrypted baseline receipt and original manifest verified independently in previous live recovery-deposit phase. | Record a fresh authorized *disposable* baseline fixture and interrupted upload status; do not replace the historical source backup merely to make this row pass. |
| Workspace recovery deposit | Actual Kilo deposit completed 09:34 WIB; native confirmed exact workspace recovery ciphertext acknowledged in private storage. Recipient workspace release capability deployed with exact owner-passkey requirement. | Record cancelled-passkey negative case and recipient's exact release/Join progression through R2. Deposit is not an import receipt or proof of remote unlock. |
| Physical DB delta | Owner proposal created/read back; historical basis preserved. Synthetic generation-two replay, authenticated target-size budgeting, insufficient quota and tampered/incomplete ciphertext tests passed at `ad972d0`. A no-change cycle is now distinct from a new receipt. Native follow-up returned sync unavailable; candidate present, no approved provisioning. | Exact current owner policy approval; explicit native runtime activation; independently verify detached R2 recovery and generation >1 signed receipt. Exercise changed-page budget/revocation in test fixture, without full fallback. |
| Join / R2 restore | light-node-test native Join runtime enabled; private 320 MiB noswap tmpfs configured; exact trust/key pins and historical ticket exist. Native proof-authenticated polling of the existing exact Join ticket returned `NO_PERMIT` (not a transport failure). Synthetic scratch and tampered/incomplete encrypted replay coverage is not a live recipient restore. | Authorize/reconcile exact recipient permit; verify cached chunk reuse through restart, detached SQLite validation, Gate acknowledgement and preserved recipient identity. No ciphertext cache or signed import receipt was present at last diagnostic. |
| Logical sync | Fixture tests exercise portable data, signed authorization, ciphertext delivery and scope/revocation rules; runtime code can infer profile after verified R2 import. | Both live mapping approvals, discover profiles, capture/apply a controlled approved connector edit, independently verify cursor movement and excluded/local credential behavior. |
| Data match | Signed-evidence, competing-head/conflict and stale recheck tests use fixture data. UI distinguishes advisory node attestations from authoritative match. | Both peers' current signed evidence for identical approved scope, expected counts, controlled mismatch/recheck with no auto-overwrite. No live verified match yet. |
| RKMS | Earlier live per-device registration reported on both devices. Separate native/Workerd synthetic key recovery and revocation checks passed in prior pilot. | Full independent current-state/revocation/read-only owner UI matrix and production remote unlock remain unverified. Never infer remote unlock from registration or recovery deposit. |
| Owner UI | At `8cdec276`: 194/194 Worker and 56/56 Dashboard tests, typecheck/build passed. Populated authenticated Workerd fixture with an 11-second stalled private Join RPC returned inventory in 4.0 seconds, with Join unknown and match unverified. | Verify live authenticated owner API, passkey flow and read-only session with the current deployment; do not infer success from synthetic fixtures. |
| Realistic transfer | Prior source baseline receipt and aggregate transfer progress available; protected replay capacity now uses authenticated per-image length without changing historical quota. | Capture recipient verified chunk throughput, reused chunk counts, validation time and longest heartbeat gap under throttled realistic restore; no silent full snapshot fallback. |
| Completion evidence | Native code checks passed and matched binary deployed; Worker/dashboard test evidence is separate from live system state. | Verify actual live owner-session recovery, finish all live scenarios and link/reproduce evidence. |

### Latest Gate regression checks

- [x] Reproduce populated owner inventory with stalled private Join status in a local authenticated Workerd fixture.
- [x] Verify bounded response, unknown Join/match state and unauthorized inventory rejection in the fixture.
- [x] Deploy and verify Gate revision/version at 100% without changing existing DO namespaces or domain routes.
- [ ] Confirm real authenticated owner session sees the device inventory and the required exact approval controls. A timeout fix does not itself grant recipient recovery or physical policy.

**Safe next sequence:** Confirm repaired Gate owner ingress in a live authenticated
session, then verify current native heartbeats. Preserve Kilo's
historical root and exact pending physical candidate. Use the existing
authorized opt-in/passkey controls, not direct DB edits or a second pairing.
Complete recipient-only R2 restore, exact mappings and two-peer signed match;
then verify repeatable physical increment and detached recovery against a
new signed generation. Keep each remaining checkbox open until its entire
scenario is recorded.

## Rollout and status sign-off

- [ ] Run and record the Go tests, vet and plugin build before rollout. Deploy and verify the Gate Worker and dashboard first, then install the matching native plugin in the authorized test environment. Confirm version, enabled state, running process and health independently.
- [ ] Use only an isolated recipient for restore. Kilo is the source and must never receive a restore. Kilo's physical runtime is currently off and requires explicit opt-in before that status can be exercised.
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
