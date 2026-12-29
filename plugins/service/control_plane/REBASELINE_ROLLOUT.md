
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
