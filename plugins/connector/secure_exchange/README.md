# Secure Exchange

One fixed Wick connector. Installing and enabling it seeds a single instance.
Wick exposes the operations through the normal connector discovery and
`wick_execute` flow. There is no Tools tile, host schema migration or
additional plugin to install.

## Automatic Wick mount

Install or upgrade this connector on a Wick host with connector HTTP support.
In Plugins → Host access, an admin must allow `http.mount` for private pages
and the CLI. Additionally allow `http.mount.public` for recipient links.
Both are off by default. Approve individual method/path entries as well.
For private transfers include the session page, JS, CSS, browser API and CLI.
For recipients include GET /open, its two assets and POST /public.
New endpoints start blocked even after a plugin update. Grants persist across remounts and can be revoked.
Default tags are Connector and Platform. Check existing instance tags when
upgrading because Wick preserves prior assignments, including System.
Leave Origin blank and set Wick's public HTTPS URL. Open
`/c/secure_exchange/` or follow a receipt from MCP. The host checks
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
Use `status` with the receipt ID to check readiness. The connector returns
only private owner links and receipt metadata. Never pass a file, token or
password to either operation. An authenticated Wick caller ID is required.

| Direction | Sender | Recipient |
| --- | --- | --- |
| to_shell | Signed-in browser | Owner's terminal |
| to_browser | Owner's terminal | Same account in the browser |
| share | Signed-in browser | Holder of a separate recipient link and optional password |

For a public recipient link, open the owner link, choose a payload, optionally
set a password and copy the resulting recipient link. Send passwords separately.
A link fragment contains the share capability. Protect history and clipboard.
For API tokens prefer a private, one-read transfer.

### Terminal

Extract the included helper once. Use Python 3 on a trusted Unix host.
The helper sends the account PAT to the configured exchange origin, which
validates it with the trusted Wick server. Only use an origin you administer.
Store the PAT in a regular file owned by the user with mode 0600, outside
the project. Protect it from untrusted agents and scripts.

```sh
./secure_exchange --print-cli > "$HOME/.local/bin/wick-exchange"
chmod 700 "$HOME/.local/bin/wick-exchange"
export EXCHANGE_URL=https://share.example.org
export WICK_PAT_FILE="$HOME/.config/wick/exchange.pat"
cat report.pdf | wick-exchange send "$ID" report.pdf
# A different to_shell exchange, using a new destination
wick-exchange receive "$OTHER_ID" ./received.bin
```

Receiving a token creates a private file. It does not configure another
connector. A shell with access to that file can read it.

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
