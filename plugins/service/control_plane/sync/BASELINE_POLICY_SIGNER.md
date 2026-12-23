# Native baseline policy signing (private candidate)

The dedicated named `BaselinePolicySigner` Worker entrypoint signs only
the independently reviewed native baseline trust and source policy pair.
It does not receive a database, enrollment token, raw recovery key,
core key, or raw signing request. A dedicated P-256 private JWK exists
only as `BASELINE_POLICY_SIGNING_PRIVATE_JWK` secret, distinct from the
existing command and receipt signers. Exact owner public thumbprint,
command-signer thumbprint, production graph, verified enrolled device,
source identity, recovery/receipt fingerprints, schema and resource
bounds are independently provisioned. No configuration grants authority
by itself. Default `BASELINE_POLICY_SIGNER_ENABLED=false`.

Only the owner step-up Worker binds the signer. The signer binds only
`BaselinePolicyEligibility` on the production authority and the private
`BaselinePolicyAuthorization` callback on the owner step-up Worker.
It independently verifies fresh authenticated owner Access JWT and exact
origin, canonical Go policy fields, current remote rule epoch, generation,
live enrolled identity and already committed opaque recovery envelope.
The exact owner passkey ceremony must succeed first; the owner adapter
atomically consumes its challenge and creates a random short-lived
single-use authorization for the exact proposal digest and JWT digest.
The signer consumes this through the private callback, rechecks eligibility
and signs only the two domain-separated canonical documents. No public
fetch, generic signing oracle, callback exposed on Gate, raw owner manager
binding, duplicate approval, silent retry, or key reuse.

The browser setup uses the existing R2 page, only the exact authenticated
owner POST challenge/commit paths. The native device prepares public-only
metadata and the exact opaque envelope. The owner reviews the metadata,
authorizes envelope and chunk scope, publishes the exact envelope using
enrolled device proof, and uses passkey step-up to sign the native policy.
The returned serialized signed documents and owner public DER are not
an import-ready bundle: independent recovery custody evidence and
root-owned pinned anchor are still required. A signed future restore may
be requested alongside backup of the same scope/generation; actual restore
cannot start until its exact immutable committed receipt exists.

A reviewed root operator installs the independent owner/graph/custody
anchor; a separately signed custody attestation binds both document
digests and independently verified synthetic recovery (including the
underlying Wick core PQ credentials). The importer does not generate
keys, infer pins, fabricate custody, or overwrite an existing signed
bundle. The explicit native runtime fails closed unless these checks,
the cooperating core lifecycle/source lease and resource preflight pass.
A separately reviewed renewal CAS procedure and offline recovery ceremony
remain prerequisites before an actual backup can be deemed recoverable.
Provider tests with real source data are not authorized by this document.

Tests: canonical strict Node contract, domain-separated real ES256 DER
signatures, exact graph/epoch and one-use authorization, revocation race,
local Workerd SQLite-backed reentrant signer callback with synthetic
legacy and eligibility services, Go importer independent pins and custody,
and browser proposal validation. Actual owner passkey and independent
custody ceremonies, exact signed-policy provider integration and
production restore remain to be tested.

### Native envelope preparation

After independently authenticating the hybrid recovery **public** key and its
SHA-256 fingerprint, the root operator on the enrolled Linux device runs:

```sh
control_plane node prepare-baseline-envelope --state <private-state> \
  --credential <existing-device-credential-file> \
  --recovery-public <protected-public-key-file> \
  --recovery-fingerprint <verified-sha256> --key-id <dedicated-key-id> --key-epoch 1
```

The command returns only the exact public owner policy intent (including the
ciphertext digest). It durably retains one opaque wrapped dataset key in the
existing private device state. Identical retries return the same intent;
different epoch, key, recipient, fingerprint, invalid files or existing
corruption stop without replacing the original envelope. No raw dataset key,
recovery private key, live source database or network request is involved.

After the actual owner approves that exact scope/digest in Gate, the same
device may publish the retained ciphertext:

```sh
control_plane node publish-baseline-envelope --state <private-state> \
  --credential <existing-device-credential-file> \
  --approved-envelope-sha256 <exact-owner-approved-digest>
```

The server verifies current enrolled proof and authorized exact digest; a
matching CLI flag alone grants no authority. Acknowledgement is not backup
readiness. Independent offline recovery and core PQ custody, actual owner
passkey, the signed local policy, and source-fence checks are still required.
The command does not generate the recovery private key, transfer databases,
replace previous keys, or enable incremental sync.

### Same-node local recovery (explicit limited protection)

The separate opt-in `same-node-local` mode is for an encrypted R2 backup
recoverable while the enrolled device's private keys survive. It is **not**
disaster recovery: losing the VPS together with its keys makes the R2
ciphertext unrecoverable. The existing stricter offline-custody mode and
separate-filesystem requirement remain unchanged. Both exact owner-signed
documents and the independent root anchor must explicitly carry
`custody_mode: "same-node-local"` and `local_loss_accepted: true`.

The root operator prepares a new local-only hybrid recovery key and separate
local proof signer with `node prepare-local-baseline-custody`. The native
envelope command accepts its independently verified public fingerprint.
The Gate passkey signs exact trust and policy; the owner downloads one signed
policy bundle. After publishing the approved opaque envelope, the native
`node attest-local-baseline-custody` checks both owner signatures, exact
retained envelope, synthetic snapshot roundtrip, and a synthetic roundtrip
using the existing independently pinned Wick core PQ pair (never creates or
rotates the core key). The root-only local proof is not an independent offsite
attestation. Core public fingerprint and wrapped bundle digest are rechecked
on capture. The signed package is imported using the existing immutable
import workflow. Source lifecycle provisioning requires an explicit
maintenance window with all old/unintegrated source clients stopped, then
the integrated core using its canonical database path. No live restore
overwrites the source.
