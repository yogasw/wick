# Linux enrolled node sync supervisors

The native Linux command has explicit `node sync-supervisor` and
`node sync-status` entrypoints. Both use the existing protected enrolled
session, exclusive device state lock, non-recreated durable sequence DB,
and pinned workspace/device identity. The existing proof-bound heartbeat and
service registration remain the source of presence; the optional wake transport
is described below. The original scalar-stream runner still rejects both commands when its reviewed
production bindings are absent. The separately authorized physical path below
is available only after the exact signed policy and recovery proof exist; no
implicit scalar or full snapshot fallback is used.

A future reviewed integration supplies all `nodeSyncBindings` in process
and provisions `sync-policy.json` in the private device state directory.
It is an owner-authority-signed canonical exact policy envelope, at most
64 KiB, not an enrollment token and not an authorization by file existence.
The independently pinned P-256 policy key verifies
SHA-256("wick/control-plane-local-sync-policy/v1\\x00" + canonical JSON),
with ASN.1 signature. The payload explicitly pins workspace, node ID,
revision, issuance/expiry (maximum 24 hours), at most 16 selected scalar
streams, exact baseline scope/generation/epoch, verified source file path,
wrapped delta-key reference and purpose-bound delta key ID, distinct pinned
ML-KEM768/X25519 recovery public-key SHA-256 hex fingerprint, receiver
signing-key reference and P-256 fingerprint,
and private HTTPS transport endpoint. No plaintext data keys, bearer,
policy signing key, recovery key or KMS credentials belong in this policy.

The integration must independently verify current revision, authorization,
revocation, exact receiver baseline projection and comprehensive durable
source writer fence, and delivery health for each selected stream. A
successful heartbeat, bucket status, or verified local signature alone
does not prove those facts. The runner rechecks policy, fence and transport
before readiness, each FIFO publication and cursor acknowledgement. The
source opener must verify durable file identity and the CLI checks that its
actual SQLite main database matches the signed source path. The protected
state path cannot be a source. The receiver resolver must return the exact
signed fingerprint. Delta keys are obtained through a dedicated wrapped-key
provider that independently attests the exact scope, key reference/ID and
recovery public fingerprint and cleared after constructing the purpose-bound codec; baseline
encryption keys/recovery material are separate.

When all bindings are available, `sync-status` checks an existing persistent
journal and preflight without creating the journal or uploading; the
explicit supervisor initializes its journal, runs the same scheduled and
owner-request sender, and uses bounded 30-120 second intervals (zero means
one cycle). No missing baseline triggers a snapshot and no unsupported
writer is silently accepted. An initial snapshot and restore are separate
privileged operations. The ordinary service remains auto-offable until a
reviewed background lifecycle is integrated.

The test exercises these commands through actual Linux protected enrollment
state, loopback TLS device proof and an isolated file-backed source plus
detached replica, with a synthetic signing authority and key-provider fixture.
It is not production provisioning, a provider test or a proof of all Wick
source writer coverage. No production bindings, flags, routes, dataset
policy or credentials are shipped by this candidate.

## Physical full-database incremental pilot (default off)

This path is separate from logical Join or multi-writer merge. It backs up one
SQLite installation through an owner-approved chain rooted in the exact existing
generation-one encrypted baseline, preserving page-level updates, deletes and
opaque encrypted credentials at consistent capture boundaries. PostgreSQL,
cross-device physical DB replacement and cross-device recovery of delta keys
are not supported by this rollout.

### Owner workflow
1. An administrator explicitly enables **Physical delta runtime**
   (`physical_delta_runtime`, default false) on the source Wick installation.
   The existing device state lock and root custody checks are reused. The
   native controller generates one dedicated delta key, wrapped locally with
   the existing Core PQ protector and separately to the already pinned
   recovery public key. Only the public exact candidate is submitted to Gate.
   Keep the local runtime enabled while awaiting owner approval: it resubmits
   the byte-identical retained candidate each minute and refreshes its
   15-minute visibility lease, bounded by the signed policy expiry. If the
   runtime is off, the candidate may disappear from Gate after that lease.
   Enable this setting before the owner passkey; repeated manual staging is
   not necessary and does not bypass approval.
2. In Gate **Devices**, approve that exact physical source/root/delta scope
   with a fresh passkey. The dedicated witness, source evidence, original
   owner signatures, key envelope CAS and physical policy CAS are checked
   privately. No automatic approval or second arbitrary pairing is issued.
3. The same enrolled device retrieves only its exact signed provisioning
   result and publishes the exact already approved opaque delta envelope.
   Approval is not storage verification. The existing baseline must be
   independently receipt-verified and its R2 encrypted recovery envelope
   must actually exist. The signed remote physical policy is durable in
   the existing Security workspace SQLite DO, not an unsigned feature flag.
