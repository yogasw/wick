# Explicit rebaseline (legacy root → one staged successor)

This is a **first lineage transition**, not an automatic periodic replacement.
A physical change budget exhaustion must report layout-review and never fall
back to a full upload. Once a successor is active, subsequent budget exhaustion
remains blocked pending a future explicitly reviewed multi-lineage lifecycle.
Ordinary incremental changes continue within the existing signed bounds.

## Existing three-Worker graph (no new resources)

Keep the existing Gate, private Security and private R2 Storage workers and all
current Durable Object namespaces, domains, bucket contents and keys. A staged
root uses the approved destination/staging buckets, with a distinct immutable
snapshot/key identity. There is no new bucket, public R2 endpoint, new signing
key or extra Durable Object class.

| Existing component | Private capability |
| --- | --- |
| Gate | registry proof-v1 + one owner passkey; exact private device metadata |
| Security | OwnerPolicyStepUpState, existing BaselinePolicySigner, ChunkProgressRegistry, KeyEnvelopeRegistry, JoinAuthorityRegistry, existing WorkspaceRecoveryRewrapper |
| Storage | existing PrivateKeyEnvelopeStorage staged mirror/readback, existing scoped chunk lease/read capability |

Matching code must be deployed to **all three** workers before enabling any
new feature flag. Preserve previous versions and state, but do not roll back
to a build unable to read versioned lineage metadata after a successful CAS.

### Default-off flags and exact bindings

Gate: `GATE_REBASELINE_OWNER_SETUP_ENABLED=false` initially; the exact
independently selected existing `REBASELINE_SOURCE_NODE_ID` and
`REBASELINE_VALIDATOR_NODE_ID` must differ. Keep the existing owner policy and
machine proof-v1 flags/bindings. No public grant or generic storage RPC is added.

Security: `REBASELINE_OWNER_APPROVAL_ENABLED=false` initially; the same exact
source and validator IDs; existing `BASELINE_POLICY_DEVICE_PIN`,
`BASELINE_POLICY_OWNER_FINGERPRINT`, `PHYSICAL_DELTA_POLICY_PUBLIC_JWK` (owner
signer), independently verified public `REBASELINE_ACTIVATION_PUBLIC_JWK`
matching the existing chunk receipt signer, and
`REBASELINE_SOURCE_CUSTODY_PIN` containing only existing, independently
verified public custody identity, local custody reference, core PQ public
fingerprint and public bundle digest. Never accept these pins from the candidate.
Keep existing owner signer and receipt signer secrets private and unchanged.
If schema drift blocks physical capture, optional public
`REBASELINE_TARGET_SCHEMA_SHA256` must be the exact independently measured
new SQLite schema digest (lowercase 64-character SHA-256). Absence retains the
old signed schema; malformed or empty values fail closed. The old source pin
and signed baseline manifest/receipt/policy remain unchanged. The existing
owner passkey signs the exact configured target and old source-pin/policy
commitments, not a caller-chosen digest. The candidate is invalidated if this
configuration changes before approval or activation. The new source package
and independent detached validator must verify this same exact target schema;
only a finalized signed successor grants current Join its target schema.
Historical prior Join permits still identify the old schema.


Security must have the existing `OWNER_POLICY_STEPUP_STATE`,
`CHUNK_PROGRESS`, `KEY_ENVELOPE_REGISTRY`, `JOIN_REGISTRY`,
`JOIN_RECIPIENT_IDENTITY`, proof-v1 `SYNC_NODE_IDENTITY`,
`BASELINE_POLICY_SIGNER`, `WORKSPACE_RECOVERY_REWRAPPER`,
`KEY_ENVELOPE_R2_MIRROR`, `CHUNK_STORAGE`, `CHUNK_READER` and receipt
signer bindings. The validator grant lives in the existing JoinAuthorityRegistry
DO; no additional service/namespace is required. Existing workspace recovery
deposit/release and Join verification must remain configured. Storage's existing
`KEY_ENVELOPE_REPLICA_AUTHORITY` gets only scoped committed checks, never
an owner signing or approval capability.

