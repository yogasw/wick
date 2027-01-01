# Offline restore boundary (not activation)

The archive coordinator reads only the current ciphertext matching the
signed receiver, workspace, dataset, source, generation and digest. The
install path requires separate authorization for the exact destination and
trusted SQLite schema catalog digest; permission to publish or download is
not sufficient. Run the authorization check again immediately before link.

The installer authenticates the envelope and verifies the image on dedicated
encrypted-swap/no-swap Linux tmpfs before writing to disk. Verification
compares the entire catalog and checks SQLite integrity and foreign keys. It
publishes a mode-0600 file without replacing any path, inside a new mode-0700
directory under a trusted, isolated operator directory. The caller must
prevent concurrent access, provision protected/encrypted storage, and handle
power loss or reported cleanup failures. No process starts Wick or enables
a connector. The restored database file itself is unsealed on the destination
filesystem; protect unencrypted fields and metadata with storage controls.

An authorization or archive change can race the irreversible publication
step after the final authorization check. Do not interpret an offline copy
as permission to activate the application. Wick version/schema compatibility,
deployment key binding and a separate activation/revocation design remain
required; a structural digest is not proof that credential values decrypt.
