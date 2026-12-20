# Connector-account portability foundation

This package contains pure policy transitions for explicit account transfer and
refresh fencing. It is not wired into Wick runtime, accepts no plaintext, and
cannot export, use or import a token. Cloudflare and Kilo are not contacted.

## Wick inventory

- Per-user OAuth: `connector_accounts.id`, `connector_id`, `wick_user_id`,
  `external_user_id`, `access_token`, `refresh_token` and `expires_at`. Core PQ
  migration associates both token columns with `wick_user_id`; local
  `op_overrides` and `connector_credential_policies` must not grant new rights
  at a receiving node.
- Shared connector configuration: `configs.value` can hold both secrets and
  ordinary settings. It has no per-row owner in the PQ migrator. This package
  deliberately does not assign an owner to a shared credential by copying the
  first user; an explicit admin policy and connector-specific adapter is needed.
- Custom MCP: `custom_connector_mcp_servers.auth_secret`, `auth_headers`,
  `auth_extra` and `headers` are migration targets. Background plugin storage
  has no general portability contract. Do not infer portability from a token's
  prefix, format, or the fact that a connector UI calls it OAuth.
- `wick_pq_binding` seals a database key check. Core per-user inner encryption
  uses the owning user UUID, and Secure Exchange keeps its own store key even
  with a shared PQ recipient. Do not transplant a binding row, master key,
  private key or ciphertext column to a different owner's live database.

## Trust boundaries for integration

1. Resolve a source/target node, connector, account, Wick owner, provider
   identity and immutable workspace/lineage explicitly. Review exact scopes
   and authorize delivery to the named destination; only read/share the
   above granted account. An R2 backup is not an account grant.
2. Require the adapter to verify the provider identity and classify this
   *actual* credential (including any refresh token) as portable. Unknown,
   expired, revoked or device-bound credentials require reauthorization.
   A scope check protects against widening provider access through import;
   the eventual runtime must separately enforce Wick operation policy.
3. On the approved source, verify local vault binding and read authenticated
   plaintext only in memory. Use the reviewed sync-envelope encryption
   (not implemented here) to bind workspace, lineage, provider identity,
   both endpoints, scope, version, grant epoch and expiry to the ciphertext.
   Do not include plaintext, key material or query values in audit records.
4. At the destination, verify envelope integrity and current grant/revocation
   from the authority, run `PlanImport`, and rewrap under the destination
   user/vault in memory. Write destination credential and import watermark
   in one compare-and-set transaction. A same-version envelope with another
   digest is a conflict. Preserve the revocation watermark across deletions.
   Apply authenticated revocations with `RecordRevocation`, removing any
   covered active token in the same transaction. Use a canonical account
   lineage ID that does not change when new destination grants are added.
5. The authoritative refresh store serializes fences per lineage and persists
   generation before making the external token exchange. A timeout after
   the exchange is ambiguous: do not hand the old token to another node.
   Require provider-side reconciliation, or revoke and reconnect as a new
   lineage; a stale or revoked in-flight result cannot commit.

Remaining gates: trusted envelope builder and verifier, transactional store and
RPC authorization, a provider capability registry, adapter-specific import of
instance settings, two isolated nodes with a synthetic provider, and tests
covering interrupted refresh, permission changes and revocation during replay.