Native plugin: independently verified protected existing workspace recovery
public bundle (same prior workspace recovery fingerprint); no new workspace
master key, no raw recovery private key uploaded. Follow the checked-in
root-owned rebaseline anchor config and existing protected scratch/local custody
requirements. Source and validator plugin versions must support the matching
fixed machine routes. Absence of the root-owned anchor or verified graph keeps
the automatic source operation disabled. The feature remains focused on the Control Plane plugin.
The sole shared-core compatibility change accepts an exact owner-approved
epoch-2 logical cohort in the existing verifier, with all existing signer,
record, member and identity pins unchanged. Rebuild both core and native
plugin before enabling the successor mapping path on either device.

## One operation flow

1. Existing source physical runtime reports a verified change budget exhaustion.
   With the already configured local opt-ins and independent public pins it
   prepares exact opaque candidate metadata, not database content.
2. Gate shows one source-device action; owner passkey approves that exact old
   root/head, target new distinct baseline+delta data keys, unchanged schema,
   bounds, workspace RKMS, and separately enrolled validator. No source
   self-approval, no second passkey, no re-pair.
3. Source stores three exact encrypted staged envelopes and verifies immutable
   provider mirrors. It independently verifies custody signature/key pin,
   then captures and uploads the new generation-one baseline in its private
   lineage using the existing bounded chunk protocol. Existing old baseline
   and approved old Join stay active.
4. Existing Join authority creates only the exact detached validation grant
   after committed staged receipt and scoped workspace rewrap. It pushes an
   operation/proposal metadata hint into the existing Gate registry, delivered
   via the validator's already authenticated heartbeat. No generic discovery
   list or extra idle remote polling.
5. Validator verifies the permit, reads only the exact staged manifest and
   immutable chunks/envelope, reconstructs on protected scratch, checks SQLite
   integrity/schema/FKs, removes scratch and signs the result. It never
   imports this detached validation into its live database. The source cannot
   sign the validator's result.
6. Source consumes exact durable result, independently signed physical policy,
   freezes prior envelope mutations, then same-authority CAS switches baseline
   and physical head once. New writes remain blocked until exact envelope
   settlement and authority finalization. A lost response resumes the original
   retained signed decision, not a second signing or owner approval.
7. Source receives the exact finalized signed decision and local provisioning,
   verifies both and performs an atomic protected native lineage selector.
   Old root and authorized historical Join read remains available under the
   exact existing permit, revocation checks and no new old-root approval.
8. Independently verify normal incremental generation >1, actual R2 readback
   and detached replay, matching workspace identities, and intended live
   recipient mapping/joins before reporting production sync as complete.

Expiry never authorizes an implicit abort or new root. A frozen operation
without CAS can release only using the authoritative signed no-CAS abort; a
committed activation must recover exact settlement. Source/validator proof,
scope, expiry, revocation, receipt and pin changes fail closed.

## Review and rollout evidence

Run strict TypeScript; all backend and dashboard tests; existing local Workerd
SQLite/R2 and signed detached validator grant fixtures; native protected
SQLite capture/restore, source selector, heartbeat and incremental tests.
Check a real named graph's default-off and missing-binding behavior before
enabling flags. Local synthetic success is not proof of live Kilo or recipient
sync. Deploy disabled first, verify actual Worker versions/bindings and
unchanged old receipt/readiness, provision only independent *public* pins,
then enable exact reviewed graph and local opt-ins. The new candidate has an explicit maximum six-hour operation window (capped by the current signed old physical policy); an existing approval is never extended. A staged original receipt remains immutable: its ordinary 15-minute expiry alone does not revoke the separately approved current validator permit or authority-verified historical root.
Owner must review/passkey the actual new candidate before any new real upload. Preserve rollback
artifacts and prior scope; never delete archived encrypted objects automatically.

### Already-paired recipient with an expired old restore

Only after the new lineage is independently finalized and the previously
approved exact old restore is recorded expired (no completed preview), the
configured existing recipient shows **Review current backup restore** in
Devices. The fresh owner passkey binds the same enrolled proof/recovery keys,
old signed decision, new exact current manifest/receipt/key and policy epochs,
new ticket and four-hour R2 restore scope. It does not pair another device,
replace old signed history, grant live install, merge or approve mapping.

