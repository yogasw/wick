# Explicit production baseline binding candidate (activation blocked)

This candidate adds a reviewable production-facing binding constructor, not
an enabled runtime. The Linux explicit CLI remains **Setup required** unless the fixed root-owned
independent owner/graph/custody anchor and verified signed atomic bundle exist.
The injected test entrypoints remain default-off. No runtime is enabled simply
by installing an unsigned local file. Neither pairing, envelope readiness nor
R2 bucket metadata implies backup or incremental-sync readiness.

Trusted provisioning must independently pin the owner P-256 fingerprint and
the exact production graph SHA-256 identifier, outside any provider response
or unverified local policy. The protected device state contains
`baseline-owner-public.der` and `baseline-trust.json`; the latter is exact
canonical JSON signed by the pinned authority under domain
`wick/control-plane/baseline-trust/v1\x00`. Trust pins workspace/node,
production graph, receipt public key path/fingerprint, hybrid recovery
private key path/public fingerprint, validity window and conservative
request interval. No plaintext key bytes or enrollment credential are in
the trust file. Trust and the separate exact signed `baseline-policy.json`
are re-read before every authority check and after pacing. A changed local
policy revision, revoked cloud scope, graph mismatch, expiry or missing
approved envelope fails closed. The newly signed policy fields are
`graph_id`, `remote_policy_epoch` (exact approved owner rule epoch), `envelope_sha256` (the exact independently approved opaque
digest), and source device/inode/UID. Nonempty values are mandatory for the
production adapter; optional zero values preserve historical synthetic
fixture compatibility. These fields bind the durable baseline journal.

The native enrolled session verifies exact cloud policy with a compact
proof-bound POST on the enrolled machine origin at
`/v1/chunks/verify_policy`: no source paths or raw keys. It includes the
scope, epoch, generation, recovery fingerprint, exact envelope digest,
backup/restore mode, production graph ID and exact signed remote policy epoch; backup permits head immediately
before or at generation, restore requires exact committed generation.
Every actual chunk operation independently checks current authority.
The bound chunk HTTP client allows only the enrolled machine origin,
`/v1/chunks` and known operation methods. No redirects or arbitrary endpoint
selection. This is separate from the owner approval of local source path,
schema and recovery destination.

Codec recovery uses the real native key-envelope read protocol, checks
the exact independently approved digest, and opens the existing hybrid
snapshot envelope with the pinned recovery private key. It does not
generate, publish, reseal or fall back to a local core key. The recovery
file must be protected, owner-owned, nonvolatile and on a distinct filesystem
from the signed source device, outside source/state/credential/spool/scratch/
restore directories. The independent recovery storage verifier must attest
recoverability from source storage loss. Delta keys use their separate
purpose and are not interchangeable.

Before capture the actual cooperating core lifecycle lease (via `pkg/sqlitelifecycle.AcquireSnapshot`, wired into core GORM and migrations) must exclude DB replacement,
schema migration and incompatible binary cutover. The wrapper independently
checks exact canonical source path, signed stat device/inode/UID, regular
single-link file, then retains/rechecks that identity during and after
capture. SQLite itself supplies WAL-consistent snapshot isolation; this is
NOT a CDC writer fence. Scratch must be a dedicated owned 0700 tmpfs mount
(with nosuid,nodev,noexec), not merely a subdirectory of shared tmpfs, with
hard capacity at most the signed limit and sufficient available space; the
full baseline pipeline retains its independent quota/cleanup checks.
Production setup must supply and verify that mount; this constructor does
not mount anything. Detached restore never opens or replaces the live
source DB.

