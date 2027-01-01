# Key Worker approval foundation

The Worker uses a SQLite-backed Durable Object per workspace. An approval is
a single, expiring request for a registered node and bundle. The scope,
bundle hash, node recipient fingerprint and ephemeral session fingerprint
must be presented unchanged when the owner decides and the node consumes.
Grant consumption is transactional, rejects replay and checks node generation
so revocation still applies after enrollment with the same fingerprint.
Fingerprints are lowercase hex SHA-256 at this boundary. Serialization and
operational key exchange are deliberately not part of this contract.

Only `GET /v1/capabilities` is implemented as HTTP. KMS state can be reached
only through the named `OwnerApprovalRPC`, `NodeApprovalRPC`, and
revocation-only `ManagementNodeRevoker` entrypoints.
Bind them to **distinct** gateways. The owner gateway validates the owner's
Cloudflare Access/MFA session; the node gateway validates node signatures.
Both validate workspace membership and construct `actor` from verified
server-side identities. Never forward user-supplied identities or expose the
owner binding to the node gateway or manager Worker. RPC sets the role
from the targeted entrypoint and restricts the operations accordingly.
No authenticated gateway bindings are configured here.

| Operation | Actor | Inputs |
|---|---|---|
| `register` | Owner | `node`, `recipient`, `bundles` (approved hash per scope) |
| `revoke` | Owner | `node`, optional `permanent` (management must send true) |
| `request` | Node | `scope`, `bundle`, `recipient`, `session`, optional `ttlMs` |
| `inspect` | Owner | `id`, to obtain exact request details before MFA |
| `decide` | Owner | Exact request `id`, `node`, `scope`, `bundle`, `recipient`, `session`, `decision` |


`actor` has `workspace`, `subject`, and for node requests only,
the verified `recipient` fingerprint. Responses are `{result}` or
`{error}`. The request window is bounded per node and holds at most 32
unexpired requests, including decisions. Decisions expire at the original
request deadline. `consume` is not exposed through either RPC or the DO dispatcher.
The internal state machine supports one-time consumption for proof fixtures only.
A future private entrypoint must resolve the enrolled signing key independently,
check the node's authoritative active state and verify its exact session proof.
A
future wrap/unwrap operation must be coupled to this boundary and bind
encrypted output cryptographically to the exact approved session.

The Go local adapter reads an existing Wick PQ key set without provisioning or
changing it. It distinguishes the Core and shared Secure Exchange bundle
contexts; local protection continues to use the existing pqwrap bytes and
AAD. The Go remote adapter currently reads versioned metadata via HTTPS with
redirects disabled. It refuses unlock even when the server claims support.
No production boot, plugin auth or migration path is changed.

From the repo root:

```sh
node --test plugins/service/control_plane/kms/approvals.test.mjs
go test -race ./plugins/service/control_plane/internal/keyprovider/...
# Optional real local workerd and SQLite-backed Durable Object smoke:
(cd plugins/service/control_plane/kms && npm install --no-save --no-package-lock miniflare@5.20261210.1 && node worker.smoke.mjs)
```

Before deployment: verify gateway identity and revocation end to end, run
Go/Worker hybrid-HPKE interoperability fixtures in both bundle contexts,
and rehearse rollback with the old key files on an isolated copy. Separate
Cloudflare deploy rights and KMS credentials from the Wick node. Use
service bindings to keep approval RPC private. Do not consider a successful
capability probe to be approval or decryption evidence.


Bind the management Worker only to the private `ManagementNodeRevoker`
entrypoint. It accepts only `revoke` with `permanent: true`.
Management-driven revocation uses permanent tombstones, including for nodes
not yet enrolled in KMS. Retrying is safe. The revoked node ID cannot be
enrolled again against KMS; new pairing must create a new management node ID.
