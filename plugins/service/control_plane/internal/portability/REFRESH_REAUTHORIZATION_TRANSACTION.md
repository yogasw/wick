# Atomic owner reauthorization boundary

Call only with trusted opt-in. This transaction runner reads the authoritative
old state, checks current owner/provider proof, invokes the expiration and fence
planner, and commits expected-old CAS, tombstone, new unused lineage and
sealed credential together. Hooks must use the supplied transaction and must
not commit, roll back, write elsewhere, or perform upstream calls. Verify an
independently authenticated provider receipt for the same account. Do not
trust a client confirmation or infer success from a redirect. A lost commit
reply requires a fresh read of authoritative state, not a provider retry.

A local SQLite fixture proves rollback after mutations, one successful commit,
and replay rejection. The fixture authority and store are not runtime adapters.
Real owner/account routing, durable verified provider receipts, production
state/credential adapters and mutually agreed rollout are still prerequisites.
