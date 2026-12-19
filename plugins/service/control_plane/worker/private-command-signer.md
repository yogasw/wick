# Isolated command signer • optional staging contract

R-05 trust choice for this draft: a **private, independently deployed Worker**
can hold the command-signing JWK. The default configuration requires that
split and refuses command signing until the binding exists. This is not an
owner-device/passkey signing flow.

- Deploy the signer with `wrangler.command-signer.toml`, no routes, no
  workers.dev or preview URLs. Its default HTTP handler always returns 404.
  Only bind its named `PrivateCommandSigner` RPC entrypoint to Registry.
- Provision signer-only `COMMAND_SIGNING_JWK` (P-256) and set
  `COMMAND_SIGNER_ENABLED=true`. Set the signer's `WORKSPACE_ID`,
  `ACCESS_TEAM_URL`, `ACCESS_AUDIENCE`, `ACCESS_OWNER_SUB`, and
  `DASHBOARD_ORIGIN` via a separately authorized deployment identity. Its
  Access audience refers to the configured owner's dashboard app, not a
  service token. Never add the signer secret to the Registry environment.
- In the management config set `COMMAND_SIGNING_MODE=private`. Add a
  `[[services]]` binding named `COMMAND_SIGNER` with service
  `wick-control-plane-private-command-signer` and entrypoint
  `PrivateCommandSigner`. Registry rejects private mode if a local key is
  present, the binding fails, or no canonical signature is returned. It does
  not fall back or queue an unsigned command.
- Provision the new public key pin through a trusted out-of-band process.
  Do not reuse a staging pin in production. Do not connect this binding to a
  live Registry or promote the preview until independently reviewed.
- The signer checks an independently configured Access RS256 issuer, audience
  and authorized subject, same-origin header, unexpired app JWT with signed
  issuance under 60 seconds old, exact v2 proposal fields and operator scope
  (configured workspace, four connector command kinds, no credentials or
  arbitrary payload, positive signed order and max 120-second command TTL).
  The original Access assertion is forwarded only in the RPC call and not
  persisted. Freshness can require reauthentication; staging needs to verify
  that Access actually issues compatible signed `iat` values to this app.
- Separation prevents extracting the signing key from a compromised Registry
  deployment without compromising the signer's deployment or broader account.
  It does **not** prevent a compromised Registry from reusing a valid fresh
  owner JWT it can see, changing command intent within the allowed schema,
  choosing an order, or selectively withholding commands. This is not proof of
  MFA, fresh owner intent per command, or unshared account-level administrator
  rights. A direct, action-bound owner authorization (e.g. WebAuthn verified
  outside Registry, with a one-time signer challenge) is a separate design
  requirement if Registry must not be trusted with command intent.
- An unset mode has private behavior. An empty/unknown mode, stray Registry JWK
  in private mode, or absent/invalid RPC binding fails closed. Local signing
  is only available with an explicit `COMMAND_SIGNING_MODE=legacy` and no
  `COMMAND_SIGNER` binding, for isolated preview compatibility. The checked-in
  manifest does not provision a binding or credentials.

## N-06 · Separate owner intent is a rollout blocker

A signed v2 mailbox entry is a proposal, not a per-command owner approval.
The Go client only polls and verifies proposals; there is no live executor or
automatic ACK. The experimental SQLite guard only runs local transactional
effects under a supplied policy callback; that callback is not a WebAuthn
verifier. Do not wire the guard into a real runner with the signer as its sole
authorization, even after a Cloudflare staging smoke test.

Before execution can be enabled, independently review and implement:

1. An owner approval surface outside Registry's deploy and origin trust,
   with an owner-pinned WebAuthn RP, registered credential and required user
   verification. Verify challenge, origin, RP ID hash, credential, user
   presence/verification and assertion signature on that server. An Access
   JWT, caller-supplied UV flag or Registry session alone cannot approve.
2. A short-lived, single-use challenge stored by the approval authority.
   Bind its random nonce to the hash of the exact canonical signed-command
   proposal, including workspace, recipient node, connector, command ID,
   kind, revision, order and timestamps. Show those fields on the authority's
   trusted page. If Registry's order compare-and-swap changes the proposal,
   reject the old approval and require a new one; never carry it across edits.
3. A separately pinned, domain-separated approval receipt that binds that
   proposal hash, approver, approval ID and expiry. Verify receipt and live
   eligibility at the dispatch boundary, not merely on poll. Couple durable
   consumption and the applied command effect/receipt; exact retries return
   the prior outcome without repeating effects. Treat external effects as
   unsupported until their own idempotency contract exists.
4. Audit outcomes by approval/command ID and hash, never raw JWT, assertions,
   secrets or credential contents. Require staging evidence for wrong origin
   and wrong owner; absence of user verification; expired/replayed nonce;
   substituted target, revision or order; restart; revocation; and exact
   retries. Approval and execution are separate rollout gates.

None of this independent owner-intent flow is implemented or tested here.
