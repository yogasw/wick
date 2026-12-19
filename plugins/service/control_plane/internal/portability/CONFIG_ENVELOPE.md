# Authenticated configuration transfer envelope

Seal only a plan produced by the scoped rewrap boundary. Use a fresh or
appropriately rotation-limited 32-byte transfer-only key, not a Wick vault key.
The envelope authenticates the actor, source and target connector identities
(including owners and nodes), workspace, grant epoch and exact field set.
The receiver derives these independently from verified delivery metadata and
rechecks current ACL and revocation through a trusted authority before opening.
The output is still destination-vault ciphertext and must not be logged.

This is not key distribution, replay protection, a destination transaction, or
a production ACL implementation. Never accept caller-supplied scope as the
authority, and use a durable replay fence and atomic permission revalidation
when adding an importer.
