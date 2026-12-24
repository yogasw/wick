# Private logical delivery and native durable runner

This transport is distinct from physical SQLite backup. It carries explicitly
classified logical revisions with immutable common encrypted content and a
private X-Wing envelope for each authorized recipient. Neither Kilo nor Termux
copies another installation's database, paths, ACLs or local keys.

## Runtime entry points

- Gate machine origin only: `POST /v1/logical-sync/publish`, `pull`, `download`.
  The independent `GATE_LOGICAL_SYNC_INGRESS_ENABLED` flag defaults off. Exact
  proof-v1 request bodies/intent and durable sequence are verified by the
  existing private enrolled identity service. Owner browser origin denied;
  the same machine admission limiter is enforced, no throughput bypass.
- `LogicalDelivery` / `LogicalSyncRegistry` private named Worker/SQLite DO:
  exact revision/digest validation, per-actor revision sequence and verified
  ancestry, immutable reservation, current policy for every recipient,
  per-recipient cursor and signed receipt committed together. Other recipients'
  recovery fingerprints/envelope details are not returned in a pull. A retry
  after an ambiguous storage/receipt outcome keeps identical ciphertext and
  receipt. Concurrent unrelated publishers can receive a CAS retry. No delete
  of retained history or silent full snapshot fallback.
- `PrivateLogicalStorage`: private `LOGICAL_IMMUTABLE` R2 binding with scoped
  leases, conditional create + exact readback, only `logical/v1/<graph>/<revision>`
  prefix and recipient envelope keys. It has no listing, deletion or broad grant
  API. Use the reviewed existing private backup destination rather than public
  access or a new bucket. Do not bind R2 to internet-facing Gate.
- `LogicalReceiptSigner`: private dedicated P-256 key; only canonical bounded
  delivery receipts are signed. The key must be distinct from the backup and
  command signer keys; the recipient verifies the pinned public key.
- `LogicalRevoker`: trusted private revocation fanout only; permanent local
  fence before an owner/device revocation is acknowledged. No public RPC.

The native `Session` uses the same proof sequence as pairing/heartbeat, pins
HTTPS origin, refuses redirects, verifies each sender/receiver receipt against
an independently provisioned public pin and exact graph and scope; the runner
uses durable SQLite outbox/inbox with exact ciphertext, and advances the
recipient cursor only after detached logical ledger application. A loss between
apply and cursor commit replays idempotently. A 429 returns a bounded delay;
run again later, do not reuse proof sequences or spin. A missing ancestor,
revoked or unavailable historical grant, or cap overflow fails closed and
requires independently reviewed reconciliation. New recipients must bootstrap
or receive an authorized historical rewrap before incremental descendants.

## Deployment gates, currently disabled

Deploy only after the production private owner-policy resolver can authenticate
signed join decisions, verify recovery-key possession, exact stable record
mapping and portable dataset fields, protect device-local identity and
settings, and authorize both active source and exact recipient on each request.
Bind `SYNC_NODE_IDENTITY`, `LOGICAL_POLICY`, `LOGICAL_STORAGE`, `LOGICAL_SIGNER`
privately to authority. Storage gets `LOGICAL_IMMUTABLE` +
`LOGICAL_LEASE_VERIFIER`, signer gets its own `LOGICAL_RECEIPT_SIGNING_JWK` only.
The reviewed graph ID must be unique; authority requires `LOGICAL_SYNC_MODE=reviewed`
and a separate SQLite DO namespace. Owner revocation fanout must fence logical
registry; do not turn on its machine flag merely because bindings exist.
Add only exact `/v1/logical-sync/{publish,pull,download}` POST paths to the
existing device-origin WAF, never to the owner dashboard origin.

The current native loop targets a **detached** ledger; real Wick core import
through authorized connector/config APIs, stable-ID mapping and source-write
capture, per-provider credential portability/reauthentication and OAuth refresh
fencing, and Termux platform integration remain required. The existing Gate
join option stays unavailable until the full graph, actual provider R2 tests
and dual-device recovery are verified. No real bucket or device was used by
these tests.

## Local tests

