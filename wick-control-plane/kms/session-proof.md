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

Run node --test session-proof.test.mjs. With Miniflare 5.20261210.1
installed locally, node session-proof.smoke.mjs exercises SQLite DO
consumption, rejection and racing replay using synthetic inputs only.
