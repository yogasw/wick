# Dashboard Wick Control Plane

Prototipe Svelte tanpa koneksi backend. Seluruh data adalah fixture dan semua
tindakan hanya berlaku dalam satu sesi browser, tanpa penyimpanan atau API.

```sh
npm ci
npm run dev
npm test
npm run build
npx playwright install chromium
npm run e2e
```

Tersedia sembilan tampilan: Ringkasan, Node, Persetujuan, Sinkronisasi, Data
bersama, Enkripsi, Connector, Backup, dan Audit. Pada layar kecil navigasi utama
pindah ke bawah. Pilih tema sistem, terang, atau gelap dari toolbar.
Untuk latihan, coba pairing, persetujuan unlock, perbandingan konflik, empat
mode pemilih dataset, dan restore. Matikan kotak **Koneksi simulasi** untuk
menguji kondisi offline. Pengukuran ukuran adalah nilai sintetis sebelum
enkripsi; pratinjau belum memakai database atau kontrak API Wick.

Aktivasi R2, grant node, persetujuan nyata, restore produksi, dan konfigurasi
enkripsi belum tersedia di prototipe ini.

## Registry owner read-only staging build

The default is the demo. Build a separate static bundle for the owner UI:

```sh
VITE_MANAGEMENT_MODE=owner-readonly npm run build
```

Use the dashboard hostname and ingress configured in
[the management Worker guide](../worker/README.md). Serve the bundle and route
`GET /v1/nodes` and `GET /v1/audit` to that Worker on the **same** HTTPS
origin. Protect the UI and both API paths with the owner Cloudflare Access
application (MFA). The management Worker still verifies the injected signed
Access assertion and pinned human subject; the UI does not authenticate a
user by looking at email, JavaScript configuration, or headers it constructs.

The mode is selected at build time, not by a query parameter; owner mode
does not fall back to fixtures when denied. The client only sends those two
same-origin GETs, never follows a background login redirect, and neither
collects nor persists credentials. Each response is capped at 512 KiB and each
refresh at 10 seconds. Treat an Access expiry as requiring a
navigation through the protected dashboard URL before retrying.

Owner mode displays registry metadata and the bounded audit history, not
live reachability, unlocked state, R2, or sync status. Write actions are
deliberately absent. Tests exercise the actual Worker handler with synthetic
RSA-signed Access assertions, plus browser tests with local API responses.
This does not demonstrate the deployed Cloudflare ingress or MFA flow.

## Opt-in owner node revocation

Use `VITE_MANAGEMENT_MODE=owner-management npm run build` only when staging
the guarded node revoke control. `owner-readonly` stays read-only. No change
to configuration or routes is made by a build.

In addition to the two GETs, this mode only permits an explicit owner action:
`POST /v1/nodes/:id/revoke`, with a JSON empty object, on the same origin. The
browser supplies its normal Origin and Access cookies; the Worker verifies the
signed Access owner assertion and the configured dashboard Origin. Never use
a service token in the browser. The confirmation requires the exact node ID
and describes the invalidated credential and deleted queued work. The UI
blocks another submit while pending, checks that a response acknowledges the
same node, and reads fresh node and audit data on either outcome. If the
outcome is unconfirmed, the dashboard does not automatically retry and does
not show success. Pairing, other mutations and deployment are out of scope.
