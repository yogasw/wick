# Isolated provider-backed native E2E rehearsal (prepared plan, not deployed)

The existing local Workerd fixture `worker/smoke/chunk-machine-ingress.ts`
uses real enrolled Registry proof-v1, SQLite key envelope and progress DOs,
separate receipt signer, native machine envelope HTTP, and chunk authority.
Only storage is a synthetic mock. The earlier real one-chunk R2 trial proves
provider stage/promote/readback/retry, not the complete enrolled native
backup/restore. Do not declare live backup ready from either alone.

## Isolation and approval

Use a dedicated temporary E2E worker group and separately named test
workspace `wick-e2e-<fresh-uuid>` (within enrolled workspace ID constraints).
Do not bind or alter the production Gate Registry, paired Kilo device,
production authority DO, production signer, production keys or `wick-agent`.
Use only separately approved existing private **synthetic staging** and
immutable test R2 buckets, with test-only key prefix determined by the fresh
workspace. Verify public bucket URLs/custom domains are disabled and
the two buckets are actually distinct. Do not reuse any previous test object
as input. Do not provision, deploy, attach or change a route without owner
approval for this exact isolated run.

All private service workers retain workers_dev=false, preview_urls=false,
no routes/custom domains. Only a reviewed dedicated temporary machine HTTPS
origin may admit the exact native proof routes, with provider edge WAF,
CF-Connecting-IP, no browser/CORS and the existing reviewed rate limiter.
Owner setup stays behind independently verified owner/passkey and Access,
not machine routes. No public fixture setup, raw grants, storage, signer,
envelope-policy or admin debug endpoints. The local fixture /fixture/* routes
are **never deployed**. A temporary setup service, if needed, must be named
private RPC only, callable by an explicitly approved private test harness,
default-off, pinned to the specific fresh test workspace and exact reviewed
synthetic policy; remove its capability at rollback. Prefer actual owner
policy manager path instead of bypassing it.

## Generic private fixture binding graph

Use reviewed modules and binding details in CHUNK_DEPLOYMENT_PLAN.md and
KEY_ENVELOPE_REGISTRY.md. Replace placeholders only after approval.

| Component | Required capability / fixture state |
| --- | --- |
| Dedicated test Gate | New isolated SQLite Registry with synthetic owner/one enrolled synthetic device; proof-only RegistryChunkIdentity, existing machine ingress+rate limiter, chunk coordinator/recipient and envelope publisher/recipient service bindings. No R2, signer or raw policy RPC binding. |
| Test envelope authority | key-envelope-entrypoint.ts, new SQLite KeyEnvelopeRegistry, WORKSPACE_ID exact fresh fixture, KEY_ENVELOPE_ENABLED true only in fixture. SYNC_NODE_IDENTITY -> test Gate/RegistryChunkIdentity. Publisher/recipient/readiness separate capabilities. |
| Test envelope owner manager | key-envelope-owner-entrypoint.ts; exact test owner Access configuration, explicit temporary flag, policy manager binding and identity proof liveness. Existing passkey/owner adapter required upstream. |
| Test chunk authority | chunk-progress-entrypoint.ts, new SQLite ChunkProgressRegistry, exact workspace; private identity, separate KEY_ENVELOPE_READINESS -> test envelope authority/KeyEnvelopeReadiness, real test storage+reader, isolated receipt signer. |
| Real test storage | chunk-storage-entrypoint.ts, STAGING and IMMUTABLE exact existing approved test R2 buckets; only ChunkLeaseVerifier private service. |
| Real test reader | chunk-reader-entrypoint.ts, immutable test bucket only, private ChunkReadLeaseVerifier. |
| Test receipt signer | chunk-receipt-entrypoint.ts, new ephemeral synthetic P-256 key as scoped secret; Go fixture pins only its public key. No production signer reused. |
| Test owner policy manager | chunk-owner-policy-entrypoint.ts; owner proof, exact scope, epoch CAS; enable only synthetic scope after review. |

## Native Kilo-only synthetic rehearsal

The person chose Kilo-only first. This means one synthetic enrolled
sender=receiver identity in the **isolated test Gate**, not an existing
real Kilo pairing or database. Native rehearsal can run on Kilo with
disposable test directory and strict memory/disk preflight, but must not
touch live Wick SQLite, daemon config, credentials, data or production
backup state. Generate ephemeral synthetic recovery and device keys in
protected test directory; no real/private Kilo key or credential is copied
into Cloudflare. Keep test recovery private key locally, never in request
or registry. A Kilo-only test is not disaster recovery if its sole recovery
private key is lost; separate offline key custody required before real use.

1. Create a detached synthetic SQLite fixture with known deterministic rows,
   inserts/updates/deletes and small WAL-consistent snapshot (target 1–2 MiB
   encrypted; begin small enough for existing rate limit). Record expected
   row count/values, full digest and test scope. Use native production codec,
   no shell DB upload to R2. Test sender and receiver are the same enrolled
   synthetic identity. Distinct purpose keys for snapshot/delta.
2. Generate native hybrid PQ recovery public/private key pair in test directory,
   independently pin SHA256 of raw public key. Create native encrypted
   snapshot envelope bound to exact test workspace, dataset, sender=receiver,
   keyId/keyEpoch and fingerprint. Envelope must be opaque 1024–16384 bytes.
   Record digest only; owner explicitly approves exact scope, purpose,
   fingerprint and envelope digest. Do not submit raw key or recovery
   material. Activate only test owner policy and test Gate machine flags.
3. Native PUT `/v1/key-envelopes/store_key_envelope` with fresh enrolled
   compact proof and exact opaque bytes. Require 200 committed ACK containing
   exact SHA256. Retry only exact same ciphertext with fresh proof and
   committed `created:false` acknowledgement. If owner approved policy but
   row absent, authenticated recipient POST read returns 404 absence marker;
   this is diagnostic, never permission to regenerate/upload via restore.
   Wrong proof/policy/scope/revoked device denies without absence marker.
4. Before baseline, verify authority cannot return receipt absence when
   committed envelope missing. After committed envelope, native baseline
   manifest pins its exact scope/key epoch, authority pins current envelope
   fingerprint+digest metadata, and each exact chunk stage/promote/verify
   crosses actual R2 test bindings. One MiB max per invocation, 512 MiB
   aggregate limit; no full-object fallback. The gate rate limiter is
   unchanged/shared across chunk and envelope phase; obey 429 Retry-After
   and resume exact durable progress with fresh device proofs. A single 1–2MiB
   test should finish quickly; a 400MiB baseline needs >1200 upload phase
   calls before status/receipt/read, so do not silently increase limit.
5. Validate actual provider conditional create, read-back SHA256 and
   immutable object identity for each exact chunk. Exercise a single
   deliberately lost successful response and fresh retry, mismatch digest
   rejection, wrong proof/replay, and wrong/revoked recipient. Commit only
   after all chunks verified. Native validates isolated signer P-256 receipt,
   exact manifest digest and scope/generation. No partial upload advances
   checkpoint or claims backup success.
6. Recipient reads exact committed opaque key envelope under fresh receiver
   proof, checks fingerprint/digest and native hybrid context, imports into
   isolated codec. Fetch and verify exact indexed chunks, independently
   reconstruct whole ciphertext digest, authenticate/decrypt native
   envelope, detached restore, SQLite integrity/schema check and compare
   expected rows. Verify original synthetic source remains unchanged and
   no live Kilo files changed. Only this detached successful restore is
   E2E success. A provider object/receipt alone is not restore validation.
7. Negative test envelope owner revoke after commit: read/renew receipt deny.
   Test stale epoch/scope/receipt, wrong fingerprint, missing chunk,
   corrupted ciphertext and lost receipt retry without fallback. Snapshot
   and delta purpose separate; delta E2E only after its independent authority,
   native scheduler/replay and key policy are implemented and reviewed.

## Evidence and rollback

Before run, capture exact existing test Worker versions/trigger/route state
and private test bucket metadata; verify no production changes. Record the
fresh workspace, exact test scope/manifest digest, envelope fingerprint and
digest (not bytes/keys), exact created staging/immutable refs, receipt digest,
resource measurements, test failures, reconstruction digest and detached
restore result. Provider Cloudflare Worker CPU/memory/time per stage/read
must be observed. Do not claim Free-plan readiness without those results.

After success/failure, disable temporary test ingress, owner policy and
envelope flags, restore prior test deployment and routes/cron settings,
remove temporary test-only private capabilities. Preserve original live
Gate version and Registry, all existing bucket contents and rollback
versions. Delete only exact synthetic refs whose creation/ownership and
cleanup approval are verified; do not list/delete wildcard or overwrite/reuse
prior data. On uncertain provider response, retain exact refs and marker
for review. Keep bounded audit/receipt evidence. Remove ephemeral synthetic
local data and keys only after independent restore evidence and approval.

This is a preparation plan only. No provider Worker upload, new domain,
bucket attachment, account/key generation, test/real upload or activation
was performed by authoring it.
