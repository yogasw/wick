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
