# Control Plane — architecture

One writer (the **source** node) and any number of **mirror** devices hold the
same Wick data. Everything here ships as the `control_plane` service plugin;
core keeps only the boot key boundary, the restore write fence and Host API
scopes.

## Pieces

| Piece | Where | Job |
|---|---|---|
| Gate (management Worker) | `worker/src/` (main `sync-identity.ts`), dashboard `dashboard/` | Public ingress: owner dashboard, device pairing, heartbeats, `/v1/chunks`, `/v1/database-join/r2/*` |
| Security Worker | `sync/three-worker-security-entrypoint.ts` | Owner step-up (passkey), Join passkey + auto-approve grants, baseline/rebaseline signer, key-envelope registry, KMS rewrap/release |
| Authority Worker | `sync/consolidated-control-entrypoint.ts` | Chunk/physical-delta progress, Join authority, R2 restore policy, rebaseline staging |
| Storage Worker | `sync/compact-storage-entrypoint.ts` | Ciphertext only (R2 buckets), verifies leases; never sees keys |
| Node (Go) | `*_linux.go`, `internal/` | Capture, encrypt, upload, restore, validate; state in `/root/.local/state/wick-control-plane/device` |

## Sync flow

1. **Pair**: owner generates a pairing token in Gate; the node enrolls with a device key (proof of possession).
2. **Baseline**: the source captures an SQLite snapshot, encrypts it with a fresh data key, uploads chunks to R2, and gets a signed receipt.
3. **Physical deltas**: the source ships changed SQLite pages, chained to the baseline (`physical-chain`).
4. **Rebaseline** (schema change or delta budget used up): the source prepares a new baseline; the Security signer approves it (owner passkey, or automatically with `REBASELINE_AUTO_APPROVE`); a validator restores it from R2 (another node, or the source itself with same-node validation); then activation switches the chain.
5. **Join (mirror)**: the owner approves the device once with a passkey and picks an auto-approve window (1h / 24h / until done). The device restores from R2; expired Join steps renew by themselves inside the window (`sync/join-policy.ts`); revoke ends it.
6. **Merge** (one-time import of another database into the source) uses the logical path; afterwards the device joins normally.

## Who holds which key

| Key | Holder | Notes |
|---|---|---|
| Device key | each node (root-owned state dir) | Proves identity to Gate |
| Source local recovery key | source node | Opens the source's own snapshot/delta keys |
| Workspace recovery key (shared workspace key) | KMS (`WORKSPACE_RECOVERY_PRIVATE`) + every approved device, in memory only (fetched through Gate after start, never written to disk; the legacy `workspace-key.json` is deleted after a successful fetch) | Released once per device after the owner-approved Join, sealed to the device's Join recovery key (`kms/workspace-key-release.ts`). Later baselines reach the device as the original workspace-recovery envelope (no per-device rewrap) |
| Baseline policy signing key | Security Worker secret | Signs baseline/rebaseline approvals and source Join trust |
| Chunk receipt key | Security/signing Worker secret | Signs receipts and rebaseline activation |

## Known follow-ups

- **Workspace key rotation on revoke** (deferred). Today revoke stops every future release to that device:
  the Join restore policy marks the node revoked (no new permit, artifact, key release or pass-through) and
  forgets its release record. The key lives only in device memory, so after a restart a revoked device cannot
  fetch it again; rotation is only needed against a device that copied the key while it was running. Rotation needs
  epoched workspace keys in a Security DO, an owner-signed rotation record the source adopts instead of the
  root-owned `WorkspaceRecoveryPublicPath`, a forced rebaseline, and re-release to remaining devices.