`node --test sync/logical-sync.test.ts`: durable coordinator, synthetic
conditional storage, two-way delivery, lost ACK, cursor, conflicts, tombstone,
exact origin, rate limit, wrong proof/digest/parent and revocation.

`WORKERD_BIN=... node sync/logical-runtime-smoke.ts`: real Workerd SQLite DO,
private named RPC and P-256 signer using isolated storage fixture. This is not
a Cloudflare provider-backed R2 test.

`go test ./service/control_plane/internal/nodeclient ./service/control_plane/internal/logicalmerge`:
actual TLS client proof, signed receipt verification and hybrid recipient
open, durable outbox/inbox lost ACK and restart, detached replay, tamper and
wrong receipt denial. No live DB writes.

## Exact private join policy

`LogicalPolicyRegistry` is a separate private SQLite authority, with named
`LogicalPolicyManager`, `LogicalPolicyVerifier`, and `LogicalPolicyRevoker`
capabilities. A manager grant is accepted only for a signed logical-merge
claim with verified recovery-key possession, exact same-node baseline receipt
and recovery fingerprint, two live enrolled device identities, and a separate
trusted mapping authority's approval of explicitly enumerated stable records.
An owner token, recovery key, or backup receipt alone never grants data access.
The initial exact record set permits both directions (and local self receipts
for causal replay) only for the two enrolled nodes, their pinned recovery
public fingerprints and the grant epoch. Grant replay is exact and idempotent;
conflicting grants, unmapped rows, wrong fingerprints, stale epochs and
revocation fail closed. This first version supports epoch 1 only, not rotation
or adding a third device to an existing causal history. New mappings or
rotated keys need a reviewed reauthorization/bootstrap contract, not an
unbounded wildcard. `LOGICAL_POLICY_REVOKER` is required by the private logical
revocation coordinator: Gate cannot acknowledge revocation before both policy
and delivery have been durably fenced.

Bind the policy registry privately to `JOIN_POSSESSION`,
`JOIN_BASELINE_EVIDENCE`, `SYNC_NODE_IDENTITY`, and the real owner-approved
`LOGICAL_MAPPING_AUTHORITY`. The latter must independently authorize stable
record IDs, owners, provider-specific field portability and both installations'
local mapping; an arbitrary list supplied by a device is not authority. The
policy/transport Workerd test uses actual separate SQLite DOs and the real
receipt signer; owner/source/mapping identity and storage remain local isolated
fixtures. No current live Gate or bucket configuration is changed.

### Native core bridge

The shared `pkg/replica` wire code and scoped Host API now support
`replica.metadata.capture` and `replica.metadata.apply`. The core independently
verifies the signed receipt, short-lived signed local permit, recipient pin
and ciphertext, opens it under its own recovery key, and calls the narrow
connector/UI CAS service. A native runner may call this only for a sole
unconflicted non-deleted head; a failed core apply retains the durable inbox
cursor for retry. Source capture reserves a durable exact actor/record/sequence
slot, preventing a regenerated ciphertext fork after a crash. See
`internal/replication/README.md` for the opt-in core policy/permit contract.
The automatic Gate-first trust/permit provisioner and live supervisor wiring
are still required; keep the production flag disabled.

### Current-head authorization and private apply proofs

Every admitted publication must include the exact approved recipient pair,
including self; omitting the other device or changing any recovery fingerprint
or epoch is denied. The delivery coordinator maintains a committed-only
global head index per stable record, rebuilding bounded legacy rows when
needed. Partial uploads/reservations do not become heads; conflicting,
superseded, revoked or deleted heads cannot receive a current-head proof.

Only the private `LogicalRemoteApplyPermitIssuer` named entrypoint can request
exact receipt/current-head evidence from `LogicalApplyEvidence`; no machine
or owner HTTP route is added. Bind its separate
`LOGICAL_REMOTE_APPLY_SIGNING_JWK`, public receipt pin
`LOGICAL_RECEIPT_PUBLIC_JWK`, `LOGICAL_APPLY_EVIDENCE`, and an independently
trusted `LOGICAL_LOCAL_MAPPING` commitment authority. The latter sees only
approved commitments, not plaintext local CAS values. Recheck the mapping
and committed head/revocation after async signing before returning the
30-second exact signature. The core verifies this third distinct pinned
signature against the receipt and independently signed local grant. Existing
offline local-only fixtures are not connected-profile authorization.

