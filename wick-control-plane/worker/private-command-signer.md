# Isolated command signer • optional staging contract

R-05 trust choice for this draft: a **private, independently deployed Worker**
can hold the command-signing JWK. This is not an owner-device/passkey signing
flow, and the default legacy preview configuration is not split.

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
- Preview legacy mode (no setting and no private binding) keeps behaving as
  before for local test compatibility, including its single-worker trust
  boundary. The worker config does not enable either feature automatically or
  authorize command execution on nodes.
