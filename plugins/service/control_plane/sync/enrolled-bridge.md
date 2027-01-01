# Private enrolled-node staging bridge

Use the staging-only alternate management entry module worker/src/sync-identity.mjs
(re-exports the existing default Worker and the existing Registry class).
Bind its RegistrySyncIdentity named service privately. It verifies the enrolled device proof and bearer and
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
bearer, device proof and freshly reserved sequence with an exact pinned snapshot intent.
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
ciphertext. The combined Workerd fixture below uses a mock bucket, not an R2 deployment.

## Proof-bound staging (CP-18 / R-06)

Absent `ENROLLED_SYNC_DEVICE_PROOF` selects `proof-v1` on management,
enrolled coordinator and policy. The former explicit value `true` is a secure
alias. Empty/invalid settings fail closed. The proof-specific liveness check
is metadata only and does not authenticate a request.

A bearer-only compatibility fixture requires both
`ENROLLED_SYNC_DEVICE_PROOF=legacy` on all three services and
`NODE_REQUEST_AUTH=legacy` on management, plus an enrollment explicitly created
in legacy mode. Proof-bound and unmarked legacy-era enrollments never become
bearer-only. The default protected path does not try legacy RPCs on an error.

The coordinator normalizes the exact allowlisted intent before calling the
private `RegistrySyncIdentity.authenticateIntent` RPC. The node signs these
canonical JSON bytes using the same enrolled device-proof domain as
management, with path `/__wick-private/enrolled-sync/proof`. The compact
object keys are ordered: action, workspace, dataset, source_node, actor_node,
generation, key_version, digest, then byteLength for PUT only. The signature
covers the canonical body hash, actor, bearer hash, method/path and durable
sequence. A concurrent revoke and a stale/replayed sequence are denied at
the registry transaction. Policy independently rechecks active enrollment
and a short-lived, exact-intent HMAC before issuance. Proof, legacy and owner
HMAC references use distinct domains, even if a key is reused. The raw proof and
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

    WORKERD_BIN=/path/to/workerd WICK_GO_BIN=/path/to/go node plugins/service/control_plane/sync/enrolled-proof-smoke.mjs

It enrolls two synthetic devices in Workerd, restarts the same on-disk
registry with pinned intents using their actual IDs, and passes Go-signed
PUT and GET through the private coordinator, policy, SQLite grant DO, and
ciphertext adapter. Replay, missing proof, changed but allowlisted generation,
and direct public access are rejected. A real SQLite WAL image is captured
and sealed, then placed in receiver quarantine under an independent signed
manifest. Separate offline approval installs a fresh file. The fixture checks
the committed row, excludes the uncommitted row, and verifies active SQLite
did not change. The mock bucket, local proof, and isolated restore do not
prove R2, OS key storage, Wick boot, or production deployment.
