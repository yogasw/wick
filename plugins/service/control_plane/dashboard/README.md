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
- **Devices** contains the registry and its separate pairing flow.
- **R2 Storage** shows measured test-bucket usage, not data from paired devices. It
  does not run sync or upload live data.
- **Security** distinguishes Gate's Access session from local Wick encryption
  and remote key management that is not connected here.
- **Audit log** lists recent confirmed registry events. Profile, theme and sign-out
  are grouped behind the **Account** tab at the end of the floating bottom dock.
  The five labeled workspace links stay together and the account menu opens above them.

## What the owner can do

- **Nodes**: registry metadata per node (platform, version, enrolled, last
  heartbeat, revoked), a summary (active, no heartbeat, quiet > 1 day,
  revoked), absolute WIB plus relative times.
- **Pair a device**: type a label and the 43-character fingerprint the new
  device shows. The browser sends one `POST /v1/pairings` with exactly
  `{label, fingerprint}`. The one-time ticket is shown with a five-minute
  countdown and a copy button and is never stored in the browser. 400, 401/403
  and 429 answers each get their own message and no ticket.
- **Revoke a node**: `POST /v1/nodes/:id/revoke` with `{}` after typing the
  exact node ID. One submit at a time; node and audit data are read again on
  every outcome. An unconfirmed result is never retried automatically and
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

## R2 bucket shortcuts

Set `VITE_R2_ACCOUNT_ID`, `VITE_R2_STAGING_BUCKET`, and
`VITE_R2_IMMUTABLE_BUCKET` in `../deploy.env` (or export them before a standalone
`npm run build`). Only configured, valid bucket links appear after the registry
loads. These are direct Cloudflare console links, not public bucket URLs.
The dashboard does not check R2, enable sync, or upload any data. Never put
credentials or secrets in a `VITE_` value: these settings ship in the browser bundle.

Set `VITE_R2_TEST_SNAPSHOT_VERIFIED=true` only in a test deployment after
its synthetic SQLite upload and restore have passed. The message records that
test result; it is not live telemetry or a list of objects currently stored.

Optional `VITE_R2_BUCKET_USAGE` is a JSON map keyed by the configured bucket
name; each entry has `bytes`, `count`, and an ISO `at` timestamp. Sum the sizes
of all pages of published R2 objects when measuring. Do not put object names,
object contents, or credentials in this setting. It is deployed as a
point-in-time measurement, not live telemetry, multipart storage or billing.
