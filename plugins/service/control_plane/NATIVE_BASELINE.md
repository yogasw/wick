# Explicit Linux full backup and detached recovery

The first native baseline CLI seam supports a single enrolled Linux node as
**both sender and receiver** for its own full SQLite backup and separately
named detached recovery. It intentionally does not implement cross-node
manifest distribution, historical-generation restore, Termux, or live DB
replacement. It never starts automatically or makes delta sync ready.

After a reviewed trusted in-process integration supplies the baseline
bindings, the explicit operations are:

```sh
control_plane node backup-baseline --state /approved/private/node-state --credential /approved/private/device-credential
control_plane node restore-baseline --state /approved/private/node-state --credential /approved/private/device-credential
```

The default standalone binary **fails closed** for these new operations
until the production bindings are supplied; neither a CLI flag nor an
unsigned local file enables backup. Existing prepare, fingerprint, enroll,
heartbeat, sync-status and sync-supervisor dispatch remain unchanged.
The commands reopen the enrolled device/session and durable proof sequence
under the existing exclusive persistent node-state lock. No new enrollment,
bearer, source path, or private key is accepted via flags.

## Independent reviewed policy

The authorized integration verifies `baseline-policy.json` using the
existing protected state-file reader. The envelope contains only canonical
`policy` JSON plus its P-256 ASN1 signature; the signature is over SHA-256 of
UTF-8 domain `wick/control-plane-local-baseline-policy/v1\0` and exact
canonical policy JSON. The owner authority key comes from a trusted pinned
binding, not the file itself. The policy is bounded to 64 KiB and at most
24 hours, and its current revision and revocation must be independently
verified before every important step.

The signed policy names the exact workspace, enrolled node, revision,
issuance/expiry, explicit allow_backup/allow_restore decisions, complete
approved capture request (source, private tmpfs, private spool, full
dataset, sender=receiver=current enrolled node, snapshot ID, dataset key
ID/epoch, generation, trusted expected SQLite schema digest, max plaintext
and resource budgets), wrapped key reference and pinned recovery
fingerprint, receipt-signing authority fingerprint, and fixed private
HTTPS endpoint. Optional restore requires separate private ciphertext
directory and an explicitly detached nonexistent recovery path. No path is
inside enrollment/counter state or aliases the device credential. The
source's live directory is disjoint from all scratch/spool/recovery roots.
The initial rollout must explicitly approve the full dataset including
sensitive records; no projected/filter scope is silently expanded.

Reviewed bindings supply:

- independent owner policy authority and fresh current-policy verification;
- held source identity/ownership fence (SQLite WAL snapshot isolation is
  not a comprehensive delta writer fence);
- approved scoped wrapped dataset keyset and in-process vetted codec, with
  attested exact key ID, epoch, dataset scope and pinned recovery
  fingerprint; never a default core key or automatic fallback;
- pinned receipt verification public key and trusted private HTTPS client.

Private transport uses the actual resumed enrolled session's per-operation
proof and shared durable sequence. Upload sends only the exact bound
prepared chunk manifest; recipient renewal/read consumes the same node's
fresh proof as receiver. No credential is printed or persisted; no
redirect, arbitrary object URL, public grant/storage route, or automatic
legacy snapshot fallback is used. Current policy verification never
re-enters the session inside the protected proof-sequence callback.

## Durable exact retry, no automatic reseal

Protected no-replace state records are keyed to the exact backup identity
(workspace/node, approved capture/key selection, pinned signer and endpoint),
not the policy's short expiry/revision. A renewed identical backup policy
can reconcile these records. New scope/generation/path/key identity cannot
inherit a previous record.

1. The capture seam records measured exact local intent before sealing, and
   the actual independent manifest/digest after verified tmpfs cleanup.
2. If the spool exists after an interrupted prepare, reconcile only with
   that independently recorded intent, current approval and an empty
   verified scratch directory. Never trust the header alone.
3. An intent without a spool or a spool without its intent does not silently
   reseal; owner-approved recovery/new snapshot identity is needed.
4. Delivery rechecks the durable prepared digest before each operation
   and verifies the exact signed receipt before persisting it. A timed-out
   commit or lost acknowledgement retains the spool and never reuploads
   successfully reconciled chunks. The existing receipt lookup is used.
5. A durably recorded historical signature can confirm an already
   acknowledged backup without another upload; it is never sufficient to
   authorize restore. Recovery requires fresh recipient renewal under
   current live policy. If remote commit succeeded but original ACK was
   lost, renewal may reconcile that exact prepared committed backup.
6. Ciphertext spool is retained in this candidate; removal requires a
   separate explicit tested cleanup policy after verified durable receipt.
   The user-provisioned spool quota prevents unlimited local captures.

## Detached restore