Local Workerd smoke uses real SQLite D/O and private remote signer, denies
conflict/revocation, and can emit a synthetic public-key interop fixture:
`WICK_REMOTE_PERMIT_VECTOR=/tmp/vector.json WORKERD_BIN=... node sync/logical-runtime-smoke.ts`;
then from the repository root
`WICK_REMOTE_PERMIT_VECTOR=/tmp/vector.json go test -run TestWorkerdRemotePermitInterop ./internal/replication`.
This tests the exact Workerd signature and private mapping digest against Go.
Connected trust installation, real local mapping/grant issuer and native
runtime delivery of assertions still must be wired before production.

### Connected native proof delivery and detached progress

The existing proof-v1 download operation accepts a separately signed exact
`<cursor>:apply` reference only when the optional reviewed remote-apply
binding is present. Ordinary downloads neither request nor mint a permit.
Only the already authenticated recipient can request its committed delivery's
fresh proof; the private issuer independently rechecks current global head
and mapping. No new public grant route exists. Historical/conflicted
deliveries are still fetched into the detached ledger without a permit.
The connected native runner drains this journal first, then requests a fresh
permit for a sole local head and passes opaque signed proof/ciphertext to
core. Core progress is stored separately in exact receipt acknowledgements.
Missing permit, expired proof, failure or restart does not mark a core
mutation complete or stall receipt of newer history. Each tick attempts
at most one core proof/download, with round-robin fairness. The existing
offline-only pilot does not use this enabled mode.

This path is wired across the private named RPC and native runner and tested
with synthetic proof-v1 HTTP, lost acknowledgement and Workerd signatures.
The reviewed Gate-first trust provisioning, owner-approved local mapping and
local permit issuer and service supervisor still have to install and enable
the connected profile. No production configuration is changed.

### Private owner mapping registry and actual local issuer

`LogicalMappingRegistry` is a separate private SQLite DO. The owner approval
covers graph/workspace/node/recovery fingerprint, epoch, local policy hash,
record keys and exact three public-key fingerprints. Registration verifies
the owner P-256 signature and enrolled live identity; replacement is denied
without an explicit future rotation protocol. Its verifier is bound as
`LOGICAL_MAPPING_AUTHORITY` for join grants and `LOGICAL_LOCAL_MAPPING` for
remote authorization. It accepts only the exact receipt-specific, short-lived
core-signed mapping attestation under that node's approved public pin, not
a raw caller-chosen digest. Existing `cursor:apply:<sha256(attestation)>`
download intent protects the exact body with the enrolled proof-v1 sequence.
Ordinary or unattested downloads cannot receive a connected permit. The
native runner's `CorePrepare` is the real scoped Host API before requesting
the remote proof. The reviewed graph requires the private mapping revocation
binding before acknowledging revocation. Real Workerd smoke now registers
independently signed synthetic mappings and verifies signed core
attestations using actual private policy/mapping/delivery DOs, plus the
remote signature consumed by Go. No public grant route or real R2 bucket.

Remaining connected installation work is to wire the real owner passkey
approval/token transport into this signed provisioning contract, invoke the
one-time core installer automatically, and start the native supervisor
against approved records and private custody. The local issuer/registry
are implemented and tested, not manually activated in production.

### Owner approval through the existing Gate + native installer

When explicitly enabled, the existing proof-v1 logical ingress additionally
accepts `mapping_propose` (exact public proposal digest) and `mapping_read`
(exact already-approved policy hash). The separately bound private mapping
setup entrypoint authenticates the enrolled sequence again. Pending
commitments expire after fifteen minutes; only the exact candidate can
be approved, and already registered policy cannot be replaced. No public
mapping-grant or storage endpoint is exposed. The existing owner policy
challenge/commit routes reuse the original Gate passkey credential and
counter with a distinct mapping nonce/digest. A baseline nonce cannot
authorize a mapping. The separate mapping owner signer independently
checks fresh Access, exact consumed passkey approval, the current enrolled
node and pinned keys before registering a signed policy. Owner UI is a
compact section within Devices → Pair device, lists pending public scope
and asks for the existing passkey once for the exact mapping. Native device
fetches the exact signed approval automatically.

