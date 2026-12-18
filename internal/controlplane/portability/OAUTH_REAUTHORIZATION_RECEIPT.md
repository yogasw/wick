# Opt-in callback receipt boundary

The custom connector handler currently exchanges OAuth code with stored PKCE
state and writes an account/instance token. Its resolved label is not stable
provider identity and must not authorize Control Plane reauthorization. This
seam does not connect that handler or allow a user-provided subject.

A future provider-specific callback adapter must validate upstream identity
(e.g. issuer, signature and audience, nonce, stable account subject) and Wick
principal/connector mapping, current owner grants, prior expired lineage/fence,
and new unused lineage. It issues a random server-side receipt; the receiver
stores only a replay digest in the same SQLite transaction as the old tombstone,
new lineage and credential. Call with trusted feature opt-in and an independent
expected binding. Session cookies, display labels, arbitrary tokens, redirect
success and the request payload are not sufficient substitutes for proof.

The verifier must run on the supplied transaction against already-attested
state, with no network side effects. SQLite fixture tests do not claim that
any production provider, real OAuth callback, UI or credential routing is wired.