4. Setup reads the exact retained acknowledged historical encrypted spool
   to create the encrypted generation-one page-hash index, then performs a
   separate actual R2 restore of the original baseline with the recovery
   private key, not the local wrapped delta key. No plaintext persists.
   Readiness requires the current remote policy, core lifecycle lease,
   verified checkpoint and protected completed R2 recovery proof.
5. The existing native supervisor handles both scheduled and owner Sync now
   jobs using the same exact durable ciphertext journal. An ambiguous
   response rechecks the signed receipt before recapture. Disable the
   physical runtime to stop its supervisor. An ordinary heartbeat never
   advertises physical readiness on its own.

The manual diagnostics for this same opt-in path remain
`node prepare-physical-policy`, `node fetch-physical-policy`,
`node physical-sync-setup`, `node sync-status`, `node sync-supervisor`,
and `node physical-restore-check` (all use the existing protected
`-state` and `-credential`; sync status/supervisor use `-version`).
The restore check reconstructs the original baseline from private R2 and
replays signed deltas only into protected detached tmpfs. Each replay step
checks the exact authenticated target length against available room and the
unchanged signed quota before writing. The previously verified image is kept
until the separate replacement has passed validation. If a step cannot fit,
it fails closed without writing into the live database. It verifies
SQLite integrity/schema and the final exact receipt head, then removes
all plaintext; it never replaces a live database. The previous
acknowledged encrypted baseline remains unchanged.

### Existing three-Worker binding graph

* Gate: `PHYSICAL_DELTA_COORDINATOR` → Security named
  `PhysicalDeltaCoordinator`; default-off
  `GATE_PHYSICAL_DELTA_INGRESS_ENABLED` and reviewed owner provisioning flag
  `GATE_PHYSICAL_DELTA_OWNER_ENABLED`. The exact proof-v1 native route is
  machine-origin only, behind the existing limiter, never on the dashboard
  host. Owner candidate/approval reuse the existing owner-policy and
  enrolled setup-delivery routes.
* Security: reuse `CHUNK_PROGRESS` SQLite DO, identity/lease state,
  `KEY_ENVELOPE_POLICY_MANAGER`, `KEY_ENVELOPE_READINESS`, existing owner
  signer and its public pin (`PHYSICAL_DELTA_POLICY_PUBLIC_JWK`, **public**
  P-256 JWK of the existing baseline owner policy signer). New named
  capabilities `PhysicalDeltaCoordinator`, `PhysicalDeltaLeaseVerifier`,
  `PhysicalDeltaReceiptSigner` stay on this Worker; the receipt signer
  reuses the existing pinned chunk-receipt key with a disjoint domain.
  `PHYSICAL_DELTA_STORAGE` → Storage's private named
  `PrivatePhysicalDeltaStorage`. Default-off `PHYSICAL_DELTA_ENABLED`
  and `PHYSICAL_DELTA_OWNER_ENABLED`.
* Storage: existing `IMMUTABLE` private bucket, exact same
  `SYNC_AUTHORITY_GRAPH_ID`, `PHYSICAL_DELTA_LEASE` → Security named lease
  verifier. Default-off `PHYSICAL_DELTA_ENABLED`. No new Worker, bucket,
  migration/DO namespace, raw manager, signer key, or public storage route.

### Bounds and failure behavior

Ciphertext per delta is capped at 8 MiB, default changed bytes at 4 MiB.
The historical VACUUM baseline can differ from page-preserving capture.
If the first or later difference exceeds the signed budget, pause for
explicit layout/baseline review; never upload a full replacement silently.
The whole source and receipt graph remain fenced, and a wrong epoch/key,
revoked device, missing mirror, wrong receipt, or stale owner policy fails
closed. Receipt renewal does not replace the original signed historical
receipt used by physical chain identity.

The private authority's generation index is versioned by the full chain
identity (including the root receipt, policy and key epochs, and graph) and
generation. Existing tuple-only indexes are read without migration only
when their immutable result exactly matches the requested chain and
generation. Malformed indexes and conflicting pointers for the same chain
fail closed. Valid historical tuple-only indexes are retained; new commits
write the chain-specific index and an atomic legacy alias only if that
legacy key is unoccupied. This keeps the existing single-root deployment
compatible with both readers and never overwrites a historical alias.
This is a storage compatibility foundation only: it does not add root
rotation, archive recovery authorization or a way to resume a
budget-exceeded chain. A future rotation must explicitly switch to
versioned-only writes for the new head and retain a compatible rollback
authority; a pre-versioned reader cannot recover a new root's
versioned-only generations. Do not independently deploy this increment
before that rotation and rollback design is reviewed.