The opt-in service setting `logical_mapping_setup_profile` points at a
protected local profile (trust/draft/proposal/approval paths, reviewed
core executable path and SHA-256); no credential values are present in the
profile. The existing service supervisor uses the protected enrollment
lock and sequence, checks the exact core executable descriptor, prepares
the public commitment, waits for owner, reads the signed approval and
invokes the trusted core installer. It backs off on failure and respects
Retry-After. It does not run a second daemon or modify any current backup.
The public proposal and approval files must be protected, and all trust,
draft, credential, recovery and state files are excluded from data sync
and ordinary database backups. The UI describes this as setup, never
as completed synchronization.

`LogicalSupervisor` now joins actual connected runner and scoped metadata
capture: after detached catch-up and durable core ack it compares the
current approved metadata, does not enqueue unchanged values or silently
delete missing records, skips conflicting/tombstoned heads, allocates
the next authenticated actor sequence, and persists exact encrypted
publication. One capture per tick, bounded interval and backoff. Verified
cohort/profile and actual native service activation remain required.
The final one-token implementation must construct the local setup/capture
profile and approved peer recovery key cohort without manual operator
paths; this code is still default-off. Portable connector settings and
credential adapters and provider two-device recovery tests remain gates.

### Signed Join token, recovery proof, and live cohort lease

The reviewed `GATE_LOGICAL_JOIN_TOKEN_ENABLED` mode additionally requires
`GATE_JOIN_BOOTSTRAP_PINS` (canonical base64url P-256 public DER for join,
owner mapping, logical receipt and remote apply). All four are independent.
An explicit logical-merge invitation can then emit `wickpair2` containing
the original one-use ticket, signed exact owner decision, and public pins.
Wick validates signed graph/source, original ticket hash and expiry prior
to enrollment. Ordinary pairing still uses the unchanged `wickpair1`.
The device creates separate protected X-Wing recovery custody once,
persists only public bootstrap metadata (never the inner ticket), derives
its protected trust skeleton, and automatically claims the recovery public
key and answers the exact invitation's proof-v1 hybrid challenge. On the
existing source, an independently reviewed join public pin enables the
source proof tick. It verifies the local protected signed baseline policy,
manifest, exact same-node retained receipt, and generation/epoch/source
before offering opaque challenge ciphertext. Ambiguous offer retries use
the same stored offer. No actual snapshot or credential is transmitted
during this step.

Once both record mapping approvals and recovery possession are verified,
`PrivateJoinCohortEvidence` resolves the exact retained pair;
`LogicalMappingJoinPlan` requires identical approved record sets, verifies
both public X-Wing fingerprints, and derives the policy grant. The private
cohort issuer calls the existing independent verified policy manager,
rechecks exact pair/membership afterward, and signs a two-minute
`wick/logical-cohort/v1\0` lease under the pinned remote public key. The
existing proof-v1 mapping setup route retrieves only the exact enrolled
device's approved cohort (policy commitment bound). Neither a bare token
nor a public key alone authorizes an upload. The current design intentionally
refuses multiple independent cohorts or ambiguous record overlap; changing
the pair requires a reviewed expansion/rotation protocol.

The opt-in `logical_sync_runtime` service switch now wires the actual
logical supervisor to that proof-bound lease, protected local recovery
custody, scoped core Host API, immutable journal and detached ledger.
It releases the shared enrollment lock between bounded service ticks,
preserves rotation fairness, observes Retry-After, and requests a fresh
cohort each tick. No plaintext mapping or private key is received from Gate.
Database files are separate from Wick's live DB, have a nonreset
initialization marker, and missing journals fail closed. All Gate data
operations still separately check live policy and revocation.

Automatic connector catalog setup now uses three narrow, scoped core Host
methods. On an independently provisioned installation, core finds the unique
approved local owner and enumerates that owner's supported non-fixed connector
metadata. Gate receives only stable opaque record IDs. The private mapping
registry verifies the exact enrolled Join pair and recovery possession before
accepting an immutable catalog, derives a deterministic union (up to 256
connector records), and requires exact union coverage for both approved
mappings. The new private mapping registry binding is
`LOGICAL_JOIN_EVIDENCE -> PrivateJoinCohortEvidence`. No public RPC route
or grant authority is added.

