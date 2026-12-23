# Separate opaque hybrid-PQ recovery envelope registry (candidate)

This is a separate, non-deployed private RPC capability. It stores opaque
encrypted key envelopes, not plaintext keys, not recovery private/public
keys, not R2 database ciphertext and not device bearer tokens. It does not
parse encryption or claim to cryptographically authenticate the opaque
envelope's algorithm. The producer must use the native reviewed hybrid-PQ
codec and the recipient must authenticate/decrypt it with the pinned key.

Native key scope:
`ChunkKeyScope{Workspace,Dataset,Sender,Receiver,KeyID,KeyEpoch,RecoveryFingerprint}`.
RecoveryFingerprint is lowercase SHA256 hex of raw
`hpke.MLKEM768X25519()` recipient public key bytes. Snapshot purpose uses
Tink binary EncryptedKeyset with hybrid HPKE ML-KEM768/X25519 HKDF-SHA256
AES256GCM; delta purpose uses an independent 32-byte key in raw hybrid
HPKE ciphertext with a different domain. The registry treats both as
opaque bytes bounded to 1024–16384 bytes. Minimum length protects against
accidentally sending a raw 32-byte key; it is not an encryption proof.
Recipient validates context, format and fingerprint independently.

## Exact policy and proof contract

Owner policy pins exact
`{purpose,workspace,dataset,sender,receiver,keyId,keyEpoch,recoveryFingerprint,envelopeSHA256}`,
where purpose is `snapshot` or `delta`; digests are lowercase 64 hex.
The approved fingerprint is from a trusted independently verified recovery
public key, not a node claim. Producer creates ciphertext locally, gives
authorized owner only its digest and approved scope for explicit binding.
Owner approves exact purpose/key epoch/fingerprint/digest. No wildcard or
automatic trust of the device request. The registry does not hold or
export raw keys.

Canonical enrolled proof intent fields in this exact order:
`{action,workspace,actor_node,purpose,dataset,sender,receiver,keyId,keyEpoch,recoveryFingerprint,envelopeSHA256}`.
Fresh proof-v1 device sequence is consumed by RegistryChunkIdentity.
Action `store_key_envelope` actor=sender, action
`read_key_envelope` actor=receiver. The same enrolled identity may be
both sender and receiver for a deliberately approved single-device scope;
action domains still differ and snapshot/delta purposes are separate.

- `setPolicy(scope,enabled,expectedRevision)` is a private management-only
  CAS, no public route. Owner adapter must independently verify existing
  passkey/Access step-up, and the separate KeyEnvelopeOwnerPolicy named
  service rechecks configured fresh owner Access JWT, exact origin, proof
  currentness, exact scope, device liveness on enabling, and expected
  revision. Explicit flags default off. No raw management capability in Gate.
- Policy epoch cannot roll backwards. Same epoch cannot change fingerprint,
  keyId or opaque digest; a disabled/retired epoch cannot be re-enabled.
  New key epoch requires different opaque digest. Current snapshot and
  delta policy cannot reuse identical envelope digest.
- `publish(scope,opaqueBytes,credential)` verifies source proof, exact owner
  policy, current live identities, actual ciphertext digest and bounds;
  atomic immutable SQLite row. Repeated identical bytes return idempotent
  acknowledgement. No overwrite, raw key or provider upload.
- `read(scope,credential)` verifies recipient proof, current exact policy
  and liveness, canonical byte length/base64 and actual SHA256; rechecks
  authorization after reading. Revocation prevents future release; it
  cannot recall an envelope already delivered.
- `committed(scope)` and `resolveCommitted({purpose,workspace,dataset,sender,
  receiver,keyId,keyEpoch})` are private **metadata-only** readiness
  capabilities for trusted sync authority. They return no ciphertext.
  Resolve returns exact pinned scope/fingerprint/digest only after durable
  committed envelope and SHA256 verification/current liveness, or null
  for missing exact envelope under approved policy. Disabled/missing/
  revoked/changed scope denies. They are not device authentication.

## Binding graph (generic, not provisioned)

Private envelope Worker main `key-envelope-entrypoint.ts` exports
KeyEnvelopeRegistry, KeyEnvelopePolicyManager, KeyEnvelopePublisher,
KeyEnvelopeRecipient and KeyEnvelopeReadiness. New isolated SQLite
DO namespace KEY_ENVELOPE_REGISTRY (class KeyEnvelopeRegistry);
SYNC_NODE_IDENTITY -> existing Gate/RegistryChunkIdentity proof-only
named service. Stable WORKSPACE_ID, KEY_ENVELOPE_ENABLED defaults off.
No routes, custom domains, workers.dev or preview URLs.

