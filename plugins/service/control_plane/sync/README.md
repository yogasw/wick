# Internal R2 ciphertext storage

The named Cloudflare Worker RPC entrypoint in `entrypoint.mjs` has no public
`fetch` handler. Bind `CiphertextService` privately; do not publish a route or
R2 public URL. The service needs a private `SNAPSHOT_BUCKET` R2 binding and a
private `SYNC_AUTHORITY` service binding. No real bucket is configured or used.

The future trusted coordinating Worker supplies an opaque grant reference,
lowercase SHA-256 digest, and for PUT, an ArrayBuffer. It cannot request bucket
paths or authorize a workspace by supplying one. The authority's
`authorizeSnapshot(request)` method must resolve an authenticated and scoped
grant for the exact action, digest and (for PUT) byte length, or return null. Its
canonical response is `{ workspace, dataset, source_node, generation, key_version }`; identifiers
match the Go snapshot envelope scope (1–128 ASCII letters, digits, dots,
underscores or hyphens; never `.` or `..`). Generation is a positive JavaScript
safe integer for this RPC. The manifest must also carry the authorized key version. Do not implement
this binding by reflecting client input. Recheck revocation with the authority
for every request; the eventual public-facing orchestrator must not disclose
the reference or use it as a substitute for authentication.

Object keys use `wick-snapshots/v1/<workspace>/<dataset>/<source>/<generation>/<digest>`.
Objects are bounded at 33 MiB, have the `wick-snapshot-v1\0` prefix, and are
validated by SHA-256 before write and after read. Prefix validation recognizes a
container format, not its authentication or secrecy. Crypto and authenticated
snapshot metadata belong in the producer and receiving node. Concurrent PUTs
use R2's atomic `If-None-Match: *` and bind the expected SHA-256 to the upload.
A repeated identical payload is idempotent. Inconsistent objects are never
repaired or overwritten; report and isolate those objects. The service neither
lists nor deletes records, and never selects a new current revision.

The 33 MiB object limit is not an end-to-end RPC, Worker CPU or Cloudflare plan
limit guarantee. Test actual Workers and local staging at realistic sizes
before enabling this adapter. The test suite uses a mock atomic R2 binding and
does not prove behavior of a deployed binding.

```sh
node --test plugins/service/control_plane/sync/ciphertext-store.test.mjs
node --check plugins/service/control_plane/sync/entrypoint.mjs
```

Follow-up: implement an authenticated trusted authority and public coordinator;
reserve bounded quota and recheck grant version when committing a signed
immutable manifest; verify blob scope, signature, ordering, conflict handling,
gap detection and replay independently. Publishing a manifest must not precede
a successful conditional object write; do not grant receiver key access merely
because ciphertext exists in R2. Wire authentication, quota/retention and
revocation audit before enabling any public path.

API reference: [Cloudflare R2 Workers API and conditional writes](https://developers.cloudflare.com/r2/api/workers/workers-api-reference/).

`manifest-index.mjs` is the private monotonic publication primitive. Its
SQLite transaction checks the expected previous generation and key version.
An exact retry is idempotent and a late publisher cannot move the head back.
The verifier callback must obtain the grant and successful immutable-object
receipt from trusted services. No such authority or public endpoint is
configured by this module. Tests use a local SQLite transaction.
