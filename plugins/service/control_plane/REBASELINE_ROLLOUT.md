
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