Each core derives its private local draft from that exact union: existing
records keep their local UUID and label; foreign entries get a distinct,
deterministic local UUID and are initially uncapturable. First authenticated
encrypted delivery binds the connector kind and creates a disabled connector;
future updates require that same kind and durable CAS. Same-label records from
different devices are preserved, never guessed to be the same connector.
Core writes the protected automatic draft/proposal, then validates the exact
owner-signed approval before activating it. No binary rebuild per approval or
manual draft paths; the native controller locates the default protected trust
file and uses the scoped core Host bridge. Missing/changed catalog or local
state fails closed. Fixed/system and other owners' connectors are not copied.

Portable connector settings are a separate explicitly approved
`connector-setting` record for each reviewed connector. The initial built-in
allowlist is GitHub public PAT/default repository, GitLab public PAT/default
project, Bitbucket Cloud API token/email/default workspace, and Notion internal
integration token. Public provider endpoints must match their exact reviewed
URL or default. Custom HTTP definitions use the separate reviewed path below. Enterprise/local endpoints, browser sessions, OAuth accounts/refresh tokens, access rules, and host-local settings are excluded. The exact field policy is enforced independently by both cores;
a remote list cannot widen it. Gate displays the separate credential scope.

The core-only `replica.metadata.seal_settings` method reads approved fields
and uses the independently verified short signed cohort to encrypt a logical
revision for the two approved X-Wing keys before returning ciphertext to the
native service. The runner persists opaque setting receipts and ciphertext,
never decrypted setting values. The receiving core verifies receipt, remote
current-head proof, local signed mapping and grant, independently opens the
payload, checks exact field descriptors and authenticated local CAS, then
rewraps secrets using its own enabled master vault. First foreign import
requires a disabled mapped connector with empty initial values; subsequent
edits/clears and duplicates use durable core receipts and locally keyed HMAC
expectations (no plaintext secret fingerprint is sent to Gate). Conflicts
preserve local edits. Ordinary config writes share the core CAS lock.

For an already-enrolled backed-up source, the private
BaselineJoinTrustSigner now signs only a narrowly scoped public authority
delegation. It independently verifies the original owner Access ceremony,
the exact current committed baseline evidence, source recovery fingerprint,
machine origin, and fixed reviewed Join/mapping/receipt/current-head pins.
The source verifies that delegation using its pre-existing root-pinned
baseline owner public key and exact retained signed baseline receipt, checks
the signed invitation and challenge, and installs a non-replacing protected
local trust skeleton. Its original recovery private key is reused by path,
never copied or regenerated. An unavailable/expired source baseline or
changed pin fails closed. This delegation is not a backup/record grant;
both exact mapping passkey approvals still precede any data sync.

Enable the reviewed source delegation path only by binding
JOIN_SOURCE_TRUST_SIGNER -> BaselineJoinTrustSigner on the private Join
authority, JOIN_SOURCE_BASELINE_EVIDENCE -> JoinBaselineEvidence on the
existing baseline signer, configured JOIN_SOURCE_BOOTSTRAP_PINS matching
the Gate token public pins, BASELINE_JOIN_TRUST_SIGNER_ENABLED and
GATE_LOGICAL_JOIN_AUTO_SOURCE_ENABLED. The existing private source proof
poll carries the signed delegation only to that exact enrolled source.
The flags default off. No new public signing route, no permission widening.
Explicit scoped Host permissions and runtime opt-in are still required. OAuth account reauthorization, additional settings and datasets still require scoped adapters. Actual
provider-backed two-device R2 recovery and incremental tests remain required
before live activation. Android remains unsupported by the Linux native
service.

### Isolated provider acceptance graph (not deployed)

The old physical-baseline E2E workers and their R2 bucket bindings are not
logical replication authorities and must not be reused as production. For the
provider test, deploy a separately named, private logical graph with a new
SQLite namespace per authority, two synthetic enrolled nodes, distinct test
signing and recovery keys, and the existing approved **development** immutable
R2 bucket. Restrict all object access to the logical test graph prefix;
the storage worker alone holds the bucket binding. Do not give a logical
test worker either production bucket.