KeyEnvelopeOwnerPolicy Worker main `key-envelope-owner-entrypoint.ts`
binds KEY_ENVELOPE_POLICY_MANAGER -> envelope/KeyEnvelopePolicyManager,
SYNC_NODE_IDENTITY -> Gate/RegistryChunkIdentity, fixed owner Access
configuration and KEY_ENVELOPE_OWNER_POLICY_ENABLED default off. Only
reviewed owner/passkey adapter can bind this named service.

Trusted private native producer transport binds KeyEnvelopePublisher;
trusted private recipient transport binds KeyEnvelopeRecipient;
trusted snapshot and delta authorities bind only KeyEnvelopeReadiness.
Do not expose raw grant/envelope/storage RPC methods as public HTTP.

Reviewed native machine adapter `privateKeyEnvelopeHTTP` accepts only
dedicated machine origin `/v1/key-envelopes/store_key_envelope` PUT and
`/v1/key-envelopes/read_key_envelope` POST with no body. Independent
`GATE_KEY_ENVELOPE_INGRESS_ENABLED=true` required alongside existing
machine/proof-only flags. Gate holds only publisher and recipient named
bindings; owner-origin routes and raw policy/readiness methods are denied.
Same existing machine rate-limit budget `workspace:chunks:IP` across
chunk and envelope operations; no new limiter or bypass.
Headers `Wick-Key-Intent` and `Wick-Key-Credential` carry canonical
base64url JSON, credential exact {nodeId,token,sequence,proof}.
PUT body exact application/octet-stream + length [1024,16384], ACK
200 JSON {envelopeSHA256,stored:true,created:boolean}; recipient read
200 binary exact Content-Length and hash. 404 with Wick-Key-Status: absent
only after authenticated recipient, exact active approved policy, current
live identities and durable absence; other errors omit marker. No automatic
regenerate/upload on absence. Retry only exact envelope bytes with fresh proof.
See CHUNK_PROVIDER_E2E_STAGING.md for isolated native provider trial plan.

## Required integration before real backup readiness

Native provision flow must pin authenticated recipient recovery public key,
produce the proper hybrid envelope locally, obtain exact owner policy approval
and verify durable publish acknowledgement. Chunk authority now requires private KEY_ENVELOPE_READINESS binding.
It calls resolveCommitted for exact snapshot purpose/workspace/dataset/source/
receiver/keyId/keyEpoch before accepting a baseline and durably pins returned
fingerprint and envelope digest in its progress row. It rechecks current
metadata before receipt absence lookup, begin retry, status, each storage
operation and lease recheck, commit before/after signing, recipient receipt
renewal/read, and denies missing or changed metadata, retired epoch or old
progress rows without a pin. There is no legacy exception or fallback.
The snapshot receipt wire still binds the exact keyId/epoch and manifest;
the recipient independently pins and verifies the owner-approved recovery
fingerprint/envelope digest and full ciphertext restore. Delta authority
must separately integrate purpose=delta and independent key material.
Do not infer readiness merely from paired device or matching keyId.
No production readiness or live data rollout is claimed.

Kilo-only initial synthetic test may explicitly approve sender=receiver
with a separately generated recovery public key fingerprint and snapshot
envelope. This is a local recovery rehearsal, **not disaster recovery**
if the only recovery private key is lost with Kilo. Protect a separate
offline recovery key/backup before using real data; never expose private
recovery material to Gate/Cloudflare, and do not use the same snapshot
and delta plaintext keys.

## Evidence

Local only: Node actual SQLite envelope registry, synthetic random opaque
bytes and RSA Access owner policy tests; strict official Cloudflare TypeScript
declarations; local Workerd SQLite DO and named RPC smoke, synthetic identity
and opaque bytes. Integrated Workerd machine ingress fixture uses real local
proof-only enrolled Registry, separately committed opaque envelope registry,
progress DO, signed receipt and recipient read with same sender/recipient
identity, matching the planned single-device rehearsal. An additional
unapproved synthetic identity is used only for a negative authorization test.
Missing envelope denies before receipt absence lookup; revoking envelope
policy after commit denies renewal and read. Storage is synthetic mock. No Cloudflare provider, real credentials, recovery key
generation, bucket provisioning, real data upload or production deployment.
