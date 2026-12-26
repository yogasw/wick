# R2-first Join (implementation contract)

Status: **default-off rollout candidate; not live until isolated provider and
two-device integration acceptance**. The new private authority, signed
recipient-specific key rewrap, immutable chunk download/cache, native SQLite
validation, owner Continuation flow and core current-head attestation are
implemented separately from the legacy logical-only Join. The native target
validates the original R2 snapshot in protected memory and reports its signed
validation evidence. It does **not** overwrite the live SQLite database.

The actual portable import uses the existing independently owner-approved
logical metadata pipeline (small encrypted record revisions transported via R2)
after the verified snapshot/precise mapping. The backup's inner source-core
encrypted credential values cannot simply be copied or decrypted using the
outer snapshot key. A direct raw snapshot-to-live-database import is not
implemented or authorized. Additional nonportable datasets and active core
deletions remain outside the supported approved mapping. Successful pairing,
recovery possession, historical receipt, or verified preview must never be
advertised as successful live import or data match.

There are three distinct enrollment intents:

- Independent: keep a separate database and backup lineage.
- Join: a fresh device seeds its approved portable datasets from one verified
  existing R2 backup, then catches up with ordered incremental changes.
- Merge: two existing databases retain their identities and resolve conflicts
  per logical record; no physical overwrite.

A previously paired device with a verified Join must continue in place. Do not
re-enroll, reset its proof sequence, replace local keys, or upload a new full
source snapshot solely to join. A former logical-only invitation is not
automatic authorization to disclose an entire physical snapshot; upgrading the
intent requires a purpose-bound owner step-up for the exact source backup,
recipient and portable data scope.

## Private graph, no additional Worker

Keep the current Gate, private Control & Security and private R2 Storage roles.
Reuse their original namespaces and routes. The owner decision is signed by
Control & Security; storage is ciphertext-only. No new public storage RPC, no
bucket credentials in devices or dashboard, and no arbitrary object URL.

1. Select an immutable, receipt-verified source head (workspace, source node,
   snapshot ID, dataset, graph, policy epoch, generation, manifest and receipt
   digests). Retain the original manifest and source sender/receiver in its AEAD
   scope; do not rewrite the manifest to name the new recipient.
2. Gate signs a separate short-lived, revocable restore permit bound to the
   existing paired recipient, its verified hybrid recovery fingerprint, exact
   receipt, approved dataset/record scope and the immutable manifest. A
   historical receipt alone is not a live access grant. Authenticate fresh
   recipient proofs for each manifest/chunk read, including revocation and
   original source policy checks. Never alias the recipient to the source node
   or consume source proof counters.
3. Reuse the existing snapshot key envelope helpers to deliver the exact
   dataset keyset under the recipient's approved ML-KEM-768/X25519 public key;
   the source or explicitly provisioned recovery custodian performs unwrap and
   rewrap locally. The existing keyset may cover its original epoch: the read
   permit must therefore restrict ciphertext access to that exact manifest.
   Gate and R2 must not receive source/core private keys or plaintext keysets.
   With current same-node recovery custody, the source must be reachable once
   for this small cryptographic exchange. It does not resend the database.
   Offline source recovery requires an independently authorized recovery
   custodian, not bypassing the source key.
4. Recipient downloads only the existing immutable chunks, resumably with a
   private bounded spool. Verify each chunk, exact ciphertext hash, historical
   signed receipt, fresh restore permit, AEAD original scope, expected schema,
   SQLite integrity and foreign keys. Use the detached restore installer; do
   not replace the running database, auth/session tables, device identity,
   local key files, or trust/counter state.
5. Use a native, transactional, idempotent import of explicitly permitted
   portable datasets from the verified detached database. Connector secrets
   additionally encrypted by the source Wick core's own key cannot be
   recovered by a snapshot key alone; reuse only the existing reviewed
   portable-settings envelope and re-encrypt under the recipient core key.
   OAuth sessions, passkeys, machine credentials, PATs, node IDs, and local
   security configuration remain local. For custom connectors import reviewed
   definitions disabled, preserving existing safeguards. A populated target
   with conflicts must switch to Merge review, never silently overwrite.