- **Mirror physical-delta follower**. Done: the apply engine (`mirror_follower_linux.go`: strict receipt
  order, replay into a private image, atomic swap under the core write fence, lineage switch on rebaseline)
  and read access to the source chain (Authority `mirrorReader` behind `PHYSICAL_DELTA_MIRROR_ENABLED`,
  allowed only for a registered, unrevoked node holding a shared-key release; Go `NewPhysicalDeltaMirror`
  can only call `physical_delta_next`/`read`). Still missing before continuous logical sync can be removed:
  the contract/registry layer also exists: purpose `workspace-delta` (chunkwire, `key-envelope-contract.ts`),
  Go `PrepareWorkspaceDeltaEnvelope`/`OpenWorkspaceDeltaEnvelope`, and registry `readMirror` (pinned to the
  approved source `delta` policy + stored envelope, read only by a live node that `sharedKeyMirror` approves;
  reasons `key_envelope_mirror_scope|not_live|not_approved`). Still missing: (1) approval wiring: the
  physical remote policy and rebaseline target carry `workspaceDeltaEnvelopeSHA256` and the owner/auto approval
  sets that policy; (2) the source prepares and publishes it with the local `delta` envelope; (3) the Security
  entrypoint injects `sharedKeyMirror` (binding to the Authority join registry) and exposes `readMirror`;
  (4) the node loop (Next → Read → open with the in-memory workspace key → `applyMirrorDelta`) and its Gate
  status code. Then Gate Join stops
requiring `GATE_LOGICAL_SYNC_INGRESS_ENABLED`, and `node_sync_linux.go`, `internal/syncrunner` and
  `internal/sqlitedelta` (used only by continuous logical sync) are deleted; the one-time Merge import stays.
- **One status translation**. The node maps its display strings to advisory codes
  (`node_runtime_observation_linux.go`) and the dashboard maps the codes back to labels (`owner-view.ts`);
  the node should emit codes straight from its state machine.

## Settings (Worker env)

| Key | Worker | Meaning |
|---|---|---|
| `REBASELINE_AUTO_APPROVE` | Security | `"true"`: rebaseline approval without passkey (audit actor `auto-policy`), target schema from the source |
| `REBASELINE_SAME_NODE_VALIDATION` | Gate, Authority, Security | `"true"` (with auto): source validates its own R2 restore (`same-node-r2-restore-v1`) |
| `REBASELINE_SAME_NODE_RECOVERY_PUBLIC` | Gate | Validation recovery public key for same-node validation |
| `REBASELINE_SOURCE_NODE_ID` / `REBASELINE_VALIDATOR_NODE_ID` | all | Configured source and validator (equal allowed only with same-node validation) |
| `GATE_JOIN_AUTO_RESUME_ENABLED` | Gate | `"true"`: recipient heartbeat renews expired Join steps inside the owner window |
| `PHYSICAL_DELTA_MIRROR_ENABLED` | Authority | `"true"`: approved shared-key mirrors may read the source physical-delta chain |
| `WORKSPACE_KEY_RELEASE_ENABLED`, `WORKSPACE_KEY_EPOCH` | Security | Release the shared workspace key to approved devices; epoch of the current key |
| `REBASELINE_TARGET_SCHEMA_SHA256` | Security | Manual mode only: pinned target schema |

Node side: `/etc/wick/control-plane/rebaseline-source-anchor.json` (`autoRebaseline: true` for automatic mode); for same-node validation a Join trust file with `sameNodeValidationOnly: true`.

## Debugging

- **Gate**: Devices page shows per-device status; rebaseline blocked stages and the automatic outcome (`auto` reason codes, labels in `dashboard/src/rebaseline-status.ts`); Join deny reasons (`joinDenyLabels` in `sync/join-policy.ts`); heartbeat `databaseJoin.autoResume`.
- **Node state dir** (`/root/.local/state/wick-control-plane/device`): `rebaseline-*` attempt folders (`rebaseline-expired-recovery.json`, `rebaseline-schema-selection.json`, `rebaseline-proposal-reference.json`), `physical-chain` checkpoint, Join permit dir. The shared workspace key is never on disk (memory only); a legacy `workspace-key.json` is deleted after the next successful KMS fetch.
- Every deny path returns a reason code; unknown codes are shown verbatim in Gate.

## Build and deploy

`./deploy.sh [--dry-run]` deploys KMS, command signer and management (Gate). Production `wick-cp-prod-*` Workers are esbuild bundles of the entrypoints above (ESM, `cloudflare:workers` and `node:*` external); bindings per Worker are listed in `tools/logical-no-new-worker-plan.ts`. Node plugin: `wick plugin build --kind service control_plane`.
