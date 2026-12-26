# KMS session proof (synthetic contract)

The proof is a raw 64-byte IEEE P1363 ECDSA P-256/SHA-256 signature
over UTF-8 JSON array bytes from sessionTranscript. The domain label is
wick/kms/consume-proof/p256/v2. The signed tuple binds workspace, node,
approval ID, scope, management recipient fingerprint, bundle digest,
and the SHA-256 digest of the exact 1216-byte X-Wing public recipient.

Resolve the public JWK from authenticated management enrollment keyed
by workspace and node. Never accept the verification key from the
request. The verifier disallows private material and independently
matches the enrollment fingerprint (SHA-256 of compact JSON
with keys in crv, kty, x, y order) against the approved recipient.
Management stores the RFC 7638 digest as canonical unpadded base64url.
KMS stores lowercase hex. Convert the verified management digest using
managementFingerprintToKMS at enrollment, then use only the resulting
KMS pin for approvals.
Do not enroll the node into KMS using an unrelated fingerprint.

Proof checks must succeed before transactional consumption. A returned
X-Wing public byte array is scoped input for a future reviewed seal
operation, not decrypted key material. Actual HPKE key import and
bundle release are not wired here. Remote runtime remains disabled
without authenticated enrollment lookup, owner MFA and a complete
release path.

Run node --test session-proof.test.ts. With Miniflare 5.20261210.1
installed locally, node session-proof.smoke.ts exercises SQLite DO
consumption, rejection and racing replay using synthetic inputs only.

## Optional trusted-device policy (approval metadata only)

Manual remains the default. Existing node records without explicit owner
`keyPins` are manual-only. For RKMS core/secure-exchange, registration may
also pin `keyPins.{core|secure_exchange}={keyId,keyEpoch}`, where `keyId` is
the exact lowercase SHA-256 of the workspace public key and `keyEpoch` is a
positive epoch. The registered bundle digest remains immutable for that
registration generation. A key or registration change requires a new owner
authorization; no automatic grant applies to DB sync or recovery.

A separate `kms-unlock` kind on the existing owner passkey challenge/commit
flow approves an exact proposal: workspace, node, scope, enrolled recipient
fingerprint, bundle digest, workspace key fingerprint and epoch, current node
generation, mode (`manual` or `auto`), expiry (null for manual), and
`expectedRevision` starting at zero per generation/scope. Both fresh Access
and the existing owner passkey are verified by the original step-up. A
purpose-separated exact digest and a one-use witness (at most 15 seconds)
must then be consumed independently by the original ApprovalState. A caller
cannot set trusted mode via the owner/node generic approval RPC. Reusing the
existing Security worker's `OWNER_POLICY_STEPUP_STATE` and `APPROVAL_STATE`
namespaces needs no extra worker or namespace. `GATE_KMS_UNLOCK_POLICY_ENABLED`
and `KMS_UNLOCK_POLICY_ENABLED` default off.

The auto policy lasts no more than seven days and covers no more than 128
distinct ephemeral HPKE session fingerprints for that revision. A standing
trusted-device grant authorizes an enrolled device to request that exact
unlock repeatedly within these bounds; it is **not a hardware attestation**
that a reboot or upgrade truly occurred. Routine request metadata can be
automatically approved only through the private `NodeApprovalRPC.requestRoutine`
method, requiring a fresh enrolled Registry proof over the canonical
`request_routine_unlock` intent. Ordinary request RPC cannot opt into auto by
specifying a caller-controlled flag. An expired or absent grant leaves a valid
routine request pending for manual approval. A replayed session is rejected.
Before consume, auto decisions must still match grant revision, current key
pin, node generation, and deadline. Turning manual, renewing, revoking or
re-enrolling fences all stale auto decisions. Existing exchange TTL and one-use
consume semantics remain.

This is not RKMS key release. No consumer is exposed by the Worker, no public
native routine ingress exists yet, and capabilities retain
`remote_unlock: false`. Future release must independently and atomically
recheck current enrollment proof, epoch, exact owner-approved standing policy
(or approved one-use owner session), and consume the precise session-bound
exchange through the reviewed proof authority before rewrapping key material.
No general claim of restart/update readiness or auto-unlock is warranted from
an approved request row.
