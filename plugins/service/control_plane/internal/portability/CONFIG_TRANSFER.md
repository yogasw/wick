# CP-01: synthetic ordinary-connector rewrap boundary

`ProjectAndRewrapConfig` accepts an authorized, exact source/destination
instance and owner mapping. It checks grant epoch, expiry and the explicit
field list, confirms the source connector ID/type/creator against SQLite,
rejects custom connectors, and reads only the named rows from the exact
`connector:<source-instance-id>` owner. It accepts only secret-flagged,
authenticated Wick master-vault tokens before rewrapping them to the
target vault. It never returns plaintext, a partial result or a raw
vendor/crypto error; it makes no database writes.

The synthetic test uses two independently provisioned Wick PQ/master
vaults. Each node can open only its own ciphertext; the target opens the
rewrapped test value. The test authorizer substitutes for the concrete Wick
ACL service, which is not integrated here. No route or runtime wiring is
included. Ordinary instance configs are not per-user OAuth account tokens.
Legacy instances without a verified creator, custom connector definitions,
disabled vaults and untagged or plaintext config rows fail closed.

A real orchestrator must derive the identity mapping and permissions from
authenticated tenant/connector ACLs, verify the destination node and its
vault binding separately (a different ciphertext does not establish a
different vault), and bind identity, ownership, field name, ciphertext and
grant epoch in an authenticated
channel or transfer envelope. It must recheck revocation immediately before
committing under the destination connector owner. The supplied vaults are
trusted process capabilities; never collect two nodes' private keys in a
coordinator. Go strings used by Wick's existing master-vault service cannot
provide a reliable post-use memory erase guarantee. No claim is made that this
single-process boundary implements a production distributed transfer.

### Separate-device secret field transport pilot

`remote_config.go` removes the requirement for a single process to hold both
vault handles. With an independently authorized exact ordinary connector,
field set, stable transfer revision, grant epoch and recovery fingerprint,
the source reads only scoped encrypted config rows and decrypts in trusted
memory. Each field is immediately HPKE-sealed to the destination's approved
X-Wing ML-KEM-768/X25519 public key. The target verifies the same scope and
current grant, opens using its own private recovery key, and rewraps under its
existing local Wick vault. The output is a staged destination ciphertext plan,
not a live write. No source/target vault key, raw credential, or arbitrary
SQLite row is transferred. Scope includes source and target owners and IDs;
custom connectors and non-secret rows remain excluded by this pilot.

The isolated test uses two independently initialized real Wick encryption
services and a synthetic credential, confirms destination-only vault rewrap,
rejects wrong recipient, wrong revision, tamper and revocation, and verifies
source row unchanged. Real provider capability classification, authenticated
transport, durable replay and conflict transaction, credential import and
OAuth refresh fencing remain separate required integrations; do not enable
live credential sync with this utility alone.
