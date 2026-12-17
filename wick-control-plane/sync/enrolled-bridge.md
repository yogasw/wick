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

## Proof-bound staging (CP-18 / R-06)

Set `ENROLLED_SYNC_DEVICE_PROOF=true` on management, enrolled coordinator,
and policy, in addition to the staging bindings above. Use
`NODE_REQUEST_AUTH=proof-v1` on management for the isolated test enrollment.
Do not enable a legacy-binding fallback. With proof staging set on the
registry, the legacy authentication and liveness methods refuse requests;
proof-bound nodes also cannot fall back when that sync flag is absent. The
proof-specific liveness method only checks enrolled/revoked metadata and
cannot authenticate a device by itself.

The coordinator normalizes the exact allowlisted intent before calling the
private `RegistrySyncIdentity.authenticateIntent` RPC. The node signs these
canonical JSON bytes using the same enrolled device-proof domain as
management, with path `/__wick-private/enrolled-sync/proof`. The compact
object keys are ordered: action, workspace, dataset, source_node, actor_node,
generation, key_version, digest, then byteLength for PUT only. The signature
covers the canonical body hash, actor, bearer hash, method/path and durable
sequence. A concurrent revoke and a stale/replayed sequence are denied at
the registry transaction. Policy independently rechecks active enrollment
and a short-lived, exact-intent HMAC before issuance. The raw proof and
bearer do not go to the grant authority or storage. A proof is not itself a
storage grant and the grant is revoked when the individual transfer exits.

The scoped Go `Session.UseSyncAuthorization` runs one trusted private
transport callback while holding the same sequence gate as management. It
does not provide a routable coordinator or keep a proof for retries. Only
serialize the temporary auth object into that private callback. It contains
a live bearer; do not expose it via public HTTP, browser, logs, or disks.
Use an original durable counter and enrolled signer, not an external token
or verification key from the request. The caller must bound and await the
whole transport. Abort and retry with a newly allocated sequence on errors.

Run the combined acceptance from repository root:

    WORKERD_BIN=/path/to/workerd WICK_GO_BIN=/path/to/go node wick-control-plane/sync/enrolled-proof-smoke.mjs

It enrolls two synthetic devices in Workerd, restarts the same on-disk
registry with pinned intents using their actual IDs, and passes Go-signed
PUT and GET through the private coordinator, policy, SQLite grant DO, and
ciphertext adapter. Replay, missing proof, changed but allowlisted generation,
and direct public access are rejected. The bucket is an in-memory fixture;
this does not prove R2, restore, OS key storage, or the production deployment.
