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
only through the named `OwnerApprovalRPC` and `NodeApprovalRPC` entrypoints.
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
| `revoke` | Owner | `node` |
| `request` | Node | `scope`, `bundle`, `recipient`, `session`, optional `ttlMs` |
| `inspect` | Owner | `id`, to obtain exact request details before MFA |
| `decide` | Owner | Exact request `id`, `node`, `scope`, `bundle`, `recipient`, `session`, `decision` |
| `consume` | Node | Exact request `id`, `scope`, `bundle`, `recipient`, `session` |

`actor` has `workspace`, `subject`, and for node requests only,
the verified `recipient` fingerprint. Responses are `{result}` or
`{error}`. The request window is bounded per node and holds at most 32
unexpired requests, including decisions. Decisions expire at the original
request deadline. Consuming records authority once; it returns no key. A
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
node --test wick-control-plane/kms/approvals.test.mjs
go test -race ./internal/controlplane/keyprovider/...
# Optional real local workerd and SQLite-backed Durable Object smoke:
(cd wick-control-plane/kms && npm install --no-save --no-package-lock miniflare@5.20261210.1 && node worker.smoke.mjs)
```

Before deployment: verify gateway identity and revocation end to end, run
Go/Worker hybrid-HPKE interoperability fixtures in both bundle contexts,
and rehearse rollback with the old key files on an isolated copy. Separate
Cloudflare deploy rights and KMS credentials from the Wick node. Use
service bindings to keep approval RPC private. Do not consider a successful
capability probe to be approval or decryption evidence.