The current Gate shared-IP limit is 30 requests/minute. The signed trust
config requires 4-60 seconds between native machine requests (4s leaves
headroom at <=15/min). Pacing happens *before* device proof allocation and
does not own the sequence lock while waiting. Each policy check, key-envelope
read and chunk/receipt operation is paced; no busy-loop or automatic retry
after 429/ambiguous outcome. The existing two-minute bound applies only to
local capture, not remote delivery. 173 MiB at 1 MiB chunks, four chunk
operations and independent policy checks per request/phase may require
roughly 1,500+ requests / 100+ minutes at the conservative pace; actual
duration depends on other users of the shared limiter and fresh policy
validity. An interrupted explicit operation resumes the exact retained
spool and verifies remote progress/receipt; it never reseals or sends a
new baseline automatically. A 15-minute approval is not sufficient for a
full production run at current pacing; provision a reviewed validity
window/renewal with unchanged exact backup identity. Future UX should
report bounded verified chunk progress and final authenticated receipt, not
generic connected status.

The coordinated core lifecycle implementation still requires explicit protected marker provisioning while all old/incompatible writers/cutover tools are stopped or excluded; this is not a filesystem MAC. The independent recovery custody verifier and trusted owner signing/provisioning flow remain required. The candidate now pins the exact signed expected graph and policy epoch in the canonical production chunk manifest and thus every proof-bound manifest digest, closing the verify-before-begin race across revoke/re-enable. The production graph rejects legacy unpinned manifests; synthetic graph compatibility is separate. This is code and local test evidence, not activation approval. The production graph and
`verify_policy` machine ingress must be separately deployed, authorized,
and reviewed; the owner management/policy provisioning flow remains
separate. No binding is installed automatically by this code, and no live
DB/bucket/credentials are used in its tests.

## Recovery custody and complete host-loss recovery

The candidate's real codec resolver requires the separately protected hybrid
recovery private key to be present while an explicit baseline backup or
restore runs. It must remain offline/in separate custody outside such an
owner-approved short-lived operation. **Do not use this resolver for an
automated backup schedule.** Future scheduled incremental delivery must use
a separately purpose-bound local PQ-wrapped delta key resolver and independently
attested matching recovery envelope; it must not continuously load or mount
the recovery private key. A future baseline-only local key resolver likewise
requires a reviewed initial key ceremony proving that its local and remote
wraps contain the same snapshot keyset.

Full database ciphertext backup and detached SQLite integrity/schema checks
alone do not prove that Wick's internally encrypted credential/data fields
will decrypt after host loss. Wick's existing core post-quantum key material
must also have independently protected recovery custody outside source
storage, with a separately approved synthetic end-to-end recovered-core
decrypt test. No raw core, recovery, snapshot or delta key is uploaded by
this binding, and no live key generation or data transfer is authorized
by this candidate.


## Initial production provisioning candidate

The reviewed owner passkey signer supplies canonical signed trust and policy
documents with a dedicated signing key, separate from command and receipt
signers. Independent recovery custody evidence must be signed by a separate,
independently pinned custody authority; a policy signer cannot attest its own
custody. Verify an actual synthetic hybrid backup recovery and separately the
Wick core PQ-key recovery (including a synthetic decrypted credential) before
issuing that evidence. The fixed root-owned 0600 anchor pins the exact enrolled
node/workspace/origin, state and credential paths, owner signer fingerprint,
graph ID and independent custody signer fingerprint; no CLI/env pin override.

`control_plane node import-baseline --state <existing> --credential <existing>
--package <protected-signed-bundle>` validates the existing enrolled session
under its lock, signed exact bundle, source identity metadata and receipt public
pin. It installs one immutable atomic no-replace protected file. It neither
generates recovery keys nor uploads the database. The private recovery file may
be absent during import; runtime needs verified temporary independent custody
only for explicit initial capture/restore. Once verified ciphertext is prepared
and scratch cleaned, recovery custody may be unmounted during remote delivery.

A separately reviewed renewal CAS retaining prior signed evidence, with strict
exact scope/graph/epoch/key identity and updated validity, is required before
real host-loss recovery can be claimed. No policy or trust signature alone
proves offline custody, actual native source configuration or committed backup.