Required named service capabilities:

| Private role | Entrypoint and essential bindings |
|---|---|
| Join challenge + evidence | PrivateJoinAuthority / PrivateJoinChallenge / PrivateJoinPossession / PrivateJoinCohortEvidence; exact test owner, source baseline evidence, recipient and proof identities; source trust signer |
| Source trust signer | BaselineJoinTrustSigner; independent test baseline-owner key and fixed public pins, JoinBaselineEvidence |
| Mapping | LogicalMappingRegistry, LogicalMappingSetupDelivery, LogicalMappingJoinPlan; independent test owner/receipt/current-head public pins, Join cohort evidence and proof identity |
| Mapping owner approval | LogicalMappingOwnerSigner; owner step-up and mapping manager only |
| Logical grant | LogicalPolicyManager / LogicalPolicyVerifier; possession, source evidence, mapping verifier and enrolled identity |
| Logical delivery | LogicalDelivery / LogicalSyncRegistry; logical policy, lease storage, receipt signer, remote permit issuer, revocation fanout |
| Immutable R2 | PrivateLogicalStorage; approved dev immutable R2 and private lease verifier |
| Receipt | LogicalReceiptSigner; distinct test receipt key |
| Current-head | LogicalRemoteApplyPermitIssuer; signed receipt pin, current-head evidence and local mapping verifier |
| Cohort | LogicalCohortIssuer; Join cohort evidence, mapping plan, logical policy manager; dedicated signed short-lived lease |

Do not upload production device data. The isolated test must prove both
directions of actual core-sealed settings, explicit clears, restart/duplicate
receipts, concurrent edits, wrong ticket/key, revoked peer, immutable R2
readback, and no plaintext in Gate, R2 or plugin projections. A local Workerd
fixture with an in-memory R2 adapter is not evidence of a provider binding.
Keep the reviewed production flags off until actual provider tests and
supported credential/account adapters are verified. Deployment requires
authorization for the dedicated development graph; do not alter the existing
physical-backup test workers to simulate logical success.


### Custom HTTP definitions and ordinary credentials

A separately approved connector-definition record carries the exact encrypted
HTTP-only declaration, up to 32 KiB ciphertext, never local definition IDs,
MCP server authentication, ACL, or enabled state. The originating core pins
the exact definition digest in its private signed mapping. It validates
the actual registered module and the stored declaration; fixed, MCP/OAuth,
session-clone, hidden and local multipart definitions, literal credential
defaults/headers, dynamic URL authorities and unsafe body templates are
excluded. Imported definitions are created disabled, with zero operations and
no automatically seeded instance. Source and recipient keep independent UUIDs.
A conflicting existing definition is never overwritten; the owner must review
and authorize changes. Connector metadata waits without an error backoff until
its required definition has been applied, then creates the disabled instance.

Custom connector-setting records include only explicitly reviewed ordinary
token/key fields and selected non-security identifiers (such as account or
zone ID). Their local signed mappings bind the exact definition digest and
public HTTPS endpoint. Both installed definitions and exact endpoint must
match; credential import never changes the base URL or copies an OAuth/session
token. A DB definition edited without a matching loaded module is refused.
The normal core field CAS, local vault re-encryption and signed receipt
pipeline is unchanged. Unsupported fields remain local. Existing incompatible
same-key definitions, edited definitions, local/internal endpoints, OAuth and
MCP server registrations require separate reconciliation.

Provider-backed two-device testing remains outstanding. Local synthetic
core-to-core tests cover a new disabled Cloudflare-shaped HTTP definition,
its independent local instance, encrypted token and zone setting, waiting for
the definition, endpoint mismatch and a conflicting definition. No real
Cloudflare credentials or calls are involved.

### OAuth account safety boundary