The existing Gate claim pointer changes in one exact local transaction after
the private Join authority has durably signed the new decision and recipient
handoff. An ambiguous response can recover the exact previously signed result
without another passkey; a different current source or recipient fails closed.
The existing authenticated heartbeat carries the exact old/new ticket hint
only to that enrolled recipient. Native fetches the fixed proof-bound
`/v1/database-join/successor` handoff, verifies it under the existing pinned
Join signer, and performs the exact new-ticket recovery possession challenge.
Only after that fresh proof may the private Join authority issue the exact
signed R2 restore permit derived from the retained owner approval. No second
identical restore passkey is requested. Prior expired old-root permits cannot
be renewed through this action, and their old artifacts/markers remain
historical; no live database is overwritten automatically.

### Capacity, retries and quota

Before a fresh capture, verify the signed spool allowance and protected scratch
capacity. The native source reserves the spool allowance plus 64 MiB of local
headroom; the production Kilo rollout separately requires at least 475 MiB
after the maximum staged spool allowance. The old spool is not removed.
The new ciphertext is sealed once to a private temporary inode, then linked
to its durable path; bounded chunk reads reuse that same inode, and the
plaintext image exists only on protected scratch.

Compact chunk proof requests recheck local policy expiry, exact immutable
scope and pins, while Security independently checks each live enrolled proof,
lease and envelope fence. Full owner/custody/mirror evidence is checked at
prepare, capture, publication and receipt boundaries (and exact resumed
operation boundaries), not within each chunk batch. There is no extra idle
poll; existing retry backoff and shared quota breaker remain authoritative.
A synthetic 154-chunk native test includes a denied attempt, lost range and
commit acknowledgments and durable receipt retries; no redundant full setup
check occurs inside a compact chunk batch.

An expired owner operation cannot silently renew or retarget. Retain staged
bytes and prior lineage; only the independent exact no-CAS abort may release
an outstanding freeze. Renewal of an expired rebaseline approval and a later
second lineage rotation are not implemented in this first transition.

### Successor Join: fresh logical mapping without re-pairing

After the existing enrolled recipient completes the exact successor R2 restore
preview, the private Join authority verifies the durable preview signature,
current source receipt/custody, recipient possession and both identities. Only
this exact successor pair can enter logical mapping epoch 2.

After the exact signed successor preview, the native runtime prepares a
distinct protected sibling replica-trust manifest and permit directory on each
device. The recipient uses `join-successor-<newTicketHash>/replica-trust.json`;
the source uses `source-join-successor-<newTicketHash>/replica-trust.json`, under
each device's existing protected recovery configuration parent. The existing
core proposal flow generates a fresh mapping grant key in each child; the
owner, receipt, remote-apply and enrolled recovery identities are independently
pinned and unchanged. The old manifest and automatic draft/proposal files
remain untouched.

Select the exact verified child using the existing
`WICK_REPLICA_TRUST_FILE` in the core startup environment (inherited by its
plugin), then perform a separate controlled configuration/reload. The core
trust path is fixed on startup, not an agent-controlled live selector. Old
epoch-1 mapping is fenced after the successor transition; neither the preview
nor this mapping setup imports data or changes the live database.

On the first valid epoch-2 catalog, the existing Mapping registry atomically
archives matching epoch-1 catalogs and unapproved candidates, preserves their
opaque commitments and fences both nodes to the exact new pair digest. An
existing approved old mapping, conflicting catalog, missing old candidate
scope, or revoked identity blocks automatic transition. Do not reset the old
registry or approve a stale candidate to recover from this condition.
Both new catalogs, separate fresh grant keys and the existing exact reviewed
mapping approvals remain necessary before any logical apply. The old pair
cannot obtain a new mapping approval, read or apply permit. Rollback of a
local selector does not undo the authoritative pair fence; keep the old files
for recovery evidence, not to resume old writes.
