# Wick Control Plane production graph readiness (operator plan, not deployed)

## Decision and evidence

- First actual provider native synthetic Kilo-only E2E passed: three chunk
  stage/promote/readback, exact retry, signed receipt, detached restore.
  Temporary review graph rolled back. This is **synthetic provider evidence
  only**, not a real Wick database backup or proof of production readiness.
- Selected production destinations: private `wick-agent` immutable backup
  ciphertext; private `wick-agent-temporary` temporary upload attempts.
  These are target names, **not an instruction to create or attach them**.
  Before any approval execution, verify actual account/bucket identity,
  public access and custom domains disabled, distinct bindings, retention,
  approved capacity and existing contents. Do not attach real buckets now.
  Do not use or migrate old synthetic staging objects as production data.
- Keep existing Gate Registry, paired Kilo identity, domains, Access/passkey
  owner wrapper, enrollment key and monotonic counters, command signer/KMS
  services, revocation history and rollback versions. New production authority
  and envelope DOs are separate from every `wick-cp-e2e-*` namespace and
  no fixture bootstrap module, env or policy marker is present.

## Recommended deployment composition

Three main/control/security roles already exist: Gate, command signer and
KMS. The existing separate read-only storage metadata Worker is a fourth
support role, not a fourth control plane. Preserve their current versions,
bindings and rollback points. The proposed backup graph adds eight private
subroles below; counted with Gate + metadata that is ten storage-graph
Workers (two existing + eight additional), or twelve total including the
two existing command/KMS roles. These are privilege boundaries, not eight
additional public dashboards. The owner manager roles may only be consolidated
after separate review; keep them distinct for the first rollout. Gate only receives
named RPC capabilities listed below, not general service access, raw grants,
R2 credentials, bucket contents or signing keys.

All private Workers: workers_dev=false, preview_urls=false, no custom domain,
public fetch or HTTP routes. Only existing Gate serves approved owner/machine
origins. Names below are proposed generic production identifiers, not actual
inventory or instructions to provision.