Current ConnectorAccount rows carry an external ID, display label and tokens,
but do not retain a verified issuer/client/granted-scope tuple. Custom MCP
OAuth can also use a local Wick label as its external ID. Requested scopes are
not proof of granted scopes. Therefore no generic OAuth account identity or
credential import is enabled: neither instance settings for a connected
account nor access/refresh tokens, account ACLs or sessions are replicated.
A fresh local provider sign-in per account is required. The existing provider
login flow is separate; it is not an automatically matched account or a
claim that account scopes were synchronized. A future provider-specific
reauthorization adapter must independently verify issuer, audience/client,
subject and exact granted scopes and link these only to the approved local
owner and connector, never match labels or replay a refresh token.

The private join source policy adapter binds JoinOwnerPolicy and
JoinSourceCustody to the exact workspace and independent chunk authority
JoinBaselineEvidence, scoped proof-v1 identity, and fresh Access owner proof.
It enables only logical merge (not empty bootstrap/physical restore) and
returns only current receipt identity/generation/key epoch. This adapter
does not issue a grant. The existing independently signed mapping and
possession checks are still mandatory. The R2 adapter additionally requires
an explicit exact graph ID pin; an object from another graph is rejected
before a lease check or R2 request.

The offline provider configuration generator is
`tools/logical-provider-plan.ts`. It creates ten separate private Wrangler
JSON manifests and a REVIEW.json inventory (no secret values or deploy
command). For example, from the control-plane source root:

```sh
node tools/logical-provider-plan.ts "$(openssl rand -hex 32)" /tmp/wick-logical-provider-review
```

All services are named `wick-cp-logical-lab-*`; only
`wick-cp-logical-lab-storage` has the approved development immutable bucket
binding. Every request uses a graph-pinned logical object prefix. The manifest
lists the independent Gate Registry/Access app, signed synthetic baseline
authority/owner and passkey step-up namespace as **unresolved prerequisites**.
Do not deploy a partial graph or replace the prerequisites with allow-all
fixture services. The fresh graph ID must match the isolated baseline
registry and all public pins, and the isolated baseline owner must retain its
own source recovery key. Local tests for the new source policy verify actual
RSA Access proof validation, exact retained evidence, changed receipt,
revocation, expiry, disabled state, and empty-bootstrap rejection. They are
not provider-backed evidence.

### Bounded real R2 adapter smoke (separate from the full graph)

For the smallest provider check, `tools/logical-r2-smoke-bundle.ts` generates
a single scheduled-only Worker named `wick-cp-logical-lab-r2-smoke` and its
complete reviewed multipart upload (only the development immutable bucket
binding). It imports the actual production immutable storage adapter rather
than a second implementation. Its test-only lease authorizes only the exact
synthetic content, recipient envelope, deliberate collision, and success
marker; it has no public RPC, no production authority role and no data
privileges outside its three fixed synthetic object paths.

Generate the bundle immediately before an approved run, because its fresh
45-minute window expires. Example:

```sh
node tools/logical-r2-smoke-bundle.ts /tmp/wick-logical-r2-test-fresh
```

Review metadata, module SHA and object prefix in `review.json`. Read-only
preflight: ensure the reserved Worker name is unused, public bucket access
and custom domains disabled, and the fresh object prefix empty. Only after
owner approval, upload the bundle using the full Worker Script API with no
routes, disable workers.dev and preview URLs and verify that readback, then
enable the one-minute cron on **that Worker only**. Remove that cron as soon
as the aggregate result appears or the expiry is reached. A stale cron is
inert. The Worker writes at most three objects and under 17 KiB of synthetic
encrypted bytes for the entire run, even on repeated invocation. No object
deletion, live backup, registry change, or real credentials.

The success marker is written only after actual R2 conditional immutable
put/retry/read, deliberate conflicting-write rejection, digest mismatch,
invalid/revoked lease and graph-scope rejection. Afterward compare the
three exact object metadata entries (key, size, single-part ETag) under the
fresh prefix with the review file; do not retrieve object bodies. The test
worker doesn't substitute for independent source/owner/recipient authority.
It is a provider storage smoke, not evidence of full Gate/Kilo Join E2E.

