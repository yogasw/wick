# Tunnel tool

The Tunnel tool keeps OpenAI Secure MCP Tunnel and Cloudflare Tunnel clients under Wick's keep-warm tool process. Open the tool as an admin to configure providers, install their official clients, and start/stop them. Enabled providers are reconciled after Wick starts the keep-warm plugin and when the tool UI is opened. An explicit Stop is remembered until Start is pressed or the provider is disabled and re-enabled.

## OpenAI Secure MCP Tunnel

1. Create a tunnel in OpenAI Platform and copy its tunnel ID and Runtime API key. The key is passed only to the local `tunnel-client` process through its environment.
2. Set the Wick MCP URL reachable from this host, such as `http://127.0.0.1:8080`. The tool appends `/mcp` automatically.
3. If the Wick MCP listener is protected by a personal access token, enter it in Optional Wick PAT. This is separate from the OpenAI tunnel key.
4. Save and enable the provider. The status panel reports process liveness,
   local readiness, and recent authenticated OpenAI polling separately. Run a
   read-only tool in ChatGPT to verify the MCP round trip. A loopback Wick
   endpoint does not use Cloudflare for this connection.
5. In ChatGPT, add the custom MCP server using the tunnel connection and the same tunnel ID. OAuth and Wick PAT authentication are independent.

Wick restarts its managed OpenAI client after repeated failures of the client's
loopback liveness check, following a startup grace period. Restarts have an
exponential cooldown and respect observed HTTP 429 retry windows. Readiness,
control-plane polling, and MCP request errors remain diagnostics. Wick writes
rate-limited poll and startup event categories to its logs with numeric HTTP
status and retry delays when available. Raw client output and credentials are
discarded. The dashboard displays the 20 latest allowlisted events during the
Wick tool process lifetime and labels the latest observation as confirmed,
unverified, or blocked.

## Cloudflare Tunnel

Paste a remotely managed named-tunnel token, enable the provider and save. The tool checks Cloudflare's local readiness endpoint.

## Installation and support

The Install / update client buttons download official provider release assets, verify the published SHA-256 digest, then atomically select the installed version. Installed binaries and provider data are stored under the Wick plugin data directory. A compatible `tunnel-client` or `cloudflared` found on PATH may be used when no managed client is installed. Automatic downloads require an official release for the host OS and architecture; Android/Termux may need a package-managed binary on PATH.

Wick supervises the child processes and restarts unexpected exits with a delay. On Linux, an already-active `tunnel-client.service` or `cloudflared.service` is detected and Wick avoids starting a duplicate. Termux does not require systemd. The connector catalog shown in the tool is Wick's connector-definition catalog; it is separate from provider tunnel readiness and does not prove that ChatGPT can invoke a tool.
