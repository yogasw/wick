
### Expired local preparation recovery

A native preparation is a write fence, not owner approval. If an attempt
expires before candidate enrollment/owner signature, the source sends an
exact enrolled proof-bound recovery request for its canonical preparation
to Security. The original physical provisioning/head and schema must still
be independently current. Only a durable authority response of
`expired-unsigned-abandoned` allows a distinct deterministic retry. The
original top-level preparation and each prior child (including opaque key
material and the exact recovery decision) remain intact, and old physical
writes/Join sources stay fenced. Retained signed/ambiguous operations never
rotate automatically; an exact retained proposal reference can be recovered
for activation, without an additional owner grant. A contradictory local
signed package, changed source/head/schema, corrupt record, denied response
or unavailable authority fails closed. At most four linked retries per
original preparation; a subsequent operation still requires ordinary owner
approval and every existing staged verification/activation requirement.


### Source catalog changes again after an unsigned abandonment

The protected source anchor may explicitly select a different exact target
for an already authority-linked retry **only before any preparation, key
envelope, proposal or other evidence exists in that child**. Keep the
original schema selection and abandoned decision unchanged. An operator
must independently verify the current pinned source catalog and authorize
the new exact digest in both the Security target pin and root-owned source
anchor. The anchor's optional `retrySchemaApproval` binds the existing
linked `operationId`, `priorPreparationSHA256`,
`previousTargetSchemaSHA256` and `targetSchemaSHA256` (all exact SHA-256
identities). It must match the anchor's existing `targetSchemaSHA256`.
The supervisor checks the actual source catalog under its existing core
lifecycle lease and publishes one immutable `rebaseline-schema-retarget.json`
by no-overwrite CAS. It rechecks the protected anchor before proposal
submission. Missing/changed grant, stale catalog, wrong link or unexpected
child evidence fails closed. The original root/physical/Join fence is not
removed. This operator action selects only preparation; Security must still
validate its independent target pin, and ordinary signed owner approval,
validation and activation remain mandatory before any capture.

### Proposal acknowledgement observation

An HTTP 200 at Gate means the exact owner authority candidate was accepted,
but the native source must still receive and strictly validate the canonical
acknowledgement and publish its immutable proposal reference locally before
reading owner approval. A failed acknowledgement retains the same retry and
reports only a fixed local stage (request/sequence, transport or timeout,
response status/media/body/canonical/result, or local reference publication)
in the existing physical progress and service log. No raw provider error,
request, candidate, credential, or identifier is included. It does not
alter response validation, deadlines, retry cadence, or owner authorization.

### Exhausted unsigned attempt: inspect first, then explicit continuation

An enrolled source can inspect the exact retained proposal acknowledgement with
the node `rebaseline-ack-status` command using its existing protected state and
credential file. The command prints only the fixed lookup status. The authenticated machine
response also carries the proposal digest for an exact recorded candidate,
which is used internally without printing it. This is not approval or permission to capture.
An expired acknowledgement does not publish a new local approval reference.
A failed or mismatched acknowledgement read never authorizes another proposal.

The ordinary four expired-attempt recoveries remain bounded. Where the final
expired unsigned candidate still exists and the prior signed authority is
current, the owner may explicitly authorize a **single** continuation with a
fresh passkey in the Gate owner dashboard. A signed/consumed/ambiguous row is
not an unsigned abandonment. No retained candidate means no grant. Copy only
the displayed exact `retryContinuationApproval` object into the separately
protected, operator-approved source anchor; it binds the operation,
preparation, grant digest, grant expiry (Unix seconds), and target schema.
No secret, capture authorization, or recovery key is contained in this object.

The source verifies that exact anchor and prior authority before requesting
continuation. The owner authority consumes the unexpired grant atomically with
the existing unsigned-abandonment transaction and preserves the old archive.
Only the exact deterministic linked successor can enroll. The ordinary retry
counter is not reset; depth five is terminal. The existing independent signed
proposal approval and capture checks remain mandatory. Expired unused grants
cannot be consumed; a bounded replay of an already consumed receipt is not a
second grant. No new background terminal polling is introduced.
