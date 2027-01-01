# Isolated action-bound owner intent (N-06)

This package verifies the narrow, registered-credential ES256 subset of the
[W3C WebAuthn Level 3 authentication assertion algorithm](https://www.w3.org/TR/webauthn-3/#sctn-verifying-assertion).
It adds no HTTP endpoint, trust provisioning, browser UI, Registry command
access, or live execution. The existing mailbox signer and Go dispatcher do
not call it. A returned claim is local audit metadata, not a transferable
approval receipt or permission to execute anything.

The approval authority must be operated separately from Registry. A caller
must authenticate the account and subject on that authority's independent
surface, verify the pinned mailbox signature, and display the exact action to
the owner before calling Issue. Never take identity or registration from a
Registry request/body or download the verification key from a command. The
authority starts with one pinned existing public key, opaque credential ID
and user handle. Database configuration pin binds those to the pinned
account, subject, workspace, exact HTTPS origin and same-host DNS RP ID.
Rotating owner, credential, RP or workspace requires separate provisioning
and deliberately retiring the old approval authority and its outstanding
challenges. This package does not support credential enrollment, recovery,
revocation, or routing.

- Challenge is 32 bytes (canonical base64url on the wire). It binds fresh
  randomness and a domain-separated SHA-256 digest of the owner/account and
  full v2 action: workspace, node, ID, kind, connector, revision, timestamps,
  order. A prompt lifetime is at most 60 seconds and never exceeds the
  command expiry. Changing the proposed order requires a fresh approval.
- Browser must request user verification as required, use a registered
  discoverable ES256/P-256 hardware credential that returns the user handle,
  and pass the exact original clientDataJSON (not reconstructed JSON).
  Validation requires the pinned type/challenge/origin, the matching RP ID
  hash, UP and UV, registered credential and user handle, and an ASN.1 DER
  ES256 signature over authenticatorData plus SHA-256(clientDataJSON).
  It rejects embedded/cross-origin requests, extensions, unknown/duplicate
  clientData fields, malformed encodings, padded/noncanonical challenge IDs
  and values, and backup-eligible/synced credentials. This deliberately
  limited profile does not claim compatibility with all WebAuthn clients.
- Claims use a dedicated on-disk SQLite file with FULL or EXTRA synchronous
  persistent journaling, outside any sync/backup/rollback path and with
  independently managed filesystem permissions. One transaction binds
  challenge ID and both digests, allows one successful claim per exact action
  while current, and advances the credential counter if supported. For
  authenticators that emit zero throughout, the durable one-use challenge and
  action fences remain; no clone detection is claimed. Configure a busy
  timeout on each connection; storage errors are not permissions. This is not
  a distributed fence. Do not copy this database between independent replicas
  or downgrade the pinned configuration. Pending/claimed rows are bounded
  and expire; never log assertion bytes or persist credentials in runbooks.
- Success returns only claim ID, binding digest, owner identity and time.
  No approval token is emitted. Local returns do not resolve failures after
  commit or produce a durable application outcome. A live system still needs
  trusted claim/receipt issuance and verification at dispatch, a transactional
  local command/effect fence, independent authority provisioning, negative
  real browser/hardware tests, and an explicit production enablement decision.

Run the synthetic tests (no platform credential, browser identity,
network service, or production state):

```bash
go test -race -count=1 ./plugins/service/control_plane/internal/commandintent
```

A spent action stays fenced until the signed action expires, even if its
shorter WebAuthn challenge has expired or the authority was reopened. The
SQLite pin row also stores a last observed time for successful operations;
an older wall-clock observation fails closed instead of reviving a previously
expired intent. Trusted storage, clock provisioning and independent owner
authentication remain required.

## Isolated durable approval receipt

The opt-in `ReceiptAuthority` signs a short-lived domain-separated receipt
only inside the same transaction as verified WebAuthn claim and signature
counter. No output is returned until commit; a lost response can be read
back only for the authenticated owner, exact action and still-valid ID.
Provision a distinct receipt signing key on the independent approval host
and pin its public key at the receiver out of band. The signing key cannot
be replaced through the existing authority database. Use trusted clocks and
keep the authority database out of snapshots and rollback paths.

A valid receipt is not an execution authorization on its own. There is no
production endpoint, provisioned passkey registry, node-eligibility wiring,
key rotation, revocation channel, or dispatcher integration here. A future
receiver must recheck current owner/local policy and consume a pinned,
action-matching receipt with the local effect in the same transaction. Do
not use the public-field `Claim` or any caller-supplied key as proof.
