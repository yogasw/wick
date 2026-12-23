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

Use the regular [Wick prebuilt installer](/guide/agents-only#quick-install)
or [build from source](/guide/deploy-from-source).

::: code-group

```bash [Prebuilt (Linux / macOS)]
curl -fsSL https://yogasw.github.io/wick/install.sh | sh
```

```bash [Source (Linux / macOS)]
curl -fsSL https://yogasw.github.io/wick/deploy-from-source.sh | bash
```

:::

For other installation platforms, see the linked installer documentation.
These commands install Wick itself. The installed build must include
support for the Control Plane service plugin and the plugin must be
installed and enabled. Native Control Plane pairing is currently supported
on Linux; the generic installer supports other platforms, but their
Control Plane pairing support is not implied.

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
private keys, paths and counters do not migrate. Credential material needs
recipient-specific key protection. Neither installation is overwritten by
another installation's SQLite snapshot. The existing database must not be
silently overwritten, and pairing alone
must not enable joining or multiwriter synchronization.

See the [Control Plane plugin source](https://github.com/yogasw/wick/tree/develop/plugins/service/control_plane)
for deployment and native protocol references.
