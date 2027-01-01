# Secure Exchange

One fixed Wick connector. Installing and enabling it seeds a single instance.
Wick exposes the operations through the normal connector discovery and
`wick_execute` flow. There is no Tools tile, host schema migration or
additional plugin to install.

## Automatic Wick mount

Install or upgrade this connector on a Wick host with connector HTTP support.
In Plugins → Host access, an admin must allow `http.mount` for private pages.
Additionally allow `http.mount.public` for recipient links and temporary API keys.
Both are off by default. Approve individual method/path entries as well.
For private transfers include the session page, JS, CSS and browser API.
For recipients include GET /open, its two assets and POST /public.
New endpoints start blocked even after a plugin update. Grants persist across remounts and can be revoked.
Default tags are Connector and Platform. Check existing instance tags when
upgrading because Wick preserves prior assignments, including System.
Leave Origin blank and set Wick's public HTTPS URL. Create an exchange
using the authenticated connector operation, then follow its receipt. The
web page cannot create exchanges. It only acts on existing receipts. The host checks
the current plugin, connector type, instance and route on each request.
After hot reload, disabling, enabling or replacing the plugin requires no
Wick restart. Existing ingress login policies still apply to recipient links.
Use the matching CLI with EXCHANGE_URL=https://wick.example.org/c/secure_exchange.
Allow 51 MiB request bodies and disable caching and request body logging.

## Optional standalone endpoint for older hosts

Connector workers can sleep or restart between calls. To keep links reachable,
supervise the **same installed binary** in web mode independently of the
connector pool. Run it as the Wick OS user, using the same persistent plugin
data directory. Installation alone does not publish a port.

```sh
./secure_exchange --web --origin https://share.example.org \
  --wick https://wick.example.org --listen 127.0.0.1:9462
```

- Use a dedicated HTTPS origin you control. Reverse proxy only
  `/exchange/` to that loopback listener, preserving the path. Allow at
  least 51 MB requests. Disable request buffering to disk, caching and
  logging of headers, query strings and bodies. Protect both origins.
- Use the trusted Wick origin for OAuth registration, PKCE and identity
  verification through `wick_me`. No OAuth client secret is needed. Browser
  sessions expire after 15 minutes or a web process restart. The plugin
  checks identity at sign-in, so account revocation can take up to that long
  to reach an existing browser session. Any approved user of that Wick
  can sign in to this web origin. Restrict ingress if necessary.
- On older hosts web mode records the origin. On mount-capable hosts set Origin explicitly for standalone mode. For a nonstandard installation,
  set `WICK_PLUGIN_DATA_DIR` to the same private absolute directory in both
  processes. The optional Origin setting overrides the recorded URL.
- Stop the web process and remove the reverse proxy when uninstalling.

## Exchange a file or secret

Use `create` with `direction`, optional `ttl` and optional boolean `repeat`.
An authenticated MCP caller receives the browser link and a `transfer`
object for terminal transfers. The object contains the API URL, action and
one-transfer key. `status` shows readiness and does not return the key.
Send file contents and custom passwords directly to the transfer API.

The transfer receipt includes `transfer.request`: exact HTTP method, header
names with receipt ID, action, key placeholder, filename placeholder (for
send), body rules, expected status, and a matching CLI example. Use
`transfer.url` exactly, not the browser link. For a mounted Wick URL, send
**POST /c/secure_exchange/public** with:

| Header | Value |
| --- | --- |
| X-Connector-Exchange-ID | receipt.id |
| X-Connector-Exchange-Action | send (upload) or take (receive) |
| X-Connector-Exchange-Key | transfer.key (temporary, do not log) |
| X-Connector-Exchange-Name | URL-encoded original filename (send only) |
| Content-Type | application/octet-stream (send) |

Send the **raw file bytes**, not JSON, form data, or base64. For a generated
read password there is no password prefix. A custom password requires
`X-Connector-Password-Bytes` with its UTF-8 byte count (10–72), followed by
those password bytes then the file bytes. The combined upload limit is
64 KiB. Standalone `/exchange/public` uses the same names without
`Connector-`. HTTP 204 means upload succeeded; call status to see ready.
HTTP 403 means check the exact headers and public mount permission; HTTP
404 can mean receipt ID/key/direction/readiness/expiry or a consumed grant.
These are intentionally generic responses, not an authorization oracle.
Use the matching CLI below with a private key file rather than putting the
key in shell arguments or history.