| Role | Main / capability | Exact outbound bindings |
| --- | --- | --- |
| Existing Gate | owner Access/passkey wrapper + withMachineIngress, re-export original Registry and RegistryChunkIdentity | Existing REGISTRY, GATE_MACHINE_RATE_LIMITER, existing COMMAND_SIGNER and KMS_REVOKER; SNAPSHOT_REVOKER only if independently configured; CHUNK_COORDINATOR -> authority/ChunkCoordinator; CHUNK_RECIPIENT_COORDINATOR -> authority/ChunkRecipientCoordinator; KEY_ENVELOPE_PUBLISHER -> envelope/KeyEnvelopePublisher; KEY_ENVELOPE_RECIPIENT -> envelope/KeyEnvelopeRecipient; OWNER_POLICY_STEPUP -> owner-stepup/OwnerPolicyStepUp; BASELINE_POLICY_DELIVERY -> owner-stepup/BaselinePolicyDelivery; SYNC_AUTHORITY_STATUS -> authority/ChunkAuthorityStatus; STORAGE_METADATA -> existing wick-controlplane-storage-metadata/StorageMetadata |
| `wick-cp-prod-authority` | sync/chunk-progress-entrypoint.ts; ChunkProgressRegistry, ChunkCoordinator, ChunkRecipientCoordinator, ChunkPolicyManager, ChunkLeaseVerifier, ChunkReadLeaseVerifier, ChunkAuthorityStatus | CHUNK_PROGRESS -> new separate SQLite DO class ChunkProgressRegistry; SYNC_NODE_IDENTITY -> existing Gate/RegistryChunkIdentity; KEY_ENVELOPE_READINESS -> envelope/KeyEnvelopeReadiness; CHUNK_STORAGE -> storage/PrivateChunkStorage; CHUNK_READER -> reader/PrivateChunkReader; CHUNK_RECEIPT_SIGNER -> signer/ChunkReceiptSigner |
| Existing wick-controlplane-storage-metadata | Existing reviewed StorageMetadata read-only aggregate named capability | Existing approved METADATA_BUCKET / TEMPORARY_METADATA_BUCKET read-only metadata bindings to wick-agent / wick-agent-temporary; preserve existing version and bindings. No ciphertext transfer API. |
| `wick-cp-prod-storage` | sync/chunk-storage-entrypoint.ts; PrivateChunkStorage only | STAGING -> approved wick-agent-temporary; IMMUTABLE -> approved wick-agent; CHUNK_LEASE_VERIFIER -> authority/ChunkLeaseVerifier |
| `wick-cp-prod-reader` | sync/chunk-reader-entrypoint.ts; PrivateChunkReader | IMMUTABLE -> same approved wick-agent, CHUNK_READ_LEASE_VERIFIER -> authority/ChunkReadLeaseVerifier only |
| `wick-cp-prod-signer` | sync/chunk-receipt-entrypoint.ts; ChunkReceiptSigner | Dedicated managed P-256 CHUNK_RECEIPT_PRIVATE_JWK secret; no storage, registry, owner policy or public route |
| `wick-cp-prod-key-envelope` | sync/key-envelope-entrypoint.ts; KeyEnvelopeRegistry, KeyEnvelopePolicyManager, KeyEnvelopePublisher, KeyEnvelopeRecipient, KeyEnvelopeReadiness | KEY_ENVELOPE_REGISTRY -> new separate SQLite DO class KeyEnvelopeRegistry; SYNC_NODE_IDENTITY -> existing Gate/RegistryChunkIdentity |
| `wick-cp-prod-chunk-owner` | sync/chunk-owner-policy-entrypoint.ts; ChunkOwnerPolicyManager | CHUNK_POLICY_MANAGER -> authority/ChunkPolicyManager; SYNC_NODE_IDENTITY -> Gate/RegistryChunkIdentity; trusted Access issuer/audience/owner/origin |
| `wick-cp-prod-envelope-owner` | sync/key-envelope-owner-entrypoint.ts; KeyEnvelopeOwnerPolicy | KEY_ENVELOPE_POLICY_MANAGER -> envelope/KeyEnvelopePolicyManager; SYNC_NODE_IDENTITY -> Gate/RegistryChunkIdentity; trusted Access issuer/audience/owner/origin |
| `wick-cp-prod-owner-stepup` | dedicated reviewed OwnerPolicyStepUp named private entrypoint | OWNER_POLICY_STEPUP_STATE -> new isolated SQLite step-up challenge DO; SYNC_NODE_IDENTITY -> Gate/RegistryChunkIdentity (for device-authenticated signed policy delivery only); CHUNK_OWNER_POLICY -> chunk-owner/ChunkOwnerPolicyManager; KEY_ENVELOPE_OWNER_POLICY -> envelope-owner/KeyEnvelopeOwnerPolicy; independently pinned existing owner WebAuthn ES256 credential metadata or private LegacyGatePasskeyPolicyVerifier using original GatePasskeys DO |

No legacy bounded `SNAPSHOT_BUCKET` path is needed for this chunk protocol.
No production R2 binding goes to Gate or native node. Preserve existing private read-only metadata Worker, currently linked to
selected two buckets per operator readback, without altering its version or
bindings. Bucket identity remains independent of sync write authorization.
Verify metadata name labels match actual R2 bindings before cutover. Do not
re-export metadata on the new writer role or expose writer through metadata.
Metadata returns bounded aggregate
sizes/counts/timestamp, no object key or contents; incomplete (>page limit)
observations are not exact totals.

## Default-off graph identity and storage status

Create one fresh operator-generated 32-byte lowercase hexadecimal production
graph ID. It is metadata, not a credential, but native independently signed
runtime policy pins the exact value. Never copy test graph ID or set a test
Worker's status mode to production. Both Gate and production authority use
SYNC_AUTHORITY_STATUS_MODE=production and matching SYNC_AUTHORITY_GRAPH_ID
only after the approved binding graph is deployed and verified. Keep these
unset/off on synthetic Workers. Gate owner storage/status reports:
not_linked (no named status binding), not_verified (mode/id mismatch or
error), linked (matching production graph and capabilities but no current
verified head), verified (current production graph committed baseline,
live policy/envelope). Gate status does not prove detached production restore,
native scheduling or incremental delivery. Test provider receipts must never
be imported into production graph.