A source-only, default-off rebaseline approval contract and synthetic
owner-passkey/signing path bind the historical and current baseline
receipt digests, old signed baseline/physical policy digests, exact
physical head, enrolled candidate, existing graph/source/schema and
workspace recovery fingerprint, and a fresh deterministic snapshot/data
key identity with monotonic epochs and bounded limits. The signed
approval includes a domain-separated, one-use operation and passkey
witness. It does not authorize any existing chunk writer, new R2 upload,
or root transition. No public or private Worker entrypoint exposes the
contract in this increment; enrolled candidate proof, independent live
authority evidence, staged lineage persistence, native capture/restore and
atomic activation still require integration. The isolated ceremony
retains a verified exact signed public approval before returning it, so
a response loss can recover that same approval only under fresh exact
current evidence. A consumed witness without a retained verified result
reports an unknown outcome, never signs again, and removes the raw nonce
and credential identifier at consumption.

### Explicit schema transition

A verified physical capture with an unexpected schema is not a valid delta.
A metadata-only rebaseline review can also be triggered when the same
detached image passes its complete size, schema, integrity and foreign-key
checks against a separately operator-pinned target schema. A generic capture
failure, unknown schema, or failed plaintext cleanup cannot trigger staging.

The protected root-owned source anchor `/etc/wick/control-plane/rebaseline-source-anchor.json`
may include the optional `targetSchemaSHA256` field, and Security must have
the independently verified matching `REBASELINE_TARGET_SCHEMA_SHA256` pin.
Omission retains the old signed schema. Empty or invalid targets are denied.
Only change these exact public digest pins in a reviewed operator transition;
preserve the original config, signed old source policy, historical receipts
and active state. Native reads only the live catalog digest under the existing
coordinated source lease and retains the exact prior/target selection before
proposing. A changed pin cannot retarget an existing operation.

The owner must approve the exact signed target schema in the normal passkey
review. No staged DB bytes are uploaded before approval. The fresh source
capture and independent detached validator must match that same target,
including integrity and foreign keys. Finalized historical activation and
successor Join use the retained signed target, not the mutable configuration.

Recovery reuses the bounded encrypted chunk cache for resumable original
R2 reads; an interrupted restore preserves only exact verified ciphertext,
not plaintext or an advanced checkpoint. Restore with deltas needs protected tmpfs for the current verified image
and the next authenticated target at the same time, plus metadata headroom.
It checks rounded exact lengths, each signed image cap, the original signed
scratch quota and current free space before each target write. A 320 MiB
quota may therefore hold an approximately 153 MiB base and similarly sized
target without increasing the signed quota; growth may still be refused.
Persistent space for the bounded encrypted cache and staging stream remains
required. The recovery check refuses insufficient space or more than 4096
generations, and publication pauses at the same chain limit.
The signer verifies the original baseline trust and source signatures against
the original source issue time. Expiry of that historical trust does not
block approval of a current physical candidate. The physical policy has its
own window of at most 30 days. If a candidate expires before a signed
physical result is retained, the enrolled device can resubmit the exact same
scope with a new window. Gate requires a new owner passkey approval and checks
current device authorization and baseline evidence again. A retained signed
result or installed policy keeps its original expiry and chain identity.

Source schema changes require separately reviewed authorization for the new
schema. This rollout supports same-device recovery; a separate reviewed workspace delta-key
rewrap/recovery envelope will be required for disaster recovery when the
original device private recovery key is unavailable.

The new local/native and synthetic Workerd tests do not themselves enable
production flags. Keep `GATE_DELTA_SYNC_REQUESTS=false` until the
provider-backed private graph, protected device/custody and signed exact
owner-approved chain are explicitly reviewed on a real test device.

### Gate outage and owner-wait cadence

The enrolled device shares one HTTPS outage budget across its recreated
management clients and bulk transports. HTTP 429 or 5xx opens a local circuit
with increasing jittered delay and bounded Retry-After; only one recovery
probe is permitted. Local queue and receipt state stay intact. Healthy idle
heartbeat is every two minutes and owner-wait discovery every three minutes;
active transfer and verification retain their existing cadence.

When managed physical recovery pauses, the existing owner-only service progress
and plugin log ring report a fixed recovery-stage code. This distinguishes
policy, scratch, initialization, local historical receipt/envelope/spool,
authorization, detached validation, journal and provider recovery checks.
No raw underlying error, key, path, receipt content or source database data is
reported. No new remote request or retry is introduced, and the signed heartbeat
continues to report only its existing paused state. The protected device-local
`physical-recovery-stage.json` stores only that fixed stage and check time,
updated atomically under the existing device lock. It is diagnostic metadata,
not an authorization, receipt or recovery verification marker.

