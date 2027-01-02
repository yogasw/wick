# Control Plane — architecture

One writer (the **source** node) and any number of **mirror** devices hold the
same Wick data. Everything here ships as the `control_plane` service plugin;
core keeps only the boot key boundary, the restore write fence and Host API
scopes.

## Pieces

| Piece | Where | Job |
|---|---|---|
| Gate (management Worker) | `worker/src/` (main `gate.ts`, dashboard `dashboard/` built and inlined at bundle time) | Public ingress: owner dashboard, device pairing, heartbeats, `/v1/chunks`, `/v1/database-join/r2/*` |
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
- **Mirror physical-delta follower** (done, behind settings). Source: after each physical cycle start it
  wraps its delta key to the pinned workspace key (`node_workspace_delta_linux.go`, anchor
  `WorkspaceRecoveryPublicPath`) and publishes a `workspace-delta` envelope; the key-envelope registry adopts
  it, pinned to the approved source `delta` policy. Mirror: `node_mirror_runtime_linux.go` (cfg
  `physical_mirror_runtime`, root-owned `/etc/wick/control-plane/mirror-follower.json`, metadata-only
  `mirror-head.json`) pulls next/read through `NewPhysicalDeltaMirror`, reads the adopted envelope copy
  (all-zero digest) through `readMirror` (Security asks the Authority `JoinMirrorAuthority`), opens it with the
  in-memory workspace key and applies with `mirrorFollower.Step` under the core write fence. Status goes through
  the physicalDelta codes. A mirror node never runs the continuous logical tick. Lineage switch after a
  rebaseline still needs a new R2 restore (the follower pauses with `mirror_delta_other_lineage`).
  Node-side setup: after the owner-approved Join restore, `control_plane join <source> -key-id K -database P
  -scratch D [-dry-run]` (root) writes `mirror-follower.json` from the verified restore permit; the follower
  then starts on the next tick with no Wick Admin step (`physical_mirror_runtime` empty = on once that root-owned
  file exists; `false` keeps it off).
- **Logical sync removed (Join = R2 restore + mirror follower)**. Node side gone: logical runtime, mapping setup,
  `internal/logicalmerge`, `nodeclient` logical runner/supervisor/replica host; the heartbeat reports
  `logicalSync: "off"`. Gate: `/v1/logical-sync/*` answers 410 `logical_sync_removed`; Join needs
  `GATE_PHYSICAL_MIRROR_ENABLED` (else 409 `database_join_mirror_required`); the dashboard shows Merge as unavailable.
  The Join wire strategy value stays `logical-merge` (it now means R2 restore Join).
  **Logical Durable Objects are tombstones** (`sync/logical-tombstones.ts`): the Authority Worker still exports
  `LogicalMappingRegistry`, `LogicalPolicyRegistry`, `LogicalSyncRegistry` (Durable Objects) and the logical
  service entrypoints (Authority, plus `PrivateLogicalStorage` in Storage and `LogicalMappingAuthorization` in
  Security) under their old names, so a content-only upload still matches the existing namespaces and bindings.
  Every `fetch` answers 410 `logical_sync_removed`; the DOs clear leftover alarms. Retire them in this order:
  1. **Deploy tombstones** (content-only, `tools/worker-deploy.ts`): Gate (410 on `/v1/logical-sync/*`,
     Merge unavailable), then Authority, Storage, Security. Watch the Authority logs for 24h: no
     `logical_sync_removed` from a caller other than a stale node.
  2. **Drop the logical bindings**: remove the `LOGICAL_*` service bindings from Gate/Security and the
     `LOGICAL_MAPPING_REGISTRY`, `LOGICAL_POLICY_REGISTRY`, `LOGICAL_SYNC` Durable Object bindings from the
     Authority Worker. A binding to a deleted class blocks the migration, so this step comes first.
  3. **Full (non content-only) upload of the Authority Worker** with the migration below and the bindings
     from step 2 removed. This permanently deletes the three namespaces and their stored data (only
     logical mapping/policy/cursor bookkeeping; no chunk or key material lives there):
     ```toml
     [[migrations]]
     tag = "v-logical-sync-removed"
     deleted_classes = ["LogicalMappingRegistry", "LogicalPolicyRegistry", "LogicalSyncRegistry"]
     ```
     (upload API metadata: `"migrations": {"old_tag": "<current tag>", "new_tag": "v-logical-sync-removed",
     "steps": [{"deleted_classes": [...]}]}`; read the current tag from the Worker settings first.)
  4. **Delete the code**: `sync/logical-tombstones.ts`, the tombstone re-exports, `sync/logical-*`,
     `tools/logical-*provider-plan.ts`, and the Gate mapping/match paths (`GATE_LOGICAL_*`,
     `LOGICAL_MAPPING_*` in `worker/src/index.ts`); content-only upload again.
- **Merge (deferred)**: Merge = one-time snapshot import into the source (owner reviews conflicts), then normal Join.
  Not built.
