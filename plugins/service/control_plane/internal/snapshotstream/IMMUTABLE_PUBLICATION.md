# v2 immutable publication

The data codec remains v2. The grant signature domain is v3 because it now
signs the exact canonical storage reference and expected previous generation
in addition to the codec format, sender/receiver scope, digest, size, generation
and key epoch. The generation must advance by exactly one and start at one.
Unscoped legacy signatures cannot be relied on for an immutable object.

Only a canonical committed namespace reference is accepted. A private
`wick-snapshot-stream-stage/v2/` multipart attempt key is **never** evidence
of durable retention and cannot be signed or published. The trusted opener
must use the exact storage reference, independently enforce that it points to
an immutable retained object (no staging TTL, no overwrite), bound read time
and verify current authority. The local index rehashes the entire returned
object, rechecks the grant and authority, and performs the receiver-scoped CAS.
The verified checkpoint survives if migrated on correctly provisioned
durable storage excluded from rollback/restore.

This seam intentionally does not implement promotion or object-store access.
In particular, a namespace string is not provider immutability. Before enabling
remote publication, implement separately authorized promotion/read-back,
retention checks, access fencing and orphan handling. Provider auth and local
CAS remain separate transactions. Do not wire this to existing live v1 paths.
