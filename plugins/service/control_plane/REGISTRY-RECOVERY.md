# Gate registry backup and recovery

The Gate owner UI and machine ingress must target the **same** SQLite Durable
Object namespace and the same `WORKSPACE_ID`. The object name is the workspace
ID. Keep the existing namespace on Worker upgrades; a new namespace or
workspace ID starts an empty registry. Do not use a Kilo database, an R2 bucket,
or frontend config as registry storage.

## Before a registry upgrade

1. Record the active Worker version, the registry namespace ID, the workspace
   ID and the time of the last observed owner/device activity through trusted
   operational channels. Never put customer credentials in release logs.
2. From an operator-managed host, export the existing registry to an encrypted
   backup. Use an account-scoped read token that permits Durable Object export
   (prefer Workers Metadata Read-Only) and store the token in an operator-owned
   file with mode 0600. Provision a verified RSA recovery certificate (3072
   bits or stronger recommended); keep its private key in separate offline
   custody. Never upload the key to Gate or use a device/KMS key as the
   recovery key. Python 3 and OpenSSL 3 are needed on a Unix operator host.
3. Copy the encrypted backup to separate private backup storage. If that is
   R2, use a separate backup bucket or role with its own retention and access
   rules; never the device snapshot prefix. Verify that the backup is readable
   and that the recovery key is available to the intended operators.

Example (values from the operator's own deployment; no defaults):

```sh
python3 tools/registry-backup.py \
  --account "$CF_ACCOUNT_ID" \
  --namespace "$REGISTRY_NAMESPACE_ID" \
  --workspace "$WORKSPACE_ID" \
  --token-file "$CF_EXPORT_TOKEN_FILE" \
  --recipient "$REGISTRY_RECOVERY_CERT" \
  --fingerprint "$REGISTRY_RECOVERY_CERT_SHA256" \
  --output "$PRIVATE_BACKUP_DIR/registry-before-upgrade.cms"
```

The fingerprint is the SHA-256 of the DER certificate (hex without colons);
confirm it independently against the recovery operator's value. The command
uses Cloudflare's read-only [registry export endpoint][export], rejects partial
exports, requires the SQLite database, WAL and recovery bookmark, and
encrypts the compressed export with OpenSSL CMS AES-GCM and the pinned
RSA-OAEP recipient. The unencrypted archive is not written to disk. Existing
backups are never overwritten. Exports are capped at 64 MiB; exceeding that
limit means the upgrade should wait for a separately reviewed backup method.
This tool never restores a registry or writes to Cloudflare.

## Recovery

- A release rollback should target the previous Worker version with the
  existing namespace and workspace. It is not a database rollback.
- If registry data was corrupted, suspend device ingress before any recovery.
  Cloudflare [PITR][pitr] can restore an SQLite Durable Object within its
  documented 30-day window. Confirm the intended object and time independently
  before starting. Do not use an earlier replica while devices can authenticate.
- Verify export decryption and ZIP integrity in a restricted, isolated
  directory. Treat plaintext as untrusted until OpenSSL returns success. Never
  install the archive directly over a live Durable Object; preserve the DB and
  WAL together for inspection.
- A historical registry can contain device authorizations that were later
  revoked and older replay counters. Reconcile all revocations and outstanding
  grants against an independent record, invalidate old enrollment codes, and
  re-enroll devices if their authorization/replay continuity cannot be proven.
  Keep ingress closed if continuity cannot be established. Reopen only after a
  real signed heartbeat for the intended device and the owner-view checks pass.
- Recovery of Gate does not restore device private keys, the Wick database,
  R2 objects, or a device's local heartbeat sequence. Recover those separately;
  never reset a local sequence while reusing the same pairing.

Local verification, with synthetic data and a disposable recipient only:

```sh
cd tools
python3 -m unittest -v test_registry_backup
```

[export]: https://developers.cloudflare.com/api/durable-objects/namespaces/methods/export/
[pitr]: https://developers.cloudflare.com/durable-objects/api/sqlite-storage-api/#pitr-point-in-time-recovery-api
