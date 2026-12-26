# Key Worker approval foundation

The Worker uses a SQLite-backed Durable Object per workspace. An approval is
a single, expiring request for a registered node and bundle. The scope,
bundle hash, node recipient fingerprint and ephemeral session fingerprint
must be presented unchanged when the owner decides and the node consumes.
Grant consumption is transactional, rejects replay and checks node generation
so revocation still applies after enrollment with the same fingerprint.
Fingerprints are lowercase hex SHA-256 at this boundary. The scope and approval rules below remain authoritative for encrypted release.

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
The optional Linux bootstrap described below is separate from the legacy metadata adapter; production initialization and migration remain disabled.

From the repo root:

```sh
node --test plugins/service/control_plane/kms/approvals.test.ts
go test -race ./plugins/service/control_plane/internal/keyprovider/...
# Optional real local workerd and SQLite-backed Durable Object smoke:
(cd plugins/service/control_plane/kms && npm install --no-save --no-package-lock miniflare@5.20261210.1 && node worker.smoke.ts)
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

## Workspace RKMS: reuse and implementation review

The deployed three-role graph uses the existing private Control & Security
Worker for KMS approval/revocation, and the existing private R2 Storage Worker
for ciphertext. Do not create another KMS Worker just to activate remote key
recovery. The current `remote_unlock: false` is intentional: `Remote.Unlock`
refuses by design until the authenticated release and native boot integration
exist. Changing the capability document or a dashboard label is not an
implementation.

### Reuse existing contracts rather than add parallel services

| Existing code | Reuse / minimal change required |
|---|---|
| `kms/approvals.ts`, `kms/worker.ts` | Keep ApprovalState, exact scoped request/decision/consume, generation and permanent revocation. Add workspace custody policy and bind a real owner MFA/device-proof boundary before any key release. |
| `kms/session-proof.ts`, `kms/proof-authority.ts` | Reuse the exact session-bound proof transcript and independently resolved enrollment; do not let a device sign its own owner approval. Complete the authoritative joint-consumption provider. |
| `sync/owner-policy-stepup-entrypoint.ts`, `sync/join-passkey-approval.ts` | Reuse existing owner Access and enrolled passkey. One purpose-bound approval to enable workspace custody for an exact source/dataset/KMS fingerprint, then proof-bound automatic backup envelopes. Separate exact recipient release approval. |
| `sync/key-envelope-registry.ts`, `sync/key-envelope-entrypoint.ts` | Keep immutable opaque key-envelope digest, current policy and authenticated publish/read boundaries. Extend policy to authorize the workspace recovery recipient, with a separate protected custody envelope alongside the original device envelope. Never alias the KMS to a device identity. |
| `internal/snapshotstream/chunk_keywrap.go` | Reuse the existing Tink Streaming AEAD keyset and hybrid HPKE contexts. Rewrap that same keyset to the approved workspace recovery public key. Preserve the original immutable ciphertext and manifest; do not invent a new backup format. |
| `sync/chunk-progress.ts`, `sync/compact-storage-entrypoint.ts` | Keep existing immutable chunk receipt, private Storage Worker and bucket. Add an envelope artifact scoped by the signed manifest/receipt, using existing conditional-write, digest verification and lease principles. A verified ciphertext alone is not a recovery-protected backup. |
| `sync/join-r2-restore-policy.ts`, `join_r2_native_linux.go` | Keep exact existing recipient approval and artifact/receipt verification; add the workspace-custodian path so recipient recovery can run when the original source is offline. New-device offline enrollment requires explicit owner approval and recipient proof independent of source availability. |
| `internal/keyprovider/remote.go`, core `internal/pqwrap`, `internal/enc` | Wire the current provider interface to a real release path; the core must bootstrap with an authorized remote session before loading encrypted config. Do not add another local key store or silently fall back. Existing credentials require both the inner master encryption and PQ layer (or independently portable encrypted records). |

### Modes and recovery behavior

- **Local KMS (full local)**: existing local key files and boot behavior.
  Optional explicitly approved *backup recovery envelope* for a workspace
  custodian; selecting backup escrow does not make the local core a remote
  KMS client.
- **Workspace RKMS**: one workspace custodian in private Control & Security;
  per-device signing and recovery identities remain different. Backup data
  keys are scoped to the dataset/epoch, with separate HPKE envelopes to the
  custodian and authorized recipients. Upon initial owner approval, routine
  R2 backup envelopes are automatic under that exact policy. Only grant
  recovery after independently authenticated recipient proof and separate
  owner authorization. Revocation invalidates future access; it cannot erase
  plaintext previously imported on a compromised unlocked device.
- **RKMS-only boot** (requires complete implementation and explicit rollout):
  no persistent local copy of the managed encryption/recovery key. Ephemeral
  authorized key material exists in process memory only; no local fallback if
  unavailable. Device identity credentials still need their own protection.
  Removing old key files is a separate irreversible migration step, forbidden
  until isolated recovery and rollback have been verified.

R2 stores ciphertext and encrypted recovery envelopes, never a raw KMS
private key. For an existing backup, create a second workspace custody
envelope for the *existing* keyset while the source is available; keep the
original before validating independent recovery. For future backups, only
report **recovery protected** when the exact immutable ciphertext and its
workspace recovery envelope are both durable and verified. The KMS custodian
must have separately protected recovery/rotation; loss of both its keys and
all independent recovery copies is unrecoverable. A compromised active device
still has access to data it legitimately decrypted; scope and short-lived
grants limit, not eliminate, that risk.

### Acceptance and no zombie runtime

The existing `kms/interop` test now rewraps the original Go core/exchange
bundle contexts to a different synthetic device, and uses the CURRENT
`snapshotstream.WrapChunkKeyForRecipient`/ `OpenChunkKeyForRecipient` path
with an actual synthetic SQLite backup. Local Workerd R2 emulation stores
unchanged ciphertext and encrypted envelope; target Go restore verifies the
same SQLite row and integrity without the source private key. Wrong context,
recipient, epoch, tampering and rewritten manifest are denied. This proves
wire interoperability, not provider-backed production custody or native
remote unlock. It does not introduce any live duplicate runtime, new Worker,
or new encryption format. Production activation stays disabled until all
private bindings, real owner policy, native mode selection, revocation,
offline restore, and rollback are verified end to end.

### Encrypted envelope replica in existing R2 storage

Optional, additive wiring for the existing three-role graph:

- Security: `KEY_ENVELOPE_R2_MIRROR` resolves to Storage's private
  `PrivateKeyEnvelopeStorage` entrypoint.
- Storage: `KEY_ENVELOPE_REPLICA_AUTHORITY` resolves to Security's private
  `KeyEnvelopeReplicaAuthority` entrypoint; `IMMUTABLE` remains the existing
  private backup destination. Neither binding is exposed to public Gate.
- Set `KEY_ENVELOPE_R2_REQUIRED=true` only after the binding and migration
  have been verified. If required but unavailable, new envelope publication
  and backup readiness fail closed. Existing ciphertext and registry rows
  are not overwritten or deleted.

The original proof-v1 publisher commits the exact approved opaque envelope
in the existing registry, then mirrors those same bytes to an immutable
scope-hashed R2 object. When the required flag is enabled, baseline reservation and signed receipt
require fresh verified R2 envelope bytes. The existing per-chunk policy and
liveness checks do not add R2 reads. Provider metadata or a claimed write
alone is not sufficient.
An interrupted publish retries using the original approved bytes without
creating a second object. An existing corrupt object is never overwritten.
The Storage Worker checks registry authorization before and after access,
and returns verification status, not key material or object contents.

This is **encrypted envelope durability**, not Workspace RKMS custody.
Existing local-recovery envelopes still depend on their original recovery
key. Do not enable the required flag on a live graph with older envelopes
until they have been copied and verified; no production migration is
performed by the smoke test. The Workspace recovery recipient and its
independent owner-approved release remain separate implementation gates.


### Workspace custody deposit (opt-in; release is not active)

The existing scoped envelope policy, passkey step-up and proof-v1 publish
transport support the separate `workspace-recovery` purpose. Its reserved
recipient denotes a custodian, never an enrolled node. On private Control &
Security, the operator-pinned hybrid public key (`WORKSPACE_RECOVERY_PUBLIC`,
base64url) and its exact SHA-256 fingerprint
(`WORKSPACE_RECOVERY_FINGERPRINT`) must agree. Only
`WORKSPACE_RECOVERY_DEPOSIT_ENABLED=true` permits the owner to approve a
custody scope. The original approved/committed same-node snapshot epoch must
exist; the workspace envelope digest and public fingerprint must be distinct
from the original device envelope. Direct machine reads of this purpose are
forbidden. Disabling the scope or revoking its originating approval prevents
subsequent publication and verification.

The existing Linux prepare/publish commands accept `--workspace-recovery`.
Preparation takes the pinned workspace public file/fingerprint, the exact
original key ID/epoch, and protected existing source recovery private file
(`--source-recovery-private`). It opens the retained original envelope and
rewraps the same Tink keyset; the original source envelope and all snapshot
ciphertext remain unchanged. A retry uses the retained workspace ciphertext,
not a new key or nonce. Approve the exact retained scope via the original
owner passkey envelope policy. The existing proof-v1 publisher then deposits
the encrypted envelope in private R2 through the same Storage Worker.
No private key is uploaded. A required R2 replica is independently read back.

For initial workspace custody only, Gate Devices → Manage device exposes an
owner-reviewed public recovery proposal supplied by the operator from the
device's retained native preparation. Enable
`GATE_WORKSPACE_RECOVERY_DEPOSIT_ENABLED=true` and set
`GATE_WORKSPACE_RECOVERY_DEPOSIT_PROPOSALS` to a JSON array (at most 16,
one per source device) of exact `{scope,enabled:true,expectedRevision:0}`
proposals, containing the public source, original key ID/epoch, dataset,
workspace fingerprint and encrypted envelope SHA-256. No ciphertext or raw
recovery key belongs in the configuration. The existing owner wrapper
allows only the same-origin, owner-authenticated GET
`/v1/owner/policy/workspace-recovery?node=<source>` into the reviewed policy
helper; no public mutation endpoint or new service binding is required.
Existing challenge/commit accepts the exact configured initial scope only.

The fresh owner passkey is a separate, short-lived, one-use, purpose-bound
witness consumed inside the private KeyEnvelopeRegistry DO. A valid current
Access session is still required. The 60-second Access freshness gate is
unchanged for every other envelope/chunk operation; no rotation, re-enable,
other revision, source or digest may reuse this witness. The current original
snapshot envelope must be committed and independently verified in the
existing R2 replica; an older same-node record can be re-published using
the original proof-bound, already approved scope and exact retained ciphertext
while its policy is current. No new original approval or key is created.
Owner approval only permits later native workspace-envelope publication.
The UI reports verified only after the exact commitment and independently
verified R2 replica; keep required flags disabled until the reviewed rollout.

The `WORKSPACE_RECOVERY_REQUIRED` backup gate must remain off until secure
recipient release, revocation recovery, rollback and native boot have been
tested. When enabled, begin/commit require both the existing original key
scope and the exact current R2 workspace envelope; per-chunk performance does
not change. Gate Devices may show the same Workspace KMS SHA-256 ID for a
Join only when the exact source receipt and its R2 custody are verified.
A verified envelope is not proof that RKMS has unlocked either Wick process.

Unlock policy must be independent of DB sync scope: **Manual approval** is
default; **Auto-approve trusted devices** may later reuse an explicit
owner-approved, bounded device/epoch/session policy for restart/update.
Enrollment, new recovery target, changed key epoch or revocation require an
independent fresh owner approval. Auto-approval is not operational until the
existing KMS session-proof/atomic-consume path and core bootstrap are wired.
No automatic copying of device private keys or silent local-mode fallback.

### Recipient release and unlock policy status

The existing Join passkey permit can now explicitly bind the Workspace
KMS fingerprint, exact encrypted envelope SHA-256 and key ID. A fresh
authenticated **recipient** poll, after existing possession verification,
requests the private `WorkspaceRecoveryRewrapper` binding on Control &
Security. The rewrapper independently verifies the signed permit, current
source receipt/escrow evidence, enrolled recipient and original operator
schema pin. It opens the existing Tink envelope using the configured
workspace hybrid private seed, then rewraps only the keyset to the exact
recipient public key. It returns only encrypted Tink bytes; the source
private key and database plaintext are never available to this Worker.
The Join authority fences and persists the first signed artifact atomically;
retry cannot replace it. Source-side publication is refused in this mode.
Existing non-RKMS Join permits and signatures retain their original format.

The tested graph requires the existing private Security Worker (no new
deployment), the `WORKSPACE_RECOVERY_REWRAPPER` named service binding to
`WorkspaceRecoveryRewrapper`, the existing `KEY_ENVELOPE_REGISTRY` and
`JOIN_SOURCE_BASELINE_EVIDENCE` bindings, and independently pinned
`WORKSPACE_RECOVERY_PRIVATE` (secret), public key and fingerprint. Runtime
must use the reviewed bundled HPKE implementation with the tested
`nodejs_compat` and `webcrypto_modern_algorithms` compatibility flags. The
existing `BASELINE_POLICY_DEVICE_PIN` must match the backed-up source and
schema. This first release works for an already paired, possession-verified
recipient and a registered but offline source; recovery after source
revocation or enrollment of a new device while the source is unavailable
requires a separately reviewed historical/new-recipient grant flow.

`WORKSPACE_RECOVERY_RELEASE_ENABLED` and
`GATE_WORKSPACE_RECOVERY_RELEASE_ENABLED` stay off until real key custody
configuration, private R2 mirror, owner approval and rollout validation.
Do not claim a device is using RKMS solely because a backup was rewrapped.

The existing KMS ApprovalState now supports independently passkey-approved
manual/auto policy metadata and fresh independently verified routine node
requests, bound to actual workspace key ID/epoch, bundle, generation,
revision and expiry. The optional private release implementation and Linux
bootstrap are tested with synthetic material. They remain disabled in the
production graph pending owner-approved enrollment of the real encrypted
bundles, migration rehearsal, and rollback.

### Linux RKMS bootstrap (disabled by default)

The existing native Control Plane identity requests a short-lived unlock
using proof-v1 and an ephemeral X-Wing public key generated inside the
starting core. The independent private Security worker verifies the enrolled
P-256 device, current owner manual approval or explicit bounded trusted-device
policy, exact bundle digest, scope, workspace key ID/epoch and revocation
state. A one-use decision is consumed atomically. The existing workspace
custodian rewraps the exact 64-byte opaque core or Secure Exchange bundle to
the ephemeral recipient, signs its receipt, and returns ciphertext only.
No new Worker or public key-management route is required.

The private machine route is disabled unless all existing proof ingress
requirements, `ENROLLED_SYNC_CHUNK_IDENTITY=true`,
`GATE_KMS_CORE_RELEASE_ENABLED=true`, the private `KMS_NODE_APPROVAL`
binding, `KMS_UNLOCK_POLICY_ENABLED=true` and `KMS_CORE_RELEASE_ENABLED=true`
are configured and verified. The private Security Worker must hold the
independently pinned workspace public key, key epoch, secret seed, and
existing receipt signing key. Neither Gate nor R2 stores plaintext core keys.

Core opt-in is `WICK_KMS_MODE=workspace-rkms` with
`WICK_KMS_BOOTSTRAP_FILE` pointing to a Linux owner-only JSON file.
The file has format `wick-workspace-rkms-bootstrap-v1`, the expected
workspace and node, recipient fingerprint, key ID and epoch, trusted
receipt signer public DER, absolute Control Plane executable path and
SHA-256, existing node state and credential paths, and exact encrypted
bundle digests per `core` and optionally `secure_exchange` scope.
A rebuilt Control Plane provider can opt into the fixed, versioned executable
entrypoint by adding `"providerProtocol":"wick-native-release-cli-v1"` to
the owner-only file after verifying its executable pin. Omit the field
for an existing pinned binary: that retains the legacy invocation.
Unknown protocol values fail closed. Values never specify free-form
arguments, change the signed receipt, or grant authority through a manifest.

A separate Secure Exchange child additionally requires its executable
SHA-256 and its matching encrypted bundle scope. The host launches the
verified executable descriptor and does not support debugger reattach
for that remote consumer. No other connector receives the bootstrap
path by default from the connector manager; this is not same-user process
isolation. These pins are owner-provisioned, not downloaded from a mutable
unverified response. The core verifies the signature, exact ciphertext
and runtime scope before decrypting in memory; it denies fallback to
local persisted material or generation of a replacement key.

Do not turn on this mode against a live database yet. The native encrypted
registration and owner passkey flow below is implemented, but validating
the original data on an isolated copy and proving recoverable production
migration/rollback are still required. Keep the
existing local material and production flags unchanged until that
procedure is complete. The synthetic tests must not be interpreted as
evidence that any production key has been migrated or any devices match.

### Register existing local bundles (private, default-off)

The existing Control & Security Worker owns registration. No new Worker,
database, R2 key format, or public raw-key operation is introduced.

1. In a private owner-only directory on the original Linux node, prepare
   a consistent detached SQLite image and retain the current local PQ
   private/bundle files. Use the independently approved workspace X-Wing
   public file and SHA-256, current enrolled device ID/fingerprint (hex),
   and generation from the owner status view (zero for first registration).
   Do not use a live SQLite pathname with WAL files or create replacement
   keys. The source configuration has this shape:

   ```json
   {
     "workspace": "example-workspace",
     "node": "example-paired-node",
     "recipient": "<64 lowercase hex enrolled device fingerprint>",
     "keyId": "<64 lowercase hex workspace public key SHA-256>",
     "keyEpoch": 1,
     "expectedGeneration": 0,
     "publicFile": "/private/registration/workspace.public",
     "coreDatabase": "/private/registration/detached.sqlite",
     "corePrivate": "/private/registration/core-private.key",
     "coreBundle": "/private/registration/core.bundle",
     "exchangeMaster": "/private/registration/exchange-master.key",
     "exchangePrivate": "/private/registration/core-private.key",
     "exchangeBundle": "/private/registration/exchange-core.bundle",
     "exchangeShared": true
   }
   ```

   The exchange fields are optional. For an independent Exchange PQ
   recipient, supply its original private/bundle path with
   `exchangeShared: false`. The preparation process refuses remote mode
   and key environment overrides, opens existing material only, authenticates
   the original PQ contexts, and seals the exact 64-byte scoped master/PQ
   payload to the pinned workspace public key. The output is exclusively
   created (0600); neither original file nor database is modified.

   ```sh
   wick pq prepare-workspace-registration /private/registration/config.json /private/registration/encrypted.json
   control_plane node kms-register --state /private/enrolled-state --credential /private/node-credential --registration-file /private/registration/encrypted.json
   ```

   These are controlled migration/rehearsal commands, not a request for an
   owner to send a local key or database to Gate. The native preparation
   stage does not print any raw key, and the existing native identity
   sends only ciphertext, exact scope digests and a fresh signed sequence
   to the dedicated machine origin. An interrupted stage with the same
   retained exact digest returns the same unexpired candidate; no fallback
   or automatic registration. Never pass secret bytes through argv or
   log the package.

2. On Gate Devices, open the paired device’s **Manage RKMS approvals** panel.
   The device list shows heartbeat-derived connectivity, last ping, sync and
   data-match evidence separately; technical IDs are available under the
   device information icon. The list checks a bounded set of RKMS statuses
   and the selected device panel polls its exact approvals. Security shows
   workspace-level readiness only. The existing private
   ApprovalState provides a candidate with public fingerprint, key ID,
   epoch, generation and encrypted scope digests only. Gate polls this
   metadata, not the ciphertext. Approve the exact registration with the
   existing enrolled owner passkey. A device cannot approve itself; a
   generic owner RPC cannot install encrypted release bundles either.
   The dedicated request uses exact recipient proof, expected generation,
   independently pinned workspace key/epoch, bounded ciphertext, and a
   one-use KMS owner witness. The registration readback, manual unlock
   requests and trusted device policy status come from the same approval
   store. A generation change invalidates previous unlock approvals.
   Scope changes or key rotation require a fresh owner approval. An existing
   encrypted scope cannot be left on a different workspace key epoch.

3. The default manual restart policy uses fresh passkey approval. An owner
   may explicitly select trusted-device auto-approval (the dashboard uses
   24 hours; private policy allows at most 7 days and 128 uses). The KMS
   passkey is purpose-bound to the exact owner, Access session, workspace,
   scope/epoch and policy or release. An otherwise valid Access session
   need not be logged out just to perform the fresh WebAuthn ceremony.
   The existing Join freshness behavior is unchanged.

Required flags (all absent/false in existing production): private Security
`KMS_REGISTRATION_ENABLED` and `KMS_UNLOCK_POLICY_ENABLED`; Gate
`GATE_KMS_REGISTRATION_ENABLED`, `GATE_KMS_UNLOCK_POLICY_ENABLED` and
`GATE_OWNER_POLICY_STEPUP_ENABLED`, existing proof-v1 machine ingress,
`ENROLLED_SYNC_CHUNK_IDENTITY`, private `KMS_NODE_APPROVAL` and
`OWNER_POLICY_STEPUP` service bindings. Remote boot additionally requires
the independent release flags listed above. Private KMS never allows a
public storage or raw signing route. Owner readback is bounded, same-origin
and Access authenticated; it does not return ciphertext or private keys.

A successful registration is not proof of boot or matched data. Before any
actual local key retirement, retain original DB, key and binaries in verified
owner-approved independent recovery custody; rehearse restoration/unlock
with the same scope on a detached installation and verify rollback. Do not
delete or overwrite the original local material, and do not flip remote
mode in production merely because this workflow reports "registered".

### Detached native migration acceptance test

From the Control Plane source root, install the locked Worker dependencies,
then run the existing interoperability fixture and the native restart test:

```sh
npm ci --no-audit --no-fund
cd kms/interop
npm ci --no-audit --no-fund
npm test
npm run test:native-migration
```

The native test creates synthetic encrypted Core and Secure Exchange records,
opens both through signed Workerd release receipts in separate restart processes,
checks that revocation prevents further boot without local-key fallback, and
compares original and rollback-copy hashes. Its loopback proof adapter is a
test fixture, not a production proof or Cloudflare R2 deployment. The ordinary
interop test separately checks the workspace backup/recovery transport. Never
run the migration fixture against a real database or key directory.