6. Record an independent signed import receipt including source snapshot
   identity, exact imported record heads/cursors, omissions, and destination
   checkpoint. Reconcile retried requests; no silent full-snapshot fallback.
   Catch up on authorized changes from the snapshot cursor, then verify both
   current logical heads. Show Match only for the approved datasets and
   verified checkpoint; distinguish stale head, pending delta and conflict.

## Automatic component validation

Catalog overlap is discovery, not equality. A successful download, pending
mapping, or provider delivery receipt does not prove the running target applied
the data. Each node must generate a current bounded attestation over the exact
owner-approved mapping revision and canonical portable record heads. Keep
local-only IDs out of canonical comparison, and verify the applied receipt and
cursor against the authoritative current head. Compare only approved scope.
For credentials/secrets use an independently authorized cohort-keyed commitment
(not unsalted hashes of values, which leak low-entropy secrets); Gate receives
only verified component aggregates, never raw settings or secret material.
Missing, unsupported, locally retained, conflicting, unapplied, and stale
records must be distinguishable from verified equality.

Display per component: expected, verified matched, pending, conflicting, omitted
with reason, and last verified timestamp. Mark the overall state **Match**
only when all approved components have current equal verified heads and no
pending/conflicting records. Revalidate on each new change and after recovery,
reconnection, or restart; invalidate old match evidence on policy/epoch change,
revocation, or new head. Show a limited scope clearly rather than claiming
the entire raw database or device identity matches. Preserve per-component
fixtures testing changed records, deletions, excluded local-only records,
incompatible connector definitions, stale attestations, failed apply and
receipt replay.

## Gate UX

On existing paired device cards show the actual available next action. No
Review mapping until an exact scope is awaiting owner approval; review opens a
dedicated screen, not the new device form. An R2 Join shows download/verified
bytes, throughput, ETA, restore/validation, catch-up, and data match.
Automatically refresh after each step; one passkey approval per exact decision,
no logout, no new pairing token.
In workspace-recovery release mode, the recipient must see whether the exact
historical backup's workspace deposit is verified before the restore
authorization is offered. A pending deposit directs the owner to the existing
source recovery deposit review; it does not silently downgrade to source
custody. If committed evidence is missing or differs from the pinned Join, the
UI reports that condition instead of opening a doomed passkey ceremony.
An already approved, expired unfinished restore renews only its exact
previous authorization, including the custody mode. Enabling workspace
release does not transform a prior source-assisted permit into a workspace
permit; likewise, disabling workspace release cannot downgrade an existing
workspace permit. A fresh passkey renews expiry only after independently
verifying matching current evidence, recipient possession and revocation
state. No re-pairing or new ciphertext upload is required for the same scope.
An explicit new authorization contract is required to migrate an existing
permit to a different custody mode.
After snapshot validation, the fresh proof-bound poll can re-deliver the
same signed historical preview acknowledgement to either paired,
non-revoked device even after the original restore permit expires. This
allows a disconnected or restarted source to recover its durable
import-ready marker without source re-upload, new pairing or duplicate
approval. The upgraded device signs its exact protected local invitation
ticket when polling, so multiple past recipients cannot make discovery
ambiguous. Legacy selector-less polling refuses ambiguous results. A
completed acknowledgement reuses signed artifact metadata, rather than
rechecking historical ciphertext availability. The historical
acknowledgement confers no storage access;
manifest, envelope and chunk reads continue to require a current valid
permit. Approved logical mapping, current cohort authorization and signed
component evidence are independently required for actual import and Match.
 Use explicit unavailable status until the
cross-device read and import contracts are implemented and tested.

## Rollout acceptance