Initial staged configuration:
- Existing GATE_MACHINE_INGRESS_ENABLED and owner access wrapper unchanged.
- GATE_CHUNK_INGRESS_ENABLED=false, GATE_KEY_ENVELOPE_INGRESS_ENABLED=false,
  ENROLLED_SYNC_CHUNK_IDENTITY=false, GATE_DELTA_SYNC_REQUESTS=false.
  Keep ENROLLED_SYNC_STAGING off; NODE_REQUEST_AUTH=proof-v1.
- KEY_ENVELOPE_ENABLED=false; CHUNK_OWNER_POLICY_ENABLED=false;
  KEY_ENVELOPE_OWNER_POLICY_ENABLED=false; OWNER_POLICY_STEPUP_ENABLED=false;
  GATE_OWNER_POLICY_STEPUP_ENABLED=false.
- No production owner policy scope, receipt signing key or key envelope
  exists just because Workers/buckets are present. Graph identity and
  binding names alone do not establish authorization or readiness.
- Workers Free existing machine rate-limit budget remains unchanged.
  Current Gate shared machine chunk/envelope limiter is 30 requests/minute.
  A roughly 173 MiB Kilo baseline needs ~173 chunks, approximately 700
  upload/status/phase calls plus independent checks, receipts and recipient
  reads. At a conservative 4-second minimum per request and currentness
  checks, a one-time baseline/restore can exceed 90 minutes; exact encrypted size and actual latency
  need independent measurement. Do not weaken the existing limiter or
  silently upgrade plan. Use a maintenance window and durable exact resume.
  Honor 429 + Retry-After 60 and fresh sequence; never silently raise plan/limiter or
  fall back to monolithic full transfer. 512 MiB hard chunk aggregate,
  40 KiB manifest, one MiB per provider invocation; 192 MiB legacy unchanged.

## Owner policy and key custody

Production does NOT use the isolated constructor bootstrap or raw manager
RPC from the Gate. Independently reviewed owner adapter:
POST exact owner-origin /v1/owner/policy/challenge and /commit only through
existing Access + same-origin owner allowlist; fresh Access JWT, independently
pinned already-enrolled ES256 RP credential or the independently verified legacy private service preserving original GatePasskeys credential and counter. Challenge signed over exact
kind (chunk or envelope), proposal, origin, owner and times; WebAuthn
authenticator/user verification and signature verified, durable one-use
challenge consumed before manager RPC. No browser assertion/header is
trusted as “passkey=true”; no registration fallback or public internal RPC.
Only OWNER_POLICY_STEPUP named binding on Gate, never raw ChunkPolicyManager
or KeyEnvelopePolicyManager. Candidate for this adapter is separate and still
requires actual Gate wrapper integration and verified existing passkey pin.
Do not invent a credential, re-enroll, or silently fall back to Access alone.

Owner explicitly chooses Kilo sender=receiver, dataset all, keyId/epoch,
independently authenticated recovery public fingerprint, exact local
ciphertext envelope SHA256. The native device prepares opaque hybrid key
envelope locally, retains exact ciphertext before approval, no raw key.
Authorize exact envelope policy (purpose snapshot) and exact chunk policy via
private owner manager CAS expected revision/epoch. First expected 0;
subsequent edits must use current expected revision. Partial setup defaults
deny because both active chunk scope and committed authenticated envelope
are required before receipt authoritative absence or capture. Delta purpose
uses separate opaque key/envelope and independent delta transport/authority.
Owner revocation of local node denies both proof and subsequent liveness
checks even if remote policy cleanup pending.

Receipt signer is newly dedicated P-256 key, separate from existing command
signer, KMS, recovery key and native local signed-policy authority. Private key
managed as secret only on signer Worker; pin trusted public SHA256 in local
signed runtime policy. Hybrid recovery private key kept separately protected
from Kilo source; native owner public recovery fingerprint exact and committed
opaque envelope digest pinned. Kilo-only recovery works while private key
survives but is not disaster recovery if Kilo and its only local recovery
key are both lost. Owner chooses offline recovery custody before live data.

## Revocation / rollback

