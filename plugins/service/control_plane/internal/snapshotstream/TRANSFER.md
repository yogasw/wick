# Isolated v2 streaming object contract

`StageObject` gives an already-authorized staging backend the v2 stream
scope and maximum ciphertext bytes. It seals directly into the sink and
commits an immutable ciphertext object only once stream finalization
succeeds. A successful staging commit does not publish a snapshot head.
`RetrieveObject` accepts the manifest already authenticated by an external
policy layer, checks the expected scope, and checks the ciphertext object
digest and exact size as well as stream authentication. Output is an
isolated temporary SQLite image; further structure validation is required.

The caller must independently sign the immutable manifest with replay
generation, enforce permissions at storage and publication, and publish
through a monotonic CAS. The transport owns socket deadlines, multipart
retries, abort, and crash/orphan cleanup. An ambiguous commit must be
reconciled without overwriting the staged object. Resume is not implemented.
The signed manifest and its digest should not be built from mutable R2
metadata. Never publish a partial object.

The local file fixture tests a stream larger than 33 MiB, scope binding,
integrity, interrupted uploads, and cleanup. No live R2 integration or
multipart upload is provided. The older 33 MiB adapter remains unchanged.

High-level retrieval requires a verified Linux tmpfs staging directory.
Host provisioning must also protect swap and recover stale files after a crash.
Platform support is fail-closed until a trusted memory-backed implementation exists.

`StreamGrant` explicitly authenticates the v2 suite, SHA-256 ciphertext digest,
exact byte lengths, recipient, replay generation, and key epoch. Its current
signature domain intentionally rejects unsigned format metadata and prior lab
grant signatures. `PublicationIndex` verifies the actual immutable bytes
and rechecks policy/expiry before publishing only the receiver-specific SQLite
checkpoint. The first generation is one; exact retry is idempotent, and
gaps, rollback, or epoch downgrade fail closed. Provision this index as
persistent and exclude it from restored data; it is not an authorization
registry. Rollback/loss requires controlled rebootstrap. An external grant
check and SQLite commit cannot make an atomic cross-service authorization;
a local published checkpoint is not authorization to activate a restore.

The 134 MiB synthetic test exercises the same ciphertext in a file-backed
object fixture. It does not deploy multipart R2, enforce a real remote quota,
or validate Cloudflare Access. Preserve the separate bounded adapter limit.

## Replayable private upload seam

A private multipart adapter needs its exact ciphertext digest and length
before reading any bytes. `PrepareBaseline` seals a known-size consistent
plaintext stream to an atomic, ciphertext-only spool in a service-provisioned
0700 directory. `SendBaseline` reopens those same bytes, checks integrity
before invoking its typed private transport, and accepts only an exact
authority-signed immutable grant with fresh policy checks before and after
transfer. A lost response, wrong receipt, or revocation does not move a
checkpoint. A repeated send reuses the same ciphertext and canonical object
identity. The functions never overwrite a spool or dispose of it after success;
consume the acknowledged grant in the durable runtime before local cleanup.

This is a source-side integration seam, not a registry client, automatic
retry scheduler, or R2 endpoint. The eventual transport must authenticate
the enrolled node, apply current scope and stable immutable identity, reconcile
an ambiguous provider result idempotently, and return a signed grant only after
verified promotion. The runtime must take an authorized consistent SQLite
image, store the trusted intent/security state, enforce spool quota and reclaim
abandoned temporary files. No deployment, live data, secret, or provider
operation is involved in these fixtures.

## Private HTTPS receipt and upload contract

`NewHTTPBaselineTransport` is a source-side client for a configured, private
authority, not a public route or a bucket URL. The enrollment adapter supplies
fresh authenticated proof for the exact method, URL, and base64url-encoded
metadata in each request. The authority must verify the complete scope,
source/receiver, ciphertext length/digest, generation, key epoch, and live
authorization before it serves either endpoint:

- `POST <endpoint>/receipt` returns a signed immutable receipt, or
  authenticated HTTP 404 with `Wick-Baseline-Status: absent` if that exact identity has no verified publication.
  It does not receive the body. All other failures, and any wrong or expired
  receipt, stop without uploading.
- `PUT <endpoint>/ciphertext` streams the exact spool with Content-Length
  and the same metadata, using a new proof. The authority must stage,
  promote, verify durable immutable bytes, and sign the matching immutable
  grant before returning status 200. A mere staging result is not a receipt.

Both responses carrying receipts use JSON `{"grant":...,"signature":"..."}`
(base64-encoded signature). A later authorized lookup can return the verified
receipt after a lost PUT response without reading or submitting the spool body.
No redirects are followed, and environment proxies are disabled unless the
operator supplies an explicitly configured trusted HTTP transport. Request
errors omit proof values and untrusted response bodies. Request deadlines and
receipt size are bounded.
The source uses the standard Go TLS stack and the existing grant verification.
Tests exercise a TLS fixture, not the real Worker, registry, or R2 authority.
