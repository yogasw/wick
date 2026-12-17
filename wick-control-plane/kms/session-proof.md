# Local pre-unlock session proof fixture

The fixture verifies a signature made by a trusted Ed25519 test key over the
workspace, node, approval ID, scope, vault recipient, bundle digest and the
SHA-256 of the exact X-Wing session public key. The proof is checked before
the one-time approval is consumed. Invalid proof does not burn the approval.
No endpoint or remote key release uses this helper.

The production management enrollment currently uses P-256. This fixture does
not introduce another enrollment key or treat a key supplied by a request as
trusted. Any real binding must pin a compatible enrollment key or define a
separately authorized key rotation/enrollment, verify the current node and
owner/MFA, and link the grant check to key release. A signed transcript and
standalone HPKE interop test do not establish that full flow.

Run `node --test session-proof.test.mjs` here. With Miniflare 5.20261210.1
installed locally, `node session-proof.smoke.mjs` also exercises the real
SQLite Durable Object. Use synthetic keys only.
