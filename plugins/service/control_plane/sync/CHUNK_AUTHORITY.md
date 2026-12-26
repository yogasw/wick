# Private bounded-chunk authority candidate

The #1522 one-MiB bounded chunk transport has a dedicated 512 MiB aggregate
ceiling (at most 512 entries, canonical manifest at most 40 KiB). The existing
legacy monolithic 192 MiB ceiling is unchanged. Each stage, promotion and
read-back invocation remains strictly bounded to a single 1 MiB object.
It is independent of the old v3
single-object receipt. This implementation is a local integration candidate,
not deployed and not a readiness claim. Keep the existing Gate registry,
domains and paired devices unchanged. No real bucket is attached or used.

## Binding graph

- Authority Worker, main module `chunk-progress-entrypoint.ts`: private
  SQLite DO namespace `CHUNK_PROGRESS` class `ChunkProgressRegistry`, new
  migration in an isolated authority Worker only. Stable trusted WORKSPACE_ID.
  Binds `SYNC_NODE_IDENTITY` to the production-default-off proof-only
  `RegistryChunkIdentity` (separate from legacy/staging identity paths),
  configured workspace, live actor and receiver, and
  KEY_ENVELOPE_READINESS -> private KeyEnvelopeReadiness (separate opaque
  encrypted recovery envelope registry; no raw keys or ciphertext capability).
  `CHUNK_STORAGE` to PrivateChunkStorage, `CHUNK_READER` to PrivateChunkReader.
  Bind `CHUNK_RECEIPT_SIGNER` to
  isolated ChunkReceiptSigner. No public fetch.
- Storage Worker, `chunk-storage-entrypoint.ts`: `STAGING` and
  `IMMUTABLE` bind distinct private, approved buckets. Its only authority
  capability is `CHUNK_LEASE_VERIFIER` -> ChunkLeaseVerifier. No signer,
  issuance, policy manager, registry credentials or public route.
- Reader Worker, `chunk-reader-entrypoint.ts`: `IMMUTABLE` only; named
  `PrivateChunkReader` binds `CHUNK_READ_LEASE_VERIFIER` ->
  `ChunkReadLeaseVerifier`. No staging/writer/signer/policy capability.
  One bounded read and independently verified digest before recipient transfer.
- Signer Worker, `chunk-receipt-entrypoint.ts`: separately provisioned
  `CHUNK_RECEIPT_PRIVATE_JWK` secret, dedicated P-256 key unrelated to
  command signing, encryption or other authority keys; bound only to
  progress DO. No public fetch. Native must independently pin trusted public
  key and scope/epoch/generation. No production key or secret is provisioned.
- Management capability: named `ChunkPolicyManager` -> authority. Bind only
  to the separate `ChunkOwnerPolicyManager` named private entrypoint only.
  Its `CHUNK_POLICY_MANAGER` binding is the raw epoch-CAS policy capability.
  Owner manager independently verifies configured Access issuer/audience/owner,
  fresh JWT (age <60s), same-origin proof, explicit enable flag and exact
  proposal; enabling checks both enrolled identities. Existing Gate owner/
  passkey step-up must still be enforced by the private upstream adapter.
  No public route or owner UI path is installed. Dataset/key policy must come
  from reviewed owner configuration, not a browser-supplied claim. Exact
  workspace/dataset/source/recipient/keyId/keyEpoch authorization is
  persisted, default-deny. Epoch never rolls back; policy changes fence
  previously reserved manifests. Real owner policy source remains required.
- Native trusted transport: `ChunkCoordinator` named private binding used
  by `privateChunkHTTP` factory; recipient operations use separate
  `ChunkRecipientCoordinator` binding (third factory argument).
  It is not mounted on any endpoint. A
  reviewed private ingress needs an authenticated path to this factory;
  never mount grant/storage RPC routes on public Gate. No HTTP public default.

Proof scope: compact intent canonical JSON signed by native enrolled device
proof-v1, not the full manifest (existing proof intent cap is 1536 bytes).
Every call consumes fresh authenticated device sequence. Credentials are
ephemeral and never persisted, logged or sent to storage. Manifest canonical
JSON binds complete scope, generation, key epoch, full sizes/digest, ordered
chunk hashes; SHA-256 digest of exact bytes binds all calls. Policy requires
live enrolled sender AND recipient, explicit exact scope, and current policy
epoch. The generation CAS is authority-local, separate from Gate counters.
Before receipt absence lookup/begin, owner-pinned committed snapshot recovery
envelope metadata must resolve for exact scope/key epoch. Begin persists the
exact fingerprint and envelope digest; all operations, lease checks, status,
commit, renewal/read recheck it, deny missing/changed/retired metadata, and
old progress without pin fails closed. No fallback or legacy exception.
Only one current manifest reserved per scope/epoch; no commit with missing or
mixed chunks. Private short leases are phase- and entry-bound and checked at
each existing bounded storage adapter authorization hook. A policy or device
revocation prevents future checks; an R2 action already past authorization
cannot be recalled. Progress commits recheck fence and live identity after
storage evidence. Leases expire, bounded active count, pruned on new work.

