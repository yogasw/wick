# Opt-in configuration quarantine

This SQLite adapter stages a verified config envelope in a fixed quarantine
table, separate from active Wick settings. Setup and each staging request are
disabled by default at the caller boundary. No activation, export, or
connector execution is implemented.

Pass the expected scope from authenticated local request metadata. The ACL
hook must read authoritative current grants and revocation in the same SQLite
transaction, not a remote cache or the envelope itself. In that transaction,
a unique fence on the complete canonical binding and grant epoch records one
verified ciphertext. Exact retries are idempotent and still recheck ACL;
a different ciphertext for the same binding and epoch is rejected. Retain
replay rows independently of any future data cleanup.

Only the original authenticated transfer ciphertext is persisted. Neither
opened field metadata nor destination-vault tokens are stored separately. Do not expose
payloads in logs or follow this adapter with automatic activation. An eventual
activation flow must require explicit approval, verify the exact destination
instance and keys, and recheck revocation before changing live settings.