## Hibernating device wake transport (opt-in, existing Gate Registry)

Gate can signal an enrolled Linux Wick installation without exposing commands,
keys, policy, restore payloads or provider paths on the socket. It reuses the
existing Gate Registry SQLite Durable Object and existing dedicated machine
HTTPS origin. No additional Worker, Durable Object namespace, bucket or public
owner API is needed. `GATE_DEVICE_WAKE_ENABLED` defaults to false. New native
clients fall back to the existing bounded signed HTTP scheduler on an older or
disabled Gate; a denied ticket does not trigger a rapid retry storm.

* The enrolled node requests a 30-second, single-use random socket ticket by an
  exact proof-v1 signed POST to `/v1/nodes/{node}/wake-ticket`. The existing
  durable device sequence and current enrolled fingerprint/bearer checks remain
  mandatory. Gate retains only the ticket hash and exact enrolled scope.
* The node dials the fixed same machine origin WSS path
  `/v1/nodes/{node}/wake` with a one-time Authorization header, never in a URL
  or redirect. Gate atomically consumes the exact ticket, replaces the previous
  socket for that node and uses the Durable Objects Hibernation API. It sends
  only `{"revision":number}`, including the latest revision on reconnect.
* Authoritative Gate changes mark a coalesced durable per-node revision:
  accepted Sync now job, exact Join invitation/claim/restore/successor,
  owner match recheck, independently verified owner physical/rebaseline/mapping
  approval, and exact validator assignment. Existing private approval and
  evidence checks still execute; delivery is advisory. The native node uses
  only its original signed HTTP routes for the actual work.
* The socket acknowledges only delivery of the revision. It does not report
  readiness, complete the owner job, establish possession, authorize a key or
  renew any permit. A delayed/duplicate acknowledgement never clears a newer
  pending revision. Gate rechecks the current attached enrolled fingerprint
  and token hash on send/retry/ACK. Revocation closes the socket.
* A real unacknowledged revision coalesces into one durable pending row;
  the existing Registry alarm sends at most three retries at 30-second
  intervals, then closes the socket so bounded fallback catches up. This is
  not an idle polling alarm: after an ACK or exhausted/disconnected retry it
  stops, except a harmless already-armed one-shot watchdog. The node retries
  the same revision's ACK without repeating the local wake, and reconciles
  its current signed state on reconnect/disconnect. Existing revocation
  alarms keep their original policy, scope and deadlines.
* Healthy idle connections permit a 10-minute signed heartbeat and longer
  inactive discovery intervals. Disconnection falls back to the original
  short discovery/heartbeat. Active transfer, possession, approval and
  signed action windows retain their original bounds. Protocol-level
  WebSocket keepalives do not claim proof freshness. Dashboard recent
  presence is separate from its five-minute runtime evidence and two-minute
  match/readiness checks. A stale match remains unverified.

### Request budget (model, not live billing)

For the current two-node topology, the prior passive model estimated 17,376
DO invocations/day. With both wake sockets healthy, ordinary heartbeat
2 × 144/day × 2 estimated DO calls = 576; short-invitation source discovery
144/day × 4 = 576; recipient discovery 288; terminal restore fallback
1,920–3,840 depending on current state. The existing elected source physical
30-minute unchanged-cycle fallback still accounts for approximately 9,408.
The modeled total is therefore 12,768–14,688/day before reconnects, real
queued work and any active transfers. A reconnect makes a signed ticket and
socket upgrade; one current wake is one small outbound frame and an ACK.
Cloudflare distinguishes compute request billing from raw analytics:
outgoing WebSocket messages and protocol pings do not incur DO compute
request charges; incoming application messages use its published 20:1
billing ratio, not a reduction in raw analytics. Retry alarms cost only
when real queued work needs delivery (plus an already scheduled one-shot
watchdog). No continuous SSE request or regular DO wake timer is used.

This is intentionally not a claim of live quota savings, or that active
logical synchronization is covered by the passive estimate. Logical
capture currently rotates through one approved record per bounded cycle;
blindly extending that cycle would postpone detecting changes in larger
catalogs. Physical capture still uses its independently authorized
30-minute unchanged fallback, not file timestamps as a proof. Future
event/dirty-index optimization must preserve complete capture, receipt
history and all freshness/authorization fences, and separately measure
the active logical/physical request budget.

Local regression tests exercise real Workerd hibernation (socket retained
across Registry constructor re-instantiation), actual one-shot retry after
a deliberately dropped ACK, reconnect/revoke, and native Go-to-Workerd
signed ticket, WSS revision, exact owner job catchup and delivery ACK.
These are synthetic identities and SQLite state, not production upload
or deployment evidence.
