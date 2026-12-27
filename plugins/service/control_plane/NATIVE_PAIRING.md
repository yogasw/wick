# Native device pairing (Linux, opt-in; not Android)

## In Wick Admin

See the [public Control Plane setup guide](https://yogasw.github.io/wick/plugins/control-plane.html) for Gate-first pairing and installation choices.

Install the service and use **Admin → Advanced → Wick Control Plane**.
The page uses the same protected device files and proof-bound protocol as the
standalone CLI below. It requires an authenticated Wick admin, HTTPS and an
exact same-origin POST. Tickets are never accepted in URLs or saved in settings.

- On a new installation, leave both storage overrides empty to prepare the
  default private state under `~/.local/state/wick-control-plane/device` and
  separate credential file under `~/.config/wick-control-plane/device-key`.
  Verify both locations are excluded from backups/restores before confirming
  Pair device. Provisioning requires owned canonical non-writable-by-others parents
  on persistent storage, and never overwrites existing material.
- For an already prepared device, configure both service settings
  `pairing_state_dir` and `pairing_credential_file` with the existing paths
  (not the credential contents). Do not regenerate, copy, or restore them.
- Generate a one-time token at the trusted Gate and paste it into Wick.
  Enrollment automatically verifies the first heartbeat using the local Wick
  Host API version; `pairing_wick_version` is an optional override. `pairing_heartbeat=true` enables one heartbeat every three minutes from
  the service; leave off if another supervisor owns the same identity.
  The service process retries only heartbeat, never enrollment, and reports
  the last heartbeat verified during its current process. If state, counter
  or enrollment is damaged, revoke/recover rather than automatically reset.
  When the deployed Gate supports the optional authenticated outbound wake
  socket, a verified idle heartbeat and no-pending source discovery may
  stretch to ten minutes. The
  native listener acknowledges a validated revision only after scheduling
  coalesced signed catch-up; duplicate retries are acknowledged without
  repeated discovery. This acknowledgement is not a receipt or approval. A
  disconnected node retains the short heartbeat and source-discovery fallback;
  a pending capture, proof or accepted job also retains its short cadence.
  The socket carries only a revision hint, never authorization or commands. New revisions, reconnect and disconnect trigger coalesced signed
  catch-up; active work and the disconnected fallback retain the short cadence.
  Automatic owner discovery waits up to 15 minutes when no active approval is
  present. Only terminal or verified restore metadata may stretch to 30 minutes
  on a connected wake socket. Physical sync rechecks after 30 minutes when unchanged and five
  minutes after a verified publish; active staged transfers keep their short
  retry cadence. These are scheduling limits, not reusable authorization: every
  actual action still verifies current proof, policy, provider and revocation.
  The existing manual native `sync-status` / `sync-supervisor` command remains
  available for an authorized local check/cycle, without changing enrollment.
- R2 sync, KMS and data sharing remain inactive.

## Standalone CLI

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

## Resume an interrupted Join (keep the paired device)

If Gate shows **Recovery authorization expired** for an enrolled logical
Join, update the source Wick Control Plane service to a version supporting
Resume Join, and ensure its automatic heartbeat is enabled. In Gate's
Devices card, select **Resume Join** and approve the exact existing scope
with your passkey. This refreshes only the private recovery-possession
challenge for the original signed source receipt and the same recipient
recovery key. It does not generate a pairing token, change the device
identity, replace recovery keys, reset proof counters or grant data access.
An already verified possession is not reset. Both Wick instances retry
using their existing supervisors.

The recipient reads its current Join status and polls an existing possession
challenge before attempting another full same-key registration. Successful
reconciliation uses the normal three-minute interval. A failed reconciliation
retries after one minute, then two, then three for repeated failures, and
honors a longer Gate Retry-After. A verified wake may accelerate the same
scope, but does not reset consecutive failures or establish owner approval.
A new exact enrolled scope/ticket resets that local timing budget.

The **Join**, **Mapping**, and **Data match** statuses are distinct. Initial
catalog overlap compares stable record IDs reported by the two devices;
it does not prove that applications have imported or reconciled data. Gate
shows **Not verified** for data match until there is actual data equality
evidence. Review and approve the exact mapping scope for each participant
before enabling native logical sync.