- **One status translation** (done). `sync/runtime-status.json` is the only list of node runtime codes and
  their owner labels: Gate validates heartbeats with it (`sync/native-runtime-observation.ts`), the dashboard
  labels from it (`owner-view.ts`), and the Go node embeds it and never emits a code outside it
  (`node_runtime_observation_linux.go`). The node still derives codes from its display strings; emitting codes
  straight from the Join restore callback is a follow-up.

## Settings (Worker env)

| Key | Worker | Meaning |
|---|---|---|
| `REBASELINE_AUTO_APPROVE` | Security | `"true"`: rebaseline approval without passkey (audit actor `auto-policy`), target schema from the source |
| `REBASELINE_SAME_NODE_VALIDATION` | Gate, Authority, Security | `"true"` (with auto): source validates its own R2 restore (`same-node-r2-restore-v1`) |
| `REBASELINE_SAME_NODE_RECOVERY_PUBLIC` | Gate | Validation recovery public key for same-node validation |
| `REBASELINE_SOURCE_NODE_ID` / `REBASELINE_VALIDATOR_NODE_ID` | all | Configured source and validator (equal allowed only with same-node validation) |
| `GATE_JOIN_AUTO_RESUME_ENABLED` | Gate | `"true"`: recipient heartbeat renews expired Join steps inside the owner window |
| `GATE_PHYSICAL_MIRROR_ENABLED` | Gate | `"true"`: Join needs no logical ingress; updates come from the mirror follower |
| `JOIN_MIRROR` (service binding) | Security key-envelope Worker | → Authority `JoinMirrorAuthority` (`sharedKeyMirror`) |
| `PHYSICAL_DELTA_MIRROR_ENABLED` | Authority | `"true"`: approved shared-key mirrors may read the source physical-delta chain |
| `WORKSPACE_KEY_RELEASE_ENABLED`, `WORKSPACE_KEY_EPOCH` | Security | Release the shared workspace key to approved devices; epoch of the current key |
| `REBASELINE_TARGET_SCHEMA_SHA256` | Security | Manual mode only: pinned target schema |

Node side: `/etc/wick/control-plane/rebaseline-source-anchor.json` (`autoRebaseline: true` for automatic mode); for same-node validation its own trust file `~/.config/wick-control-plane/validation-trust.json` (override: `WICK_VALIDATION_TRUST_FILE`, clean absolute path, must differ from the Join trust path) with `sameNodeValidationOnly: true`. The Join trust (`WICK_REPLICA_TRUST_FILE` or `replica-trust.json`) stays reserved for the Join-source / recipient role and is never read for same-node validation while the validation file exists.

### Automatic rebaseline + same-node validation: operator steps (source node, root)

Prerequisites: the physical source is provisioned and `/etc/wick/control-plane/rebaseline-source-anchor.json`
exists (root 0600, canonical JSON). Every command refuses with a reason code (`rebaseline_anchor_missing`,
`validation_setup_trust_conflict`, …) and accepts `-dry-run` (except the read-only status).

1. `control_plane rebaseline-auto enable` — sets `autoRebaseline: true` in the anchor, keeping every other field,
   the canonical encoding, mode 0600 and owner. Prints `autoRebaseline=true written to <anchor>…` (or
   `autoRebaseline already true …; nothing written`). `disable` removes the field again. Set
   `REBASELINE_AUTO_APPROVE=true` on the Security and signer Workers.
2. `control_plane validation-setup -join-pin <join.der> [-receipt-pin <receipt.der>]` — `-join-pin` is the Join
   authority public DER (the file the `logical_join_source_public_pin` setting points to); the receipt pin defaults
   to the source provisioning receipt key. Creates `~/.config/wick-control-plane/same-node-validation/` (0700) with
   `validation-recovery-private.bin` (ML-KEM-768+X25519, root 0600), `join.der`, `receipt.der`, and writes the
   validation trust file (`WICK_VALIDATION_TRUST_FILE` or `~/.config/wick-control-plane/validation-trust.json`, 0600)
   with `sameNodeValidationOnly: true`. The Join trust file (`replica-trust.json`) is neither read nor written, so a
   source that already holds a Join trust for its Join-source role provisions validation next to it. The key is
   refused if it equals the source local or workspace recovery key (the signer rejects that). Refusals:
   `validation_setup_trust_path_conflict` (validation path equals the Join trust path),
   `validation_setup_trust_conflict` (a non-validation or different validation file already at the validation path).
   If `WICK_VALIDATION_TRUST_FILE` is used, set it in the core startup environment too (the plugin inherits it) so
   the validator reads the same file. Reruns reuse the key. The last
   output line is `REBASELINE_SAME_NODE_RECOVERY_PUBLIC=<1622-char base64url>`.
   **Key on disk:** the detached validator opens the staged recipient envelope with this private key
   (`r2JoinRecovery`), so in KMS mode it is the one recovery key on disk. It only decrypts rebaseline validation
   copies, never the workspace key, and stays root 0600 in a 0700 dir.
