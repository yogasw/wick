# Wick Control Plane

The Control Plane service plugin pairs a Wick installation with a Gate
dashboard. Pairing and heartbeat verification are separate from encrypted
database backup, recovery and synchronization. Pairing does not grant
access to another device's database.

## Pair a device

1. Sign in to your trusted Gate dashboard. Open **Devices → Pair device**.
2. Select **Existing installation** if Wick and the Control Plane plugin are
   already available. Select **New installation** to see the official install
   commands below.
3. Select **New independent database** to pair without restoring another
   device's data. **Join existing database (empty device)** and **Merge existing databases** are not available in this version.
4. Name the device and generate a short-lived pairing token. Copy it only
   to the intended device.
5. In Wick, open **Admin → Advanced → Wick Control Plane**, paste the token,
   confirm protected storage exclusions if prompted, and select **Pair
   device**. Gate detects enrollment and the first verified heartbeat.

The token already contains the Gate device origin, workspace and a one-time
enrollment ticket. Never put it in an install command, URL, terminal
history, issue or log. It expires after five minutes.

## New installation

Install Wick using the regular [prebuilt installer](/guide/agents-only#quick-install)
or [source build](/guide/deploy-from-source). Then install the compatible
Control Plane service from Wick's plugin manager, or run
`wick-agent plugin install --expect-service control_plane control_plane` using the official catalog. If
building the service too, use the generic `plugins` command from the same
checkout. On a matching new core and plugin, verify with
`wick-agent plugin setup-status control_plane` before pairing. The install
scripts can also install one missing service through `--with-service control_plane`.
No automatic enable, update or pairing occurs.

The older one-command shortcuts still work on supported Linux installations:

::: code-group

```bash [Prebuilt (Linux)]
curl -fsSL https://yogasw.github.io/wick/install.sh | sh -s -- --with-service control_plane
```

```bash [Source (Linux)]
curl -fsSL https://yogasw.github.io/wick/deploy-from-source.sh | bash -s -- --with-service control_plane
```

:::

The compatibility flag checks the installed Wick build and Control Plane **service**
version/capability. If the service is missing, the release installer resolves it
from the official marketplace; the source installer builds it from the same
checkout. Existing service installs are **not** replaced or enabled silently.
If a package or capability is unavailable, use the matching newer source/release
or explicitly update the service, then check again:

```bash
wick-agent plugin setup-status control_plane
```

Use only a release/source ref that contains this new handoff. For low-resource
builds, first build Wick as usual and explicitly build/install the service
from the matching checkout using the separate `plugins` command in the
[deploy-from-source guide](/guide/deploy-from-source). The flag deliberately
does not expand the low-resource core build.

Installation never takes a Gate token or performs enrollment. After it
finishes, generate a **fresh** token, and use the admin page above. Alternatively,
from the same local OS user and Wick installation/data directory (never an
agent session or an installer pipeline), use the hidden terminal prompt:

```bash
wick-agent plugin setup control_plane --confirm-exclusions
```

Older Control Plane binaries without the generic local-setup protocol must be
updated first; the legacy `control-plane-*` commands were removed.

Only pass `--confirm-exclusions` if local device state and credential storage
are deliberately excluded from backup/restore. Paste the single token at the
prompt (not into argv, an environment variable, a shell history or a file).
The command reads Wick’s configured pairing paths, refuses an existing or
unconfirmed enrollment, and verifies a heartbeat. If enrollment succeeded but
heartbeat failed, inspect the Admin page instead of generating another token.
A successful pairing is not proof of recovery or logical sync readiness.

The generic installers also support other platforms, but the pairing handoff
fails closed on Termux/Android and macOS. Do not infer native pairing support
from an installed Linux-target binary on Android.

## Database recovery and joining

An independent installation starts with its own database. It does not
overwrite or read another paired installation's database. A future
join operation must identify an exact committed encrypted backup and
authorize a separate recovery artifact for the new device. A same-node
recovery receipt cannot be reused by another node.

When cross-device recovery is implemented, the intended single-token
flow will carry a signed, short-lived join authorization, not a raw recovery
key. After enrollment, authorized custody must verify the exact new device's
proof and recovery public key, prepare a recipient-bound artifact and receipt
from the approved baseline, and restore to an eligible detached destination.
An empty installation may bootstrap from the approved baseline. If both
installations already have data, merging is a distinct operation: stage
logical changes for both, preserve originals, detect conflicting edits and
reconcile only syncable datasets and settings. Device-local pairing identity,
private keys, paths and counters do not migrate. A reviewed connector-setting
mapping may carry portable credentials encrypted for the approved recipients.
Review identifies the record scope without showing values. OAuth accounts and
refresh tokens, sessions, device-local secrets and access controls stay local. Neither installation is overwritten by
another installation's SQLite snapshot. The existing database must not be
silently overwritten, and pairing alone
must not enable joining or multiwriter synchronization.

See the [Control Plane plugin source](https://github.com/yogasw/wick/tree/develop/plugins/service/control_plane)
for deployment and native protocol references.
