# Encrypted private SQLite delta pilot

`RunNext` can use `DeltaCodec.EncryptedPublisher` with a dedicated,
separately provisioned AES-256-GCM key, a durable local prepared-object
spool, a trusted receiver P-256 receipt key, and a reviewed private transport.
The envelope binds the exact workspace/source/receiver/data table/owner,
allowlist, baseline digest and generation, key epoch, sequence, and opaque
request identifier as associated data. It never places the outbox plaintext
digest in the wire manifest or object key, and never uses a baseline route
or snapshot object format.

The spool must atomically persist exact sealed bytes before the first
network submission and return those bytes across retries and restarts.
The transport must only conditionally create the private opaque write-once
object, never overwrite it, and reconcile ambiguous publication without
sending a second object. A receipt is valid only if its signature binds the
exact manifest and ciphertext digest. The local source acknowledges its
pending batch using its original plaintext digest, which stays local.

`ApplyEncryptedDetached` authenticates/decrypts the envelope and applies it to
the existing isolated replay database. It signs only after successful durable
detached application and policy recheck, never for a stage or bare object PUT.
Authorization and receipt storage still require a trusted deployed service;
the function does not provide a transaction across remote systems.

These are opt-in, synthetic integration seams. There is no production
prepared-object spool, private network binding, key distribution, automatic
migration, live merge, full snapshot fallback, R2 mutation, or deployment.
The test's synthetic SQLite spool and mock write-once store are not production
implementations.