## HTTP and receipt

Fixed private HTTPS endpoint factory. POST receipt/begin with exact manifest
JSON body; POST status/promote/verify/commit with no body; PUT stage with
exact <=1MiB bytes. Headers Wick-Chunk-Intent and Wick-Chunk-Credential are
canonical base64url, intent exact action+workspace+actor_node+digest (+index+chunk digest for
indexed calls), credential {nodeId,token,sequence,proof}. Every handler call
uses private enrolled proof verifier. HTTP errors never produce an absence
marker; receipt 404 with Wick-Chunk-Status: absent only on policy-authorized
durable authoritative absence. Status phase rank 0-3 permits skipping
completed steps on exact retry. Stage/promote/verify return only 204; only
fully verified committed state returns a receipt.

Receipt claims array:
`["wick-chunk-receipt-v1",manifestSHA256,workspace,dataset,sender,receiver,snapshotId,keyId,keyEpoch,generation,expectedGeneration,plainBytes,cipherBytes,cipherSHA256,issuedAtUnix,expiresAtUnix]`.
Sign P-256 SHA256 over UTF8 domain `wick/snapshot-chunk-receipt/v1\0` plus
JSON.stringify(claims); response {claims,signature} where signature is standard
base64 ASN1 DER. Durable signed receipt is idempotent, expiry <=900s. Recipient-only renewal:
POST `/renew_receipt` exact canonical manifest body; compact intent action
`renew_receipt`, actor_node=receiver. Requires existing current committed
head, exact scope/epoch/digest and every verified index, live source and
recipient, fresh enrolled receiver proof. Unexpired current receipt returned
unchanged. Expired receipt signs same 14 immutable claims plus new issue/
expiry only and CAS stores it; no manifest/head mutation, provider write, or
fallback to source upload. Older generation and revoked policy fail closed.
Clock rollback before original issuance fails closed.

POST `/read_chunk` no body; recipient proof binds exact index and chunk
digest of the current committed manifest, current unexpired receipt, same
policy and enrolled identities. Short read lease checked before and after
immutable byte verification. 200 application/octet-stream + exact Content-
Length, no-store; errors deny, no absence marker. Read-only named RPC returns
at most one MiB of the exact object. Node cannot select arbitrary paths.
Recipient independently verifies full receipt and reassembled digest.


**Receipt attests exact authenticated source manifest plus independent actual
readback verification of EVERY indexed ciphertext chunk.** It does not claim
independent whole-concatenation SHA256, which is source-supplied in the signed
manifest. Recipient must reconstruct exact ordered ciphertext in detached
restore, independently hash all bytes and compare full ciphertext digest,
authenticate/decrypt native envelope, validate DB integrity/schema and only
then advance local checkpoint. A mismatching complete hash fails restore.
Do not fabricate a v3 single-object storage reference from this receipt.

Remaining blockers: reviewed Gate owner/passkey policy adapter, private ingress,
real provider-backed one-MiB authenticated trial with actual resource
metrics, isolated detached restore, whole-length/digest reconstruction,
production signing key custody/pinning, transfer quota and
orphan retention, revocation fan-out/in-flight analysis and actual native
scheduler/incremental dataset writer/replay. No production deployment or
real data is authorized by these local checks.

## Local checks

- Node tests `node --test sync/bounded-chunk.test.ts sync/chunk-progress.test.ts`:
  bounded synthetic 400 MiB independent chunk operations (one mock staged and
  one mock immutable chunk retained at a time) plus real SQLite
  policy and progress, wrong proof and storage evidence rejection, recipient
  renewal and detached read capability, expiry, rollback and revoke tests, concurrent
  manifest reservation, phase order, P-256 ASN1 signature independent Node
  verification, durable retry, revoke/reenable fencing.
- `WORKERD_BIN=... node sync/chunk-progress-smoke.ts`: actual local named
  RPC, SQLite DO and reentrant storage-to-authority check, private HTTP,
  wrong proof rejection, per-index sequence and durable receipt, with
  synthetic identity and storage mock and fresh synthetic signer key.
- Owner policy seam test `node --test sync/chunk-owner-policy.test.ts`
  verifies synthetic signed RSA Access JWT, incorrect owner/origin/stale proof,
  disabled manager, revoked node, replayed epoch CAS and exact mutation scope.
- Strict TypeScript check against official Workers declarations
  @cloudflare/workers-types 5.20261217.1 (test dependency not committed).
- Native cross-language HTTP tests are separate (coordinate native agent).
