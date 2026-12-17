# Private enrolled-node staging bridge

Use the staging-only alternate management entry module worker/src/sync-identity.mjs
(re-exports the existing default Worker and the existing Registry class).
Bind its RegistrySyncIdentity named service privately. It verifies the bearer and
consumes the same monotonic sequence as existing node operations. The default
management Worker explicitly denies the internal Durable Object route prefix.
The host must fully trust holders of the private service bindings.

Bind RegistrySyncIdentity as SYNC_NODE_IDENTITY on the enrolled coordinator and
policy Workers. Set ENROLLED_SYNC_STAGING=true on those Workers and on the
management Worker. Set the separate existing SYNC_STAGING_ENABLED flag and exact
intent list on the sync Workers. Bind EnrolledSnapshotPolicy as SYNC_POLICY on a
dedicated staging authority. Never reuse its HMAC key with the owner-only
staging policy. Bind EnrolledSnapshotCoordinator only to a trusted private
caller; no browser or public route exists. The caller sends the node identity,
bearer and freshly reserved sequence with an exact pinned snapshot intent.
The bearer is sent only to the private identity service, not the authority or R2.

The actor must match the authenticated device and the exact configured dataset
intent. A GET may name a different producer while a PUT requires the actor
to be the producer. The policy rechecks the actor's active Registry status for
issuance. Once a storage grant is already issued, Registry revocation alone
does not invalidate it: an in-flight request can finish during its short lease
(maximum 10 seconds), unless also fenced at the SnapshotGrantIssuer. Submitting
a new request after revocation is denied. No production access is enabled.

Node test: node --test sync/enrolled-bridge.test.mjs.
Workerd checks actual enrollment and identity separately:
WORKERD_BIN=/path/to/workerd node worker/smoke/workerd.mjs.
The exact grant bridge Node fixture uses real SQLite plus synthetic data and mock
ciphertext. A combined Workerd grant/storage deployment is not verified.
