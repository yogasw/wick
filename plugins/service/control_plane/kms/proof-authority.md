# Unbound KMS proof authority contract

The composition does not export HTTP or Worker RPC operations. An optional
private host can construct it only with an authoritative provider; no default
provider exists. It accepts an opaque authenticated device session and an
exact exchange plus proof. Node identity, KMS approval pin, P-256 public JWK,
epoch, owner-session status and MFA evidence come from that provider, not
the device. No key bytes are unsealed or sent.

The provider contract is deliberately split:

- inspectExchange authenticates the device session, finds its current
  enrollment and matching active exact exchange, and returns a witness with
  owner-MFA decision provenance.
- consumeIfCurrent must check and consume that same witness atomically,
  tying it to the device session, active enrolled epoch, exact exchange and
  same active owner MFA session. A revocation or change invalidates it.
  It is not safe to replace this with a liveness request followed by a
  separately committed KMS write.

The existing management enrolled-sync private route returns workspace and
node ID only. Its liveness probe is not this provider. No runtime hookup is
supplied pending genuine owner MFA, authoritative enrolled signer/epoch, and
the joint-consumption authority. The unit test uses synthetic inputs and an
in-memory authority; it does not qualify a cross-service backend.
