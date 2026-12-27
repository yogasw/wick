# Wick Control Plane dashboard

The owner UI for the management Worker. It is a static Svelte bundle that the
management Worker serves itself (Workers static assets), so the page and the
`/v1/*` API always share one HTTPS origin. There is one build and one mode.

```sh
npm ci
npm run dev        # local UI; API calls go to the same origin
npm test           # node unit tests
npm run build      # dist/, picked up by ../worker/wrangler.toml [assets]
npm run e2e        # Playwright with mocked /v1 responses
```

Deploying is done by `../deploy.sh`, which builds this bundle first.

## Workspace navigation

- **Home** summarizes the current registry and links to device, storage and
  security screens. Home suggests pairing only when no active device is enrolled
  and the authenticated owner can create a pairing code when the build sets
  `VITE_GATE_DEVICE_ENROLLMENT=true`. Set it only when the deployed machine
  ingress supports enrollment and heartbeats and the Wick client is available.
- **Workers** is a secondary page linked from the Home card, with the current deployment roles, repository source paths, safe install guidance, and a copyable agent brief. The bottom dock remains five workspace tabs.
- **Devices** contains the registry and its separate pairing flow.
- **R2 Storage** shows that no live destination is connected. It does not
  render preset buckets, static usage figures or sample objects. Its setup guide
  explains the private storage and authority contract, actual prerequisites, and
  provides a copyable R2 implementation brief.
- **Security** distinguishes Gate's Access session from local Wick encryption
  and remote key management that is not connected here.
- **Audit log** lists recent confirmed registry events. Profile, theme and sign-out
  are grouped behind the **Account** tab at the end of the floating bottom dock.
  The five labeled workspace links stay together and the account menu opens above them.

## What the owner can do

- **Nodes**: registry metadata per node (platform, version, enrolled, last
  heartbeat, revoked), a summary (active, no heartbeat, quiet > 1 day,
  revoked), browser-local absolute times with timezone offset plus relative times.
- **Device approvals**: a collapsed device card displays an amber, textual
  Action required badge when recent owner-protected evidence identifies an
  actionable RKMS, R2 recovery, incremental backup, or recipient Join approval.
  A verified source runtime-disabled observation instead exposes the local
  opt-in instruction, and unavailable Join evidence exposes a read-only retry.
  These are distinct from actual approvals. Review buttons open the exact
  device panel, and the source card links directly to its exact recipient's
  Join section. Enable physical delta locally before its Gate passkey approval.
  An optional owner-deployed canonical Wick HTTPS origin from the authenticated
  inventory enables **Open Wick**, targeting the fixed Control Plane Manager
  route without passing credentials. Unknown origins are never guessed.
  Already approved policies, waiting devices and unchecked evidence do not
  count as approvals. The Devices dock icon shows the same amber indicator and an
  accessible count of devices needing action, on every workspace tab. A
  bounded rotating eight-device window reads at most three
  existing status endpoints concurrently, throttled per device; open panels
  report their own verified status without duplicate list polling. One initial
  summary batch supports the dock indicator; later batches run only when refreshing
  inventory on Devices (automatic active progress throttled per device). Expired evidence is not a fresh approval.
- **Pair a device**: type a device label. The browser sends one
  `POST /v1/pairings` with exactly `{label, mode: "invite"}`. The token
  includes the validated Gate device origin, exact workspace ID and one-time
  ticket. The token is shown with a five-minute
  countdown and a copy button, never persisted in the browser. Gate polls the
  owner-only invitation status by its unique ID until a verified heartbeat or
  expiration, and shows the actual enrolled device. No name-based matching. Paste it
  only into the intended Wick installation; possession permits first claim. 400, 401/403
  and 429 answers each get their own message and no ticket.