## Request a blank template or form

Use the existing `create` operation with `direction: to_shell`. The user
opens the returned private browser link and fills the requested fields.
Values go straight to the existing authenticated browser upload, never
into MCP create arguments, connector logs or the request metadata.

**Template mode** — empty variable names, one per line:

```json
{
  "direction": "to_shell",
  "mode": "template",
  "template": "ENV_KEY=\nAPI_SECRET=",
  "output_format": "env"
}
```

The user sees the empty template, fills values after the equals signs, or
pastes the completed lines. Each name is required exactly once; no values
are allowed in the creation template. The textarea is visible while editing
and has a hide-text control.

**Form mode** — individually labeled fields, including masked secrets:

```json
{
  "direction": "to_shell",
  "mode": "form",
  "output_format": "json",
  "fields_json": "[{\"name\":\"API_KEY\",\"label\":\"API key\",\"type\":\"secret\",\"required\":true},{\"name\":\"NOTES\",\"type\":\"textarea\",\"required\":false}]"
}
```

`fields_json` is an array encoded as a JSON string (only blank field
metadata). Each field has a unique environment-style `name`, optional
`label`, `type` (text, secret, textarea), `required` flag and optional
`placeholder`/ `help` for non-sensitive guidance. No value or default
property is accepted. Use 1–32 fields. The structured input, serialization
and output are bounded to 64 KiB. Output is `response.json`, `response.env`
or `response.txt`; env and txt use key=value lines with JSON-style quoting
for characters requiring escaping. Treat them as data, not executable
shell scripts. JSON preserves multiline values and exact strings.

Only the signed-in owner can view an unfinished form and submit it. The
server validates exact field membership, duplicates, required fields and
output format before committing the encrypted payload. The existing
one-use/repeat, TTL, receipt, grant, and receive_file behavior remains
unchanged. No database schema or route permission change is required.
Complete or cancel structured exchanges before rolling back to a version
without template support. Ordinary file/private text transfers remain
the default; template/form modes are currently for to_shell only.


For an incoming exchange, select **Generate API read key**
after uploading to generate a URL, receipt ID and temporary key. The copied
API JSON can be used directly with only the temporary key.
For an exchange waiting for an upload, use **Generate API upload key**
to authorize the sender. The received content remains accessible to the
signed-in owner through the browser.
For an authenticated Wick AI client, copy the AI prompt instead. It contains
the receipt ID and handling instructions. Call `receive_file` with
`wait_seconds: 45` to wait for an upload in the current MCP call. It returns
`ready: false` on timeout or the filename, byte count and private Kilo path
on success. It never returns the file contents or a transfer key. The
saved copy is plaintext and mode 0600 inside a private plugin directory.
Move it to an explicitly approved destination or remove it when done.

The create/status receipt also returns `wake_on` (for example,
`secure_exchange:ready/<id>`). A Wick session watch can subscribe to that
exact topic. Use `status` for the first step, then check `ready=true`,
then call `receive_file` if automatic pickup is intended. Configure
`on_match=stop`, a timeout no longer than the receipt TTL, and a polling
fallback such as `every=10s` in case an event is missed. The plugin emits
only the ID and ready state after a committed upload. Allow the declared
`events.publish` scope if it has been disabled.

| Direction | Sender | Recipient |
| --- | --- | --- |
| to_shell | Signed-in browser using the owner link | Terminal with the temporary read key |
| to_browser | Terminal with the temporary upload key | Browser with the read link and password |
| share | Signed-in browser | Holder of the resulting link and optional password |

For `to_browser`, the default `password_mode=generated` returns a random
`read_password` on create. Share the link and password separately. To choose
the password, set `password_mode=custom` and supply it  during the upload.
A custom password must contain 10–72 UTF-8 bytes.

### Terminal without an account token

Extract the helper once, then store the temporary transfer key in a private
0600 file for the duration of the transfer. Set `EXCHANGE_URL` to the root
of the mounted plugin. Enable the exact `POST /public` permission for this
flow. The public page and its assets need their own permissions.

```sh
./secure_exchange --print-cli > "$HOME/.local/bin/wick-exchange"
chmod 700 "$HOME/.local/bin/wick-exchange"
export EXCHANGE_URL=https://wick.example.org/c/secure_exchange
cat note.txt | wick-exchange send "$ID" note.txt --transfer-key-file "$KEY_FILE"
wick-exchange receive "$OTHER_ID" --transfer-key-file "$OTHER_KEY_FILE"
```