3. Gate env: `REBASELINE_SAME_NODE_RECOVERY_PUBLIC=<value from step 2>`; `REBASELINE_SAME_NODE_VALIDATION=true`
   (Gate, Authority, Security); `REBASELINE_SOURCE_NODE_ID` = `REBASELINE_VALIDATOR_NODE_ID` = the source node id.
   No Wick Admin step: `join_r2_restore_runtime` is on by default (set it to `false` to turn the R2 restore
   runtime off on a node) and `join_r2_plain_scratch` defaults to `~/.local/state/wick-control-plane/join-scratch`.
   The plugin creates that dir 0700 (owner = plugin user, parents through the same private walk as device state)
   and mounts a private tmpfs on it on first use (`nosuid,nodev,noexec,mode=0700,size=576m`, plus `noswap` when
   swap is active); it never mounts over a non-empty dir. An explicit `join_r2_plain_scratch` overrides and must
   already be a private tmpfs; the plugin never mounts over an explicit path. Both roots get the same checks:
   clean absolute path, no symlink, directory owned by the plugin user, owner-only mode, disjoint from the
   device state dir and the credential dir, then the existing tmpfs/flags/noswap/free-space checks. Refusals
   (all prefixed `join_r2_scratch_`): `not_canonical`, `missing`, `symlink`, `not_directory`, `owner`,
   `not_private`, `overlaps_state`, `overlaps_credential`, `parent_unsafe`, `create_failed`, `statfs_failed`,
   `not_empty`, `swap_unknown`, `mount_failed`, `home_invalid`. Nodes installed before this default keep a
   stored `join_r2_restore_runtime=false` row; tick it once (Wick keeps stored values on upgrade).
4. Restart the plugin. On its service tick the validator, for a staged validation assignment, loads the validation
   trust file when it exists (`same_node_validation_trust_invalid` if it fails the loader or is not
   `sameNodeValidationOnly`; no fallback then) and the Join trust only when it does not exist (recipient validator,
   or a legacy same-node trust written at the Join path). Without an assignment the Join trust drives the normal
   Join flow; a node with only a validation trust reports `Same-node validator idle`.
5. `control_plane rebaseline-status` — prints `anchor: … autoRebaseline=true`, `pending: preparation=… active=…
   attempts=N` (plus one line per `rebaseline-<op>` dir), `same-node validation: ready (trust <validation-trust.json>, …)`
   (or `not configured (no validation trust file at …; run validation-setup)`), `join trust: <path> present (Join role;
   not used for same-node validation)` when a Join trust exists,
   `r2 restore runtime: on by default …`, `r2 scratch: <default path> not created yet | present, tmpfs not
   mounted yet | ready (private tmpfs) | unsafe (<join_r2_scratch_* reason>)` (the CLI cannot read Wick Admin
   config; an explicit value there wins), `physical-chain checkpoint: <time>` and `blocking: none | <codes>` (local codes: `rebaseline_anchor_*`,
   `rebaseline_pending`, `rebaseline_attempt_expired`, `rebaseline_preparation_invalid`,
   `same_node_validation_trust_invalid`, `same_node_validation_key_invalid`; the live stage is on the Gate Devices page).

## Debugging

- **Gate**: Devices page shows per-device status; rebaseline blocked stages and the automatic outcome (`auto` reason codes, labels in `dashboard/src/rebaseline-status.ts`); Join deny reasons (`joinDenyLabels` in `sync/join-policy.ts`); heartbeat `databaseJoin.autoResume`.
- **Node state dir** (`/root/.local/state/wick-control-plane/device`): `rebaseline-*` attempt folders (`rebaseline-expired-recovery.json`, `rebaseline-schema-selection.json`, `rebaseline-proposal-reference.json`), `physical-chain` checkpoint, Join permit dir. The shared workspace key is never on disk (memory only); a legacy `workspace-key.json` is deleted after the next successful KMS fetch.
- Every deny path returns a reason code; unknown codes are shown verbatim in Gate.

## Build and deploy

`./deploy.sh [--dry-run]` deploys KMS, command signer and management (Gate). Production `wick-cp-prod-*` Workers are esbuild bundles of the entrypoints above (ESM, `cloudflare:workers` and `node:*` external); bindings per Worker are listed in `tools/logical-no-new-worker-plan.ts`. Node plugin: `wick plugin build --kind service control_plane`.

One path for plugin + Workers: `scripts/deploy-from-source.sh --with-service control_plane [--dry-run]` builds/installs
the plugin, then runs this plugin's `deploy-hook.sh` → `tools/worker-deploy.ts`. It bundles each Worker declared in
`deploy.workers.json` (copy `deploy.workers.example.json`; names → entrypoints, plus plain-text settings per Worker),
uploads only bundles whose sha256 differs from the last successful upload (state:
`$XDG_STATE_HOME/wick-control-plane/worker-deploy.json`, `--force` re-uploads all) as a content-only upload (bindings,
secrets, DO namespaces unchanged), and patches settings only where the live plain-text value differs (secrets are
inherited, never resent). Credentials only from `CLOUDFLARE_API_TOKEN` + `CLOUDFLARE_ACCOUNT_ID`; absent → skipped
with a message. `--dry-run` builds and prints the plan without network.
