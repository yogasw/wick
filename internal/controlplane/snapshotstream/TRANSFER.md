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
