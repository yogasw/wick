# Native device pairing (Linux, opt-in; not Android)

Run the installed control_plane binary from a trusted local shell on the
target Wick host. This is separate from plugin startup. It contacts only the
provisioned device endpoint for proof-bound enrollment and heartbeat. It
does not execute commands, fetch configuration, unlock keys remotely, or
sync/write any Wick application data.

## Provision the host

- Use the device HTTPS origin, not the browser dashboard URL. It must share
  the registry and workspace with the authenticated owner dashboard. Only
  expose enrollment and proof-required heartbeat on that device ingress.
- Create a dedicated owned 0700 state directory on trusted, persistent local
  storage. Do not copy, sync, restore, duplicate, or roll that directory back.
  Keep it outside the Wick application DB and backup roots.
- Provision one dedicated randomly generated 32-byte binary credential (no
  newline) via your protected local credential manager. Its file must be
  owned by the service account, regular, single-link, readable only by that
  account, and outside the state directory. Do not use an app password, node
  token, dataset key, or default value. Do not put its contents in argv,
  environment variables, code, or config. Protect this file separately from the
  encrypted state, and make the same credential available on restart.
- State and credential paths must be absolute, canonical and in trusted
  parent directories. The native command uses system TLS roots. Do not
  point it at a device host you did not independently provision.

## Enroll once, then supervise heartbeat

1. Run `control_plane node prepare -state /path/to/private-state -credential
   /path/to/protected-credential -origin https://device.example -workspace
   actual-workspace`. To display the existing fingerprint again, use
   `control_plane node fingerprint` with the same state and credential paths. Verify the printed public fingerprint out of band and
   generate a matching code from the authenticated owner dashboard.
2. Run `control_plane node enroll -state /path/to/private-state -credential
   /path/to/protected-credential`. Enter the code at its hidden local
   terminal prompt. The command never takes a ticket flag. A ticket attempt
   is recorded before sending and never automatically retried.
3. Run `control_plane node heartbeat -state /path/to/private-state -credential
   /path/to/protected-credential -version actual-build-version -interval
   1m` from your service supervisor. Omit interval for a single check. A
   confirmed heartbeat reports the existing node ID. After restart the
   command reopens the protected identity and session and uses the original
   durable sequence. The heartbeat runner stops if a request is not confirmed;
   any supervisor retry starts the heartbeat command, not enrollment. Set up
   the host supervisor explicitly for startup and backoff/retry. This is not
   started by the existing Wick service or the plugin process.

The credential protects separate device-key and session-token encryption
keys. The private signing key and returned bearer are never stored in
plaintext or logged. The counter DB itself contains only non-secret sequence
state. Kernel ownership and permissions do not protect against compromise of
the service account or its credential manager.

If the enrollment result is ambiguous, inspect the owner registry and
revoke the device if present; use a new state directory and fresh ticket.
If the credential, state, or original counter is lost, revoke and re-enroll
instead of re-creating a counter for the same identity. Do not reuse or
restore a copied directory on another node. A node is not online until its
proof-bound heartbeat is actually confirmed.
