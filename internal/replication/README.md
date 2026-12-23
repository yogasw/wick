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
allowlisted connector kind/label or shared `config_groups_collapsed` bool
through core services. Unresolved conflicts/tombstones are not core deletes.
The native runner passes only non-conflicted heads to this boundary and keeps
the inbox cursor pending if core application fails. Local outbox has an exact
actor/stable-record/sequence reservation; re-capture of the same draft returns
existing ciphertext without re-encrypting or producing a fork.

## Local trust and permits (opt-in; not automatically provisioned)

If and only if the Wick operator has installed reviewed owner-approved local
provisioning, the core may be started with `WICK_REPLICA_TRUST_FILE` pointing
at a private canonical absolute JSON file. There is **no fallback** to the
existing pairing token, R2 backup key, or an unverified plugin-provided pin.
The default (unset) keeps the Host methods unavailable. Example shape with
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
