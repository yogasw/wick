# Tailscale connector

This plugin provides full Tailscale API v2 access, local `tailscale` CLI
commands, and remote command execution through Tailscale SSH.

## Configuration

- `APIKey`: Tailscale API access token or API key. Wick stores this as a secret.
- `Tailnet`: optional tailnet name or ID substituted into `{tailnet}` in API
  paths; defaults to `-`.
- `TailscalePath`: optional absolute path to the local `tailscale` executable;
  otherwise the executable is resolved from `PATH`.

Use a scoped credential and grant only the permissions needed for the API
operations. API reads use `api_get`; state-changing HTTP methods use
`api_write`, which Wick marks destructive and requires explicit opt-in.

## Operations

- `api_get`: GET any path under the fixed `https://api.tailscale.com/api/v2`
  API host, with optional string query parameters.
- `api_write`: POST, PUT, PATCH, or DELETE any path under that same API host.
- `cli`: pass a JSON array of literal arguments to the local `tailscale`
  executable. No local shell is started.
- `ssh`: run a remote command on a MagicDNS hostname or Tailscale IP, optionally
  as a selected user. The local Wick host must be on the tailnet; Tailscale SSH
  and the tailnet policy must permit the connection.

API paths cannot select another host, preventing the credential from being
sent to an arbitrary URL. API responses, CLI output, and SSH output mask
Tailscale keys matching the `tskey-` token format. CLI and SSH output is capped
at 256 KiB per stream; requests and responses also have size limits and command
calls time out after at most 300 seconds.

The `cli` and `ssh` operations are powerful host access. `ssh` runs the supplied
remote command with the remote account's permissions; neither operation is a
sandbox. Tailscale's own device authorization, SSH policy, and operating-system
permissions remain the access controls.