Existing local Gate revoke stores a tombstone and propagates to configured
revocation targets. KMS_REVOKER and COMMAND_SIGNER are verified linked; do not
assume a SNAPSHOT_REVOKER is configured without deployment readback. Scoped
remote receipts determine the existing targets' propagation status. Chunk/envelope authority is an additional
proof-v1/liveness-enforced plane: every operation, lease callback, receipt,
read and renewal rechecks current live source+recipient and owner policy.
Production owner manager can revoke exact chunk/envelope scopes with expected
epoch/revision CAS. Retired envelope epoch cannot be reenabled with changed
fingerprint/digest. Existing fan-out summary is not evidence that every
in-flight R2 effect was canceled; already crossed authorization cannot be
recalled. Owner policy adapter and operational durable cleanup/retention,
including in-flight/orphan accounting, remain review gates. Never overwrite
or delete immutable ciphertext to revoke key access.

Stop/rollback: set chunk and key envelope ingress flags false; restore exact
prior Gate version/bindings without deleting existing Registry or routes;
disable proof-only production identity and owner policy flags if appropriate.
Keep GATE_DELTA_SYNC_REQUESTS=false. Restore prior private test Worker
versions independently, retain durable policy/receipt records and bucket
contents, no namespace or key deletion as a rollback step. Remove only
exact approved synthetic refs after recorded ownership/cleanup approval,
never production bucket contents.

## Native production policy bridge and remaining blockers

New candidate proof-only machine POST /v1/chunks/verify_policy verifies
exact owner-pinned local signed scope, current production graphId, actor,
generation/current head, key epoch, committed envelope fingerprint/digest
and policy epoch. Compact intent:
action,workspace,actor_node,dataset,sender,receiver,keyId,keyEpoch,generation,
recoveryFingerprint,envelopeSHA256,mode,graphId,policyEpoch in canonical order. Backup
actor=sender, head generation target-1 or target (retry/post), restore
actor=receiver, exact target current committed head. If nonzero head belongs
to foreign/test graph, deny. This check is metadata-only, no key or grant;
native must independently verify exact signed expected rule epoch and local policy and actual source path,
schema, scratch/spool/restore bounds, key/receipt/graph pins, hold source fence,
and recheck current state before and after operations. It does not authenticate
a local DB path or grant permission to read arbitrary data. Each existing
chunk still rechecks authority; no cache, no guessed scope fallback. The
production manifest now includes exact independently signed graphId and
policyEpoch at the end of its canonical field order. The existing proof-bound
manifest digest commits those fields; production begin/receipt/read and stored
rows enforce the exact graph and epoch. Legacy unpinned manifests are rejected
on production graphs. Review and provider-test this new wire before real upload.

Not ready to attach real buckets / enable real DB yet:
1. Provider synthetic E2E passed. Production graph and pins must be separately
   approved; isolated test DOs/keys/graph never reused.
2. Actual owner passkey step-up wrapper integration/pin verified; owner-approved
   policy manager scopes and committed actual recovery envelope not yet
   provisioned. No raw manager bypass or synthetic bootstrap in production.
3. Native signed runtime policy production factory (PolicyAuthority,
   VerifyCurrent, WithSourceFence, ResolveCodec, ReceiptAuthority, fixed
   PrivateHTTPClient) needs verified trusted config, recovery custody, pinned
   graph and exact envelope digest. Existing default nil factory fails closed.
4. Native scheduler/actual transactional capture, incremental delta transport,
   durable signed receipts/replay and PostgreSQL coverage separate from
   baseline restore. Never advertise deltaSyncReady or enable delta requests
   until complete. Baseline-only trial first, no silent repeated full dump.
5. Actual production bucket identity/retention/usage and quota accounting,
   cleanup orphan lifecycle and explicit owner authorization. Buckets remain
   private, no account-level credentials in Gate/native.
6. Real Kilo database upload requires approval after graph, policy, actual
   envelope key custody and verified detached restore plan. A synthetic
   provider E2E success is not an authorization to upload real data.


## Retention preflight

Actual lifecycle rule readback on 2026-12-23 for both selected buckets revealed
only the default abort-incomplete-multipart rule (604800 seconds). It does not
expire completed 1 MiB staging PUTs. Before an approved production rollout,
define temporary-only retention covering the maximum permitted exact resume
horizon and safe cleanup of verified post-commit staging refs and abandoned
objects. Never apply temporary expiry to immutable wick-agent backups.
Separately define and test local ciphertext spool cleanup after an independently
verified durable receipt. No existing lifecycle rules or objects were changed.