Provider references: [multipart upload metadata](https://developers.cloudflare.com/workers/configuration/multipart-upload-metadata/),
[Worker subdomain settings](https://developers.cloudflare.com/api/workers/legacy/scripts/subdomain/methods/create/),
[cron update](https://developers.cloudflare.com/api/workers/scripts/schedules/methods/update/),
[R2 object metadata listing](https://developers.cloudflare.com/api/r2/objects/methods/list/).

### Compact deployment option: one additional Worker

For smaller installations, use `tools/logical-compact-provider-plan.ts`.
The three logical trust domains remain separate, but only *one* Worker is
new. The compact logical authority exports the named Join, mapping, policy
and delivery services and keeps four independent SQLite DO namespaces.
It never receives an R2 binding or the content receipt/remote-apply keys.
The existing private chunk signer is upgraded with dedicated logical signing
entrypoints and distinct purpose keys (the narrow Join invitation key remains
on the Join authority); the existing private ciphertext storage is upgraded
with the exact graph-pinned logical storage entrypoint. Keep every original
physical binding, key and DO namespace. Grant no generic signing RPC,
no public route, and no preview URL. The Gate receives only the same narrow
named RPC capabilities as in the larger graph. This intentionally shares
a signer failure domain for physical and logical signatures in exchange for
fewer Workers; named entrypoints and distinct keys/domains still prevent
cross-purpose use by ordinary callers. The storage worker holds no signing
key and the signer has no R2 binding.

Run `WICK_COMPACT_LOGICAL_TEST=true node sync/logical-runtime-smoke.ts`
for an actual Workerd combined authority/signer runtime test (synthetic
identity/evidence/storage). Cloudflare provider deployment and real paired
device Join are still separate gates. All Gate flags remain off until
the reviewed graph and peer verification are ready.

### Consolidate without adding any Worker (recommended for an existing Gate)

For an installation that already has the physical chunk authority, signer,
and storage Workers, `tools/logical-no-new-worker-plan.ts` is an offline
phase-one plan. Reuse the physical authority with an **additive** migration
of four new logical DO classes; retain the old ChunkProgressRegistry class,
namespace and migration tag precondition. The emitted plan explicitly retains
the physical CHUNK_PROGRESS namespace binding, storage/reader/receipt/readiness
RPCs, STAGING and IMMUTABLE buckets, both physical lease-verifier bindings,
and the original receipt signing secret name. Existing live namespace IDs,
physical graph ID and other current bindings still require exact readback;
the offline plan alone is never a replacement deployment. Reuse its existing private signer
and storage. The storage module also exports the old immutable reader and
aggregate metadata capability; the authority exports the old stateless
chunk/envelope owner policy capabilities. Rebind these four exact named RPCs
only after checking old/new implementations and preserving rollback versions.
Then the separate reader, metadata, chunk-owner and envelope-owner Workers
can be retired after provider/runtime verification. No new Worker or bucket
is created. All new Join flags remain false until reviewed peer testing.

The eventual three-Worker topology is Gate, private Control & Security,
private R2 Storage. Additional existing stateful/security Workers cannot
be removed merely by re-exporting their classes: migrate the original
KeyEnvelopeRegistry, OwnerPolicyStepUpState, ApprovalState and legacy
GatePasskeys namespaces using a verified Cloudflare same-account transfer.
Preserve every existing signing private key and public pin, passkey RP and
counter, command/receipt history, revocation and recovery envelopes. Cloudflare
does not return secret values when reading worker configuration. Require
verified original key custody or an explicit tested re-key/rewrap protocol;
do not reset keys, recreate DOs or delete legacy Workers to force consolidation.
Retain the old Workers until the receiver owns the same namespace IDs and
the pre/post provider test demonstrates identical authorized reads and
revocation/anti-replay behavior. State transfer is a later, separately
reviewed maintenance operation; this plan never performs it.

Local validation:
```sh
WICK_COMPACT_LOGICAL_TEST=true WICK_REUSE_PHYSICAL_AUTHORITY=true node sync/logical-runtime-smoke.ts
WICK_CONSOLIDATED_CONTROL_TEST=true node sync/chunk-progress-smoke.ts
```

Both use actual Workerd named RPC and SQLite DOs, with synthetic auth,
provider storage and keys. They test preservation of physical RPCs and
new logical behavior, not actual state transfer or production deployment.
