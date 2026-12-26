# Narrow Wick core replication Host API

The Control Plane service's `replica.metadata.capture` and
`replica.metadata.apply` `Invoke` methods are declared under separate,
**default-off** `replica.metadata.read` and `replica.metadata.apply` scopes.
Even another plugin with the scopes cannot call them; only the authenticated
Control Plane service can. No raw SQL, config key/path, plaintext metadata,
local UUID or caller-supplied permission is accepted on the apply request.

`pkg/replica` is the same logical revision, AES-GCM/X-Wing envelope and
P-256 receipt wire contract used by core and plugin, not a duplicate verifier.
Core verifies the exact receipt, current independent grant and recovery-key
fingerprint, opens the bounded ciphertext itself, and applies only the
allowlisted logical records through core services. Reviewed portable credentials
may be included in an explicitly mapped connector-setting record, but never as
plaintext in the plugin or owner review. Core stores them with the recipient
vault. OAuth accounts and refresh tokens, sessions, device-local secrets and
ACLs are excluded. Unresolved conflicts/tombstones are not core deletes.
The native runner passes only non-conflicted heads to this boundary and keeps
the inbox cursor pending if core application fails. Local outbox has an exact
actor/stable-record/sequence reservation; re-capture of the same draft returns
existing ciphertext without re-encrypting or producing a fork.

## Local trust and permits (opt-in; not automatically provisioned)

If and only if the Wick operator has installed reviewed owner-approved local
provisioning, the core may be started with `WICK_REPLICA_TRUST_FILE` pointing
at a private canonical absolute JSON file. There is **no fallback** to the
existing pairing token, R2 backup key, or an unverified plugin-provided pin.
Set the override in Wick's service environment before startup so the host and
its managed Control Plane process select the same file. Standalone plugin
commands use the same environment variable. A nonempty override is exclusive:
if the selected file is absent, unsafe, or invalid, the Host methods stay
unavailable; the legacy path is not tried. With no override, the existing
private default remains unchanged. Example shape with
nonfunctional placeholders:

```json
{"workspace":"workspace","graph":"64-hex-approved-graph","node":"device-id","recoveryFingerprint":"64-hex-public-key-hash","epoch":1,"grantPublicPath":"/private/local/grant-public.der","receiptPublicPath":"/private/local/receipt-public.der","recoveryPrivatePath":"/private/local/recovery-private.bin","permitDirectory":"/private/local/permits"}
```

Files are regular, canonical, owner-only on Unix, with no group/world-writable
parent. Grant and receipt verification keys are independent P-256 public DER;
the existing X-Wing recovery private key remains local and is never returned
through Host API. Every permit check also validates the original protected trust manifest,
pins and recovery key file. Removing or changing provisioning denies future
operations immediately (restart required to load new reviewed trust). Remote
revocation still requires a connected trusted issuer; a previously signed
permit has a bounded validity window and must be removed on local revocation.
The core policy is scoped by the explicit graph/workspace/
node, recovery public fingerprint and epoch. Unsupported or incomplete
provisioning fails closed. No live configuration was created by these changes.

The trusted local owner-policy/causal authority must issue short-lived signed
`LocalPermit` values, with distinct `capture` and `apply` actions. Sign the
canonical Go JSON `Permit` object with P-256 SHA-256 over
`wick/local-replica-permit/v1\0` concatenated with that document (raw signature
64 bytes, base64url no padding). Save canonical `SignedLocalPermit` JSON
without extra content to the private directory:

- `capture-<sha256(canonical Key JSON)>.json`: exact local stable mapping,
  source node, allowed record, epoch, scope and maximum five-minute expiry.
- `apply-<revisionId>.json`: exact signed delivery receipt SHA, source,
  recipient, stable record mapping and resolved expected local label/value/
  prior revision; maximum thirty-second expiry. Do **not** sign if conflicting,
  revoked, unapproved or stale. The receipt digest is SHA-256 of the canonical
  `LogicalReceipt` object. The core verifies both independent signatures,
  time and exact matching claims before opening ciphertext and before CAS.

This permit issuer must independently validate the live owner-approved
membership, mapping, provider compatibility, ACL and causal-resolution state;
never infer a permission from the replica's own request. Permits and local
keys must be excluded from database backups. The core-side file verifier and
local source/capture/apply code are implemented; automatic Gate-first trust
installation and actual live owner/causal permit generation remain to be
integrated. Until then leave production join/ingress off. Android/Termux
runtime support, portable connector configuration/account adapters (including
OAuth refresh fencing), and provider R2 end-to-end tests are also separate
required gates. No live source database or provider bucket was used for the
synthetic tests.

## Remote current-head attestation (independent of local owner grant)