- **Revoke a node**: `POST /v1/nodes/:id/revoke` with `{}` after typing the
  exact node ID. One submit at a time; node state is read again on
  every outcome; Audit is loaded only when visited. An unconfirmed result is never retried automatically and
  never shown as success; a pending fan-out offers a manual retry that reads
  the exact revocation status first.
- **Audit**: the bounded audit history from `GET /v1/audit`.
- **Sign in** is Cloudflare Access itself: opening the dashboard hostname
  shows the Access login (with MFA). When the session expires the dashboard
  shows "Akses pemilik diperlukan" with **Masuk lagi**, a full reload that
  lets Access sign the owner in again.
- **Keluar** (log out): navigates to `/cdn-cgi/access/logout`, which ends
  the Cloudflare Access session. Disabled while a pairing or revoke is running.

Command approval and backup are not connected to this UI yet.

## Request budget

The dashboard reads on initial entry, explicit navigation/Refresh and after
an owner action. Idle Home, Devices, Audit and open approval panels do not
repeat status requests. Audit is read only when visiting/refreshing Audit.
The explicit bounded approval window rotates on each registry refresh.
Active transfer and already-approved setup status use a 30-second cadence
for up to ten minutes per active window; terminal and idle states stop.
Invitation checks remain short-lived (5 seconds waiting, 15 seconds after
an error, never beyond the one-time ticket expiry).
Single-flight reads, hidden/offline gating and exponential failure backoff
(maximum 15 minutes) avoid repeated concurrent requests. Authentication and owner mutation
checks remain fresh and uncached; no automatic approval is introduced.

Illustrative 24-hour idle browser budget for one visible Devices tab, two
devices with three configured summary endpoints each, no navigation/actions:

| Browser request | Previous polling | Manual idle |
| --- | ---: | ---: |
| Registry inventory | 720 | 1 |
| Audit | 0 | 0 |
| Device summaries | at most 1,728 | at most 6 |
| Total, excluding nested RPCs | at most 2,448 | at most 7 |

Each additional explicit inventory Refresh adds one inventory request and at
most six summary reads for these two devices. One active ten-minute window
adds at most twenty 30-second scheduled reads per participating status panel,
not inclusive of explicit actions. Hidden/offline tabs issue no automatic
reads. Other Workers, native device traffic and nested Durable Object RPCs
are not measured by this illustrative browser model. No native capture,
heartbeat, restore or sync cadence is changed. A rate-limit response slows
active polling; idle failures wait for a manual refresh.

## Read-only mode

`DASHBOARD_MODE` on the management Worker (`deploy.env`, default `manage`)
switches the owner to read-only: the Worker answers every owner write
(pairing, revoke, commands) with `403 read_only`, and `GET /v1/nodes` reports
the mode so the dashboard hides those controls and shows "Baca saja". Device
routes are not affected. Any other value fails closed with 503.

## Security model

- Cloudflare Access (owner application, MFA) protects the dashboard hostname.
  The Worker verifies the signed Access assertion and the pinned owner subject
  on every owner route; the UI never handles a token, API key or assertion.
- Requests are fixed relative paths on the same origin, `redirect: 'manual'`
  (an Access login redirect is never followed in the background),
  `cache: 'no-store'`, 512 KiB response cap and a 10 second timeout.
  Mutations also need the configured `DASHBOARD_ORIGIN`.
- Every response is validated field by field; unexpected fields are dropped,
  and any mismatch clears the view instead of showing stale or partial data.
- `public/_headers` sets a strict CSP, no framing and no referrer for the
  static files.

## Live state

A stale notice appears once the last refresh is older than five minutes, an
offline alert is shown while the browser is offline (with an automatic reload
when the connection returns), and narrow screens keep the workspace dock visible unless a text-entry
keyboard obscures the viewport.
Navigation does not animate the scroll or the dock.

## R2 destination

This deployment does not expose R2 metadata. Show a bucket link, usage, or
last sync only when a live backend reports a destination for this workspace.
Do not embed credentials or static bucket usage in browser assets.
