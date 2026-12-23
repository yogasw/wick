# Native private recovery envelope transport

The enrolled session adapter pins the existing trusted HTTPS origin, TLS
roots and persistent proof sequence. It derives only
`/v1/key-envelopes/store_key_envelope` (PUT opaque ciphertext) and
`/v1/key-envelopes/read_key_envelope` (POST empty body). Headers
`Wick-Key-Intent` and `Wick-Key-Credential` contain ephemeral base64url
canonical intent and existing enrolled credential. The intent signs exactly
the action, workspace, actor, purpose (snapshot or delta), dataset, sender,
receiver, key ID, epoch, approved recovery public fingerprint and exact
opaque envelope SHA-256. Store requires actor=sender; read requires
actor=receiver. A single enrolled device can be both, using a separately
protected recovery private key. No new credential type or redirect is used.

The sender first constructs the hybrid recipient-wrapped keyset or separately
purpose-bound delta key with the existing wrap helpers. It durably retains
those opaque bytes locally to obtain independent owner approval of their
digest, scope and recovery public-key SHA-256 fingerprint. The transport
never generates a key, reseals, mutates authorization, or infers owner policy.
A publish accepts only the exact independently approved SHA-256 and bounded
1-16 KiB opaque ciphertext. An uncertain result must retain and retry those
same bytes and request a fresh enrolled proof. A committed acknowledgement
must echo the precise digest and stored=true (created may be false).

Read verifies exact binary media type, advertised length and SHA-256 before
returning ciphertext to the purpose-specific authenticated recovery helper.
Only the private authority's authenticated 404 with exact
`Wick-Key-Status: absent` distinguishes authorized durable absence; denial,
ordinary 404, outage and revocation fail closed. Even authenticated absence
does not authorize generating or uploading a replacement key. No raw key,
recovery private key, bearer, policy signature or source data is persisted
by this transport; integration owns protected ciphertext retention and
policy. A storage acknowledgement is not native readiness or proof of restore.

The real loopback TLS fixture uses synthetic hybrid keys and an enrolled
device proof with persistent sequence DB. It verifies exact purpose/scope
proofs, same-device sender and recipient, ambiguous committed store retry,
both independent purpose wraps, tampered response rejection and redirect
denial. No live worker/bucket/key provisioning or activation is performed.