Fresh receipt renewal and each private recipient chunk read precede exact
bounded ciphertext reconstruction, native AEAD verification, trusted
catalog and SQLite integrity/foreign-key checks. The native installer
publishes a private new Linux recovery directory containing
`snapshot.sqlite` and `checkpoint.json` together using exclusive
RENAME_NOREPLACE. The CLI persists a separately protected exact
checkpoint under node state. Re-running restore verifies that detached
artifact against this independently retained record and does not read R2
again or replace it. A target present without independently trusted local
checkpoint (for example crash between installation and journal persistence)
fails closed and requires operator reconciliation; it is never trusted by
reading its own checkpoint as the expected value. No Wick service starts,
no live target is replaced and no active database cursor is advanced.

Production must provide dedicated hard-cap memory scratch and enough
ciphertext reserve, protect swap, and configure private authoritative
recipient ingress and provider-backed storage tests. For a database around
173 MiB, an example reviewed starting max plaintext cap of 256 MiB needs
about 261.2 MiB conservative spool reserve (plus existing occupied bytes)
and a separately provisioned bounded tmpfs larger than the approved
plaintext limit. Available memory alone is not a reservation. Restore also
needs an explicit isolated target with adequate space. This is not evidence
of any real database backup or provider availability.

## Synthetic native CLI acceptance

```sh
cd plugins
go test ./service/control_plane -run 'TestNativeExplicitBaselineBackupRestoreLoopback|TestNativeNodeEnrollmentAndRestart' -count=1 -v
go test ./service/control_plane/internal/snapshotstream -run '^TestHistoricalChunkReceipt$' -count=1 -v
```

The loopback HTTPS fixture exercises actual prepare/enroll, resumed device
key and protected session, independent owner signature check, exact durable
monotonic private proofs, one source=receiver SQLite capture, three exact
ciphertext chunks, lost commit response/restart with no reupload, current
receipt renewal, per-index recovery reads, separate SQLite installation and
checkpoint revalidation, and denial of revoked or tampered policy. No
Cloudflare or live Kilo data is involved.

### Adaptive compact chunk delivery

The immutable manifest, 1 MiB ciphertext chunk layout, aggregate cap, and
signed receipt do not change. A successful authenticated `begin` can return
a bounded progress vector and advertise compact transport v2. Old Gate or
authority deployments omit the advertisement; the native sender then uses
the existing status/stage/promote/verify protocol.

With v2 the sender groups 2 contiguous unverified chunks initially (up to
4 MiB of ciphertext per request). It grows toward 4 chunks after two measured
successful network/provider responses under 6 seconds; a response taking over 15 seconds
reduces the group size. The sender retains the owner-signed minimum request
interval per shared limiter debit, and measures response time excluding that
intentional pacing. On an explicit HTTP 429 with bounded Retry-After it reduces the
group size, waits and retries the exact idempotent request once with a fresh
proof. Transient connection/502/503/504/408 failures cause at most two bounded
automatic reconciliation attempts (2 and 4 seconds backoff) against the
same sealed spool, starting with a fresh authoritative receipt lookup and
verified begin. Verification, policy, authorization, and integrity failures
stop immediately; no silent fallback or resealing. Process loss still
requires an authorized restart of the same native backup command. Verified
chunks are not resent.
No independent Internet speed test, concurrent proof allocation, manifest
rechunking, or unsigned policy override is needed.

The private machine ingress charges the shared limiter for each range member.
The range proof binds the manifest digest, contiguous starting index, count,
and SHA-256 of the ordered chunk-hash vector. The authority checks the complete
body against those hashes before storage I/O, then independently enforces
the live rule, enrolled identities, pinned envelope, and per-phase storage
leases. Store/restore and receipt semantics are unchanged. Only advertise the
new protocol after the reviewed authority and Gate are deployed together.
Stage a provider-backed synthetic rollout before activating a new native
uploader; never interrupt an existing upload to resize its manifest.

### Observed backup progress in Wick and Gate

The owner dashboard displays verified bytes, percentage, decimal Mbps/Kbps,
ETA, current phase and receipt status. Observed speed includes provider
verification and pacing; it is not an Internet bandwidth test. The native
uploader writes advisory progress/rate samples to the existing private
journal only after confirmed chunks. Resuming from a verified prefix resets
the rate sample, so already stored bytes do not inflate throughput.

Gate checks at a base interval of 30 seconds during recent transfers and 120
seconds when idle. Automatic checks pause when the dashboard is hidden or
offline and back off after failures. The manual Refresh progress button shows
Refreshing and stays disabled while either kind of check is in flight.

Host capability `X-Wick-Admin-Page-Progress` opts into the structured native
progress panel with safe read-only auto-refresh. Older hosts receive the
same metrics as ordinary text details; older detached uploaders that did
not record local progress show an explicit "See Gate" state, never invented
values. A completed signed receipt is not evidence of restore or incremental
sync readiness.