- Two synthetic Linux nodes with different identities and unrelated core key
  material; backup once on source, R2 read on recipient, never upload the same
  source data again. Test physical corruption, wrong manifest/recipient,
  expired/revoked read permit, replay, wrong key, source unavailable before
  envelope, interrupted download/resume, crash during detached import and
  destination verification. Confirm source remains unchanged.
- Compare exact eligible connector definitions/settings and logical current
  heads; prove bidirectional insert/update/delete and conflict handling.
  Confirm real connector secret values are never returned to Gate.
- Verify owner passkey, R2 privacy, original three Workers and namespace
  bindings, current backup content and both paired device identities remain
  unchanged. Do not deploy or activate real sync until synthetic end-to-end
  acceptance passes and the owner approves the exact real restore scope.

## Deployment flag/binding review

The offline `tools/r2-join-existing-workers.ts` overlay adds only named
private capabilities on the existing Gate and Control & Security Workers.
It does not add/replace Durable Object namespaces, secrets, R2 buckets or
Workers. The flags `GATE_JOIN_R2_RESTORE_ENABLED`, `JOIN_R2_RESTORE_ENABLED`,
`GATE_LOGICAL_MATCH_ENABLED`, and `LOGICAL_MATCH_ENABLED` stay false until
isolated graph acceptance. Native service `join_r2_restore_runtime` and
`logical_match_runtime` remain default off. After verified signed preview
and exact mapping approval, the R2 runtime can start existing logical apply and
match reporting automatically. This never grants an unapproved mapping.

For the first real test preserve both device identities, source backup,
current worker versions, original SQLite namespaces, and target's independent
local security. Only after owner reviews the precise restore and mapping
scope should live data flow. Verify actual approved portable connector values
locally, no plaintext credential in Gate/R2, and show pending/unsupported
records separately. Do not claim complete raw DB synchronization.

### Diagnosing an unavailable owner restore status

The existing authenticated owner inventory (`GET /v1/nodes`) may expose an
allowlisted `r2RestoreReason` only alongside `restore-evidence-unavailable`.
It distinguishes an owner status timeout or unavailable response, a source
evidence timeout, unavailable response or exact scope mismatch, and an invalid
restore intent. These diagnostics do not expose receipt or recovery key
material, create approval, or issue a new service request. Rejected or stale
evidence must never lead to a restore action.

When the private Join authority confirms exact possession and its restore permit
row is absent in the same transaction, the owner inventory reuses that bounded
read-only observation instead of opening another status RPC to the same durable
object. Existing permits and older workers retain the bounded status path.
The existing source-evidence and owner approval checks run independently before
any restore grant; an observation alone never authorizes restoration.

For a recorded permit, the owner's read-only status path runs independent
node liveness and source/possession checks concurrently, retaining exact scope
and a final current-row/revocation and live-node check. Historical preview
acknowledgements remain distinct from a new live grant. A timed-out status
may show a sanitized local row observation: absent, recorded unexpired,
recorded expired, recorded preview, revoked, or invalid. This describes stored
metadata only and cannot authorize restore or claim a permit is valid.

An expired unfinished restore may expose an exact renewal candidate only within
the verified claim transaction. Inventory must independently recheck the current
source evidence against every retained scope field before showing Resume; the
candidate is not a permit and is never sent to the browser. The actual owner
challenge and approval still perform independent fresh authority checks.

The dashboard and private authority share the same exact source-assisted or
workspace-custody intent validator. A partial or foreign workspace variant does
not reach the browser passkey prompt; the server-issued four-hour lifetime and
selected source/recipient must match.

When source custody has freshly verified the exact retained claim, it may
carry its complete committed source evidence in the existing private resume
status response. Inventory revalidates scope and uses it instead of calling
the same baseline authority twice. Legacy missing evidence gets one bounded
read; a malformed modern observation cannot produce an action. The browser
never receives the raw evidence and the owner approval remains independently
fresh.