For a reviewed connected profile, explicitly provision
`remoteApplyPublicPath` alongside the local grant and delivery receipt pins.
It must be a third distinct P-256 public DER key, protected by the same
file/epoch checks. Core then requires the `remotePermit` field on the apply
request and checks the signed exact source, recipient, grant epoch, record,
revision, and delivery receipt plus a commitment to the **local** grant's
mapping/CAS. The remote authority sees only the commitment, never the
plaintext connector label, owner UUID, local row UUID, or expected setting.
The commitment is SHA-256 of `wick/local-replica-expectation/v1\0` and the
canonical Go JSON object (local, expectedLabel, previousRevision, expectedUI
in that order). The private approved mapping authority must independently
derive/approve the commitment, never accept a caller's arbitrary digest.
The remote signature domain is `wick/remote-replica-apply/v1\0`. The
remote and local authorities both have to authorize; the receipt signer
alone is not sufficient. Each proof expires within 30 seconds. A remote-only
revocation may leave an already-issued proof usable until expiry; local
revocation immediately invalidates future checks. A live connected
provisioner must install and enforce remote trust; missing remote pin is
supported only by the explicit offline development profile. The machine
transport, private mapping implementation, and automatic trust setup remain
development gates; do not activate join on the basis of this verifier alone.

## Connected core-owned local policy

The connected profile adds protected `localPolicyPath`,
`ownerPolicyPublicPath`, `localGrantPrivatePath` (PKCS8 P-256, matching the
local grant public DER), and `authorityStatePath` to the reviewed trust
file. Partial configuration fails closed. Local policy contains explicit
stable key/local identity and initial CAS expectations; only its SHA-256,
record keys, and three exact public-key fingerprints are owner-signed using
`wick/replica-owner-policy/v1\0`. The owner approval key is separate from
the local grant, remote apply and receipt keys. The trust file pins each.
The hidden `wick plugin replica-authority-init --trust-file ...`
is a one-time internal installer hook, not a generic grant generator. It
accepts only signed policy and protected custody, creates an exclusive
initialization marker and authenticated journal, and cannot reset an existing
or deleted journal. Boot with the explicit trust file loads the connected
authority; no per-delivery signed permit files are needed in this profile.
Do not treat ordinary pairing or an operator-created arbitrary JSON as
approved trust. Backup/restore of local signer, recovery private key and
authority state requires protected custody; compromise of the local operator
account is outside the remote trust boundary.

The core-only `replica.metadata.prepare` method requires the existing
default-off apply scope and exact Control Plane service identity. It verifies
the signed receipt and approved record and signs an opaque mapping commitment
under the enrolled local grant key. Local expectations derive from the
last acknowledged core mutation (or the owner-approved initial value), never
from a fresh read of an unreplicated local change. Every delivery's original
expectation persists for idempotent crash recovery; an older receipt cannot
move that state backward. Self-delivery can acknowledge only an already
equal local value, so it cannot overwrite a later local edit. Local policy,
key or journal removal denies new operations. Gate checks the enrolled
public pin, signed commitment, exact current head and current membership.
No private mapping values appear in Gate or R2.

### Two-phase native installer

`replica-authority-prepare` initializes a dedicated local P-256 grant
keypair exactly once, reads protected private mapping draft and trusted public
pins, and writes only the public proposal commitment. The device's
proof-bound setup supervisor sends it to Gate and waits for the existing
owner passkey approval. No label, credential, local UUID or recovery private
key is in this proposal. `replica-authority-complete` validates the exact
owner-signed public response against the unchanged local draft, key pins,
graph and recipient, installs the canonical signed private policy, and starts
the local authority journal once. Exact retry is idempotent and cannot reset
a lost journal. The already-running core with an explicitly configured
`WICK_REPLICA_TRUST_FILE` loads this reviewed authority lazily after
provisioning; there is no restart requirement or automatic Host scope grant.

These are hidden host hooks, not owner-facing or general plugin execution
commands. The original `control-plane-*-replica` names remain aliases so
already installed services can still call the same verified host operations. The protected connected-profile draft and trust pins
must be generated by the reviewed install/selection flow. A pairing token
alone is not that trust profile; automatic derivation from the final Join
token and actual approved cohort is still required. The setup supervisor
does not start the logical replication worker until a reviewed runtime
cohort and native capture supervisor have been connected.

Gate's signed `wickpair2` token can now derive the recipient's protected
X-Wing custody and public trust skeleton at the selected location. The
unchanged default is `~/.config/wick-control-plane/replica-trust.json`.
Automatic creation remains limited to a protected subdirectory of the
operator's home; paths outside it must be independently pre-provisioned.
Core checks the selected file
only through the deferred signed-policy resolver. It cannot replace a
different existing trust, grant a Host scope, or recreate a missing
initialized runtime journal. The local mapping draft and exact owner
approval are still needed. The actual logical service uses the short
signed exact cohort and approved local proposal, and consumes only
scope-specific core APIs; it never opens the Wick application DB from
the plugin.