When receiving, the original filename is used unless you supply an output
path. The helper never overwrites an existing destination.

For custom passwords, add `--password-file "$PASSWORD_FILE"` to the send
command. The helper puts the password in the body before the payload and
sets the byte count in `X-Connector-Password-Bytes`. Store the password in a
0600 file and remove the credential files when the transfer is done.

Temporary uploads on Wick are limited to a 64 KiB request body, including
any custom password. Signed-in browser uploads still support files up to 50 MB.

## Operational limits

- 50,000,000 bytes per payload. Choose 10m (default), 1h, 1d, 7d or 30d.
  A single read consumes the record before sending bytes. A disconnected
  client may need a new transfer. Opening a page alone never consumes data.
- The plugin stores AES-256-GCM payloads and encrypted key envelopes in its
  own SQLite database. Protect the vault and master.key together. A host or
  backup containing both can decrypt data. Expiry is checked on every access.
  Web mode removes expired records every ten minutes. Backups may retain them.
- Plan for memory buffering and database growth. There is a 16 active item
  check per owner, three concurrent payload operations per web process and
  five password checks per share per minute per process. Use one web worker
  and rate-limit at the edge. Keep the data on a local filesystem.

## Automatic hybrid protection for transfer keys

The updated plugin provisions `vault/pq/private.key`, `vault/pq/public.key`
and `vault/pq/bundle` on first use. Upgrade connector and web processes
together. Both modes must use the same persistent vault. The plugin uses
a separate key from the host and checks a sealed proof in the plugin database
(`wick_pq_binding`). A partial directory or a mismatched key stops startup.
Restore the original files if the directory was lost. Back up the private key and bundle securely and
separately from ordinary database backups. Preserve master.key as well.
Never regenerate the bundle for existing protected records.

New transfer key envelopes get an additional AES-256-GCM layer with a
deployment key sealed using ML-KEM-768 + X25519. On opening the vault the updated
plugin authenticates and wraps existing transfer key envelopes in batches
of 32. The plugin refuses to open if a legacy envelope fails verification.
Restore the correct keys or repair the affected record from backup and
restart. Previously committed batches are safe to revisit.
Payload encryption and transfer links are unchanged. The plugin can decrypt
transfers, so this does not provide end-to-end encryption against the host.

### One PQ recipient on a trusted host

With the standard local layout, upgrade all plugin processes to 0.1.6 or
later. Back up both original key directories separately from the databases.
Run `secure_exchange --share-pq /absolute/path/to/wick-data` as the owner.
This offline operation requires hard-link support and creates
`plugins/secure_exchange/vault/pq/core.bundle` exclusively. It rewraps the
existing vault data key for the Core private key under a separate HPKE
context. Transfer records and the database binding stay valid.

Restart the plugin, verify existing transfers and move the old vault
private.key, public.key and bundle into protected rollback storage.
Keep Core's pq directory, vault/pq/core.bundle and vault/master.key for
recovery. To roll back, restore the old vault pq directory without
core.bundle and restart. Do not rotate Core independently in shared mode.
The plugin reads Core's private key directly. Use only for a trusted plugin
on the same host. Compromise of that key affects both stores.
Standalone installations retain independent recipients by default.

## Development verification

From the repository root, run the plugin module tests and vet:

```sh
cd plugins
go test ./connector/secure_exchange
go vet ./connector/secure_exchange
```

For the opt-in actual Chromium test, install the pinned Playwright test driver
outside the repository and its headless Chromium. Run only against the test's
local loopback server:

```sh
npm install --prefix /tmp/wick-exchange-e2e --no-audit --no-fund playwright@1.57.0
node /tmp/wick-exchange-e2e/node_modules/playwright/cli.js install --only-shell chromium
cd plugins
WICK_SECURE_EXCHANGE_PLAYWRIGHT=/tmp/wick-exchange-e2e/node_modules/playwright/index.mjs go test ./connector/secure_exchange -run TestStructuredBrowserFixture -count=1
```

For an existing isolated Chromium test binary, optionally set
`WICK_SECURE_EXCHANGE_CHROMIUM` to its absolute path. The fixture uses only
synthetic dummy values; it never opens a real exchange.
