# Management node client

This package handles the node side of the management Worker v1 protocol. It
does not own the dashboard login, issue owner-side pairing tickets, run
commands, enable remote KMS or upload data.

1. Provision the expected workspace and HTTPS origin from a trusted source.
   Generate the device ECDSA P-256 key locally. Compare the RFC 7638 public-key
   fingerprint out of band with the owner before a pairing ticket is issued.
2. Use the one-time ticket with `Client.Enroll`. The endpoint validates the
   fingerprint and proof over the exact workspace, ticket and platform. Never
   retry enrollment automatically after an ambiguous response; verify the
   registry and request a replacement ticket as appropriate.
3. Supply a `SequenceAllocator` that atomically reserves a positive sequence
   and commits it durably before returning. Bind it to the workspace and node
   ID. Keep one active process per enrollment. A failed HTTPS request can have
   reached the server; retries must allocate a fresh sequence.
4. Call `Session.Heartbeat` using the returned session; redirects and
   response-derived endpoints are never used. Do not serialize plaintext
   secrets or include them in diagnostics.
5. Optional restart path: obtain a dedicated random 256-bit sealing key from
   a trusted OS key store and use `SealSession` to produce ciphertext. If a
   runner implements persistence, write it atomically to private local
   storage excluded from backup/restore/sync. Restore only with an independently
   pinned origin, workspace, node ID, platform, and device fingerprint via
   `ResumeSession`. Reuse the original durable counter and verify online
   before any later operation. Revoke and re-enroll if the counter is lost.

The package provides the envelope codec, not a keystore, file provisioning,
or a restart service. It does not persist the private device key, or prove
knowledge of it during resume. The Worker still validates the node bearer
and sequence. A TLS fixture covers enrollment, protected resume, fresh
sequence on retry, response bounds, secret-safe errors, and redirect
refusal. It does not prove internet staging or Cloudflare Access deployment.

`Session.Poll` uses the same durable sequence allocator and verifies P-256
signatures against the owner-provisioned pinned command signing key. It rejects
expired, unknown, cross-node, duplicate-in-batch, or otherwise invalid
proposals. It does not apply, acknowledge, or deduplicate commands across
polls and restarts. An eventual executor needs a durable replay fence and
a policy/permission check immediately before applying any change.

## Owner-bound dispatch (isolated SQLite only)

`OpenOwnerTransactionalDispatch` pins the expected owner and independent
receipt verification key alongside an already pinned mailbox key. Callers
must obtain the receipt from the separately authenticated approval authority.
The legacy opt-in guard refuses to run on an owner-pinned node database.
The owner-bound guard verifies the exact action before accepting a receipt,
then commits consumption, local effect, order and ACK outcome together.
An exact retry returns its prior outcome without a second local effect.
A failure in a local mutation rolls the receipt consumption back. Keep the
approval and node DBs outside restore/sync, and never reuse lineage identities
or copy a protected DB to duplicate nodes. Protect the local clock and DB.

This is not connected to the Wick runner, connector side effects, or remote
unlock. The local policy authorization callback remains mandatory. Provisioned
owner authentication, passkey enrollment, current entitlement/revocation,
receipt delivery over the independent trusted path, and any external effect
still require separate integration and end-to-end tests before enabling it.
