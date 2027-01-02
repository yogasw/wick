# Wick management Worker (staging foundation)

Separate from the key and sync Workers. Owns one workspace's device registry,
pairing, typed connector command mailbox and bounded audit trail. It never
reads credentials, R2 data, cryptographic private keys for Wick, or connector
configuration. It receives no secret selector other than a revision ID.

Run Node 22.13+ (the SQLite transaction tests use Node's bundled SQLite):

    npm test

The unit tests exercise SQLite transactions through a local adapter and check
the handler. With a local Workerd binary, also run the HTTP acceptance test:

    WORKERD_BIN=/path/to/workerd npm run test:workerd
    WORKERD_BIN=/path/to/workerd node smoke/command-signer-workerd.ts
    WORKERD_BIN=/path/to/workerd node smoke/command-signer-workerd.ts --missing-binding

The acceptance fixture creates ephemeral synthetic Access RSA keys, a mock
JWKS service, device and command signing keys, and a disk-backed SQLite
Durable Object. It tests concurrent pairing and heartbeat replay, signed
command delivery, acknowledgement retry and revocation. The test only listens
on loopback; WORKERD_TEST_PORT overrides the default 18758. It does not contact
Cloudflare, real identity providers or production. No route, Worker, dashboard,
policy or node client is deployed by this package.

## Bindings and trust

Bind the SQLite Durable Object REGISTRY; the migration is in wrangler.toml.
Set a stable WORKSPACE_ID (letters, digits, underscore and hyphen), a
same-origin HTTPS DASHBOARD_ORIGIN, ACCESS_TEAM_URL (the exact
team.cloudflareaccess.com HTTPS origin), ACCESS_AUDIENCE and ACCESS_OWNER_SUB
(the pinned human identity for the workspace, not an email header). Clients
use the private hostnames and never a workers.dev route. Owner UI and owner
API must share an origin via the ingress; origin verification is on owner
writes and no cross-origin API is granted. Configure Cloudflare Access with
MFA on the owner UI and API paths. The machine routes are
/v1/enroll and /v1/nodes/:id/{heartbeat,poll,ack}; they are intentionally
authenticated by pairing or node bearer credentials rather than by the
owner's Access login. Configure path-based ingress accordingly or use
a separate hostname for machine routes. Rate-limit the enroll and machine
routes at ingress before production. Access JWKS are obtained only from the
configured team's certs endpoint; service JWTs and wrong issuers, audiences,
subjects or algorithms are rejected. Browser-held credentials are not
created by this package.

The default is private signing. Configure the separately controlled
[private signer](private-command-signer.md) with its P-256 JWK and provision
its public key pin to nodes through a trusted step. Keep the command key out
of Registry. A checked-in manifest with no signer binding cannot queue commands;
explicit unbound legacy mode is for isolated compatibility tests only. Do not
reuse the key for unlock approval or syncing data. Never log HTTP bodies,
bearer headers, pairing codes or private key settings. Do not permit general
shell actions in this Worker. Restrict deploy and Access administration to
the owner. An attacker who can change this Worker or its bindings can change
this management policy.

## Version 1 HTTP contract

All writes use JSON. Time values are Unix milliseconds. Error responses
contain an error code; they do not echo validation input or SDK failures.

| Method and path | Auth | Body / response |
|---|---|---|
| POST /v1/pairings | owner | label, mode: "invite" → pairingToken, pairingId, expiresAt (proof-v1 machine ingress only); or label, fingerprint → legacy ticket, expiresAt; five minutes |
| GET /v1/pairings/:id | owner | exact invitation status: waiting, paired, connected, expired, revoked; enrolled public node metadata only |
| POST /v1/enroll | one-time code | ticket, fingerprint, platform, publicKey, proof → node, token, workspace |
| GET /v1/nodes | owner | nodes, pairing setup and infrastructure summary; allowlisted metadata only |
| GET /v1/audit | owner | events; bounded recent history |
| POST /v1/nodes/:id/heartbeat | device | version → node metadata |
| POST /v1/nodes/:id/commands | owner | kind, connectorId, and revision where applicable → signed command with persisted order |
| POST /v1/nodes/:id/poll | device | {} → commands (unexpired, ascending order, up to 25) |
| POST /v1/nodes/:id/ack | device | commandId, result (applied, rejected, failed) → outcome |
| POST /v1/nodes/:id/revoke | owner | {} → node metadata; future requests fail and queued work is erased |

The pairing ticket and device token are random 256-bit base64url values. Each
is returned only once and only its SHA-256 digest is retained in registry
state. A ticket is consumed in the same transaction as registration. The
Gate-first invitation is a `wickpair1.` base64url JSON transport envelope,
not a JWT; it includes the actual machine origin, workspace, ticket and expiry.
Its first valid proof-bearing claimant enrolls, so share it only with the
intended device. Legacy fingerprint-bound tickets still match the device's
RFC 7638 P-256 public JWK thumbprint out of band. Enrollment proves key possession with a P1363 ECDSA P-256/SHA-256
signature, base64url without padding, over enrollmentInput in src/auth.ts.
This does not attest that the device is running an unmodified binary. Revocation
does not retrieve any command already delivered. A registry deliberately
caps pairing, command and device stores for initial staging. Old/revoked
device metadata is retained and still counts toward the device cap.

Devices send Authorization with a Bearer token and X-Wick-Sequence with a
strictly increasing positive safe integer. Persist the counter and increment
it for every request including retries. The transaction rechecks the node at commit time so signing cannot race a
revocation to reintroduce queued work.
Commands are at-least-once until acknowledgment, never outside their TTL.
Admission reserves one of 200 per-node slots across unexpired pending commands
and receipts. Acknowledgment converts a slot into a five-minute receipt;
the same result and a new request sequence returns success, while conflicting
results are rejected. A full mailbox rejects admission before delivery.
If concurrent signing repeatedly loses the order compare-and-swap, the server
rejects that creation with a confirmed `409 command_order_busy`.

The signed positive `order` is a persistent per-node commit ordinal, independent
of UUID, clock, and request authentication sequence. Poll repeats unacknowledged
entries in ascending order and returns the next entries once earlier ones are
acknowledged or expire. Command signatures use the v2 domain. Pre-v2 pending
commands are not delivered by this version; their existing acknowledgments
remain retryable under the old rules until they expire. The Go client rejects
v1, unsigned/altered order and nonascending batches.

Poll only verifies proposals; no connector action is dispatched. A mailbox
signature and a fresh owner login do not prove intent for an exact proposal.
The separately verified owner-intent receipt in [N-06](private-command-signer.md#n-06--separate-owner-intent-is-a-rollout-blocker)
is required before adding a live executor. Also persist outcomes keyed by
command ID and the last applied signed order per connector in the same transaction as local effects (or use
an explicit external idempotency contract). On retry/restart return the stored
outcome, never apply older order after a newer one, and recheck authorization
and expiry at dispatch. Test these against real local effects before enabling.

Kinds: connector.add, connector.configure, connector.pause,
connector.remove. The first two require an opaque revision; the other two
do not accept it. Arbitrary configuration is never serialized. Command
signatures are raw ECDSA P-256 (IEEE P1363 big-endian r || s) encoded
base64url without padding. The signed bytes are UTF-8 and the compact
JSON array in signingInput in src/auth.ts. All its strings come from an
ASCII allowlist. Use the exact order and integer millisecond representation.
HTTP signatures alone do not make the eventual local application atomic.

## Remaining acceptance

Use the real Cloudflare Access application and Durable Object in isolated staging
to verify routing, token validation, replay, throttling and concurrent enrollment.
Wire the Svelte dashboard and Go node client. Full browser MFA and actual
node tests are separate.

The optional `GATE_WORKER_NAME` plain-text deployment setting names the Gate Worker in the Home summary. Keep it aligned with the deployed script name. The owner dashboard and device ingress share this Worker; the registry is a Durable Object. Other listed service links are binding-presence indicators, not health probes. No Cloudflare account token or broad Worker inventory is required.


### Private production chunk identity

For the bounded chunk authority, the management (Gate) entry module is
`src/gate.ts`: it wraps `src/sync-identity.ts` with the owner ingress (the
built `dashboard/dist` is inlined at bundle time by `tools/gate-dashboard.ts`,
no Workers assets binding) and the machine ingress. Bundling `src/sync-identity.ts`
alone yields a Gate without the owner dashboard. Custom owner/machine ingress wrappers must re-export
`RegistryChunkIdentity` alongside `Registry`. The authority's
`SYNC_NODE_IDENTITY` service binding must target that **named** entrypoint,
never the public default handler or the legacy `RegistrySyncIdentity`.
The production capability stays disabled (`ENROLLED_SYNC_CHUNK_IDENTITY=false`)
until the reviewed policy/transport/provider/restore rollout is approved.
Enabling it requires proof-v1 enrollment and rejects staging-mode overlap;
it never enables the legacy bearer-only identity path, and the private
Registry HTTP paths remain unavailable on public ingress. The existing
development staging setting is not a production sync setting.

Local actual Workerd regression: run
`WORKERD_BIN=... node worker/smoke/chunk-identity-workerd.ts` (also
`--disabled` and `--staging-conflict`). All inputs are synthetic. The
capability consumes exact signed enrolled-device sequences and refuses replay
or revoked actors; liveness is metadata, not device authentication.
