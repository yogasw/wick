# Private staging publication

Bind the SQLite Durable Object class StagingManifestRegistry as
STAGING_MANIFESTS only in the trusted StagingSnapshotCoordinator Worker.
The registry needs the staging WORKSPACE_ID, SYNC_STAGING_ENABLED=true and
the private CiphertextService binding as CIPHERTEXT, shared with the
coordinator. Do not share this Durable Object namespace with any public
worker, browser RPC, or dataset policy service.

putAndPublish requires the same Access identity, exact allowlist intent, and
scoped PUT grant as put. The coordinator checks the private PUT response
before calling the registry. The registry does not accept that reply as
evidence. It asks the private storage worker to resolve the live PUT grant,
read the immutable object, verify the full checksum and byte length, and
verify authorization again. The storage scope must match the canonical
coordinator intent; key version is also checked against the verified grant. Then an atomic
SQLite CAS advances the staging pointer by one or acknowledges an exact
retry. No restore grant or decryption key is issued. A failed publication can
leave an unreferenced immutable object.

There is no atomic transaction across storage authorization and manifest
SQLite CAS. Revocation immediately after the final authority lookup can
race staging publication; recheck authorization independently before any
read, key release or restore. Do not use this mode for production.

Run node --test staging-manifest.test.mjs. The test uses real SQLite and a
mock ciphertext bucket. Named Cloudflare binding and real R2 durability tests
are not covered by this test.
