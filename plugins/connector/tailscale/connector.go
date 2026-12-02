// Package main provides a Tailscale API and remote-access connector plugin.
package main

import (
	"github.com/yogasw/wick/pkg/connector"
	"github.com/yogasw/wick/pkg/entity"
	"github.com/yogasw/wick/pkg/wickdocs"
	"github.com/yogasw/wick/plugins/tags"
)

// Config stores the API credential and local CLI executable used by this connector.
type Config struct {
	APIKey        string `wick:"required;secret;desc=Tailscale API access token or API key. Use a narrowly scoped credential when possible."`
	Tailnet       string `wick:"desc=Tailnet name or ID used when an endpoint contains {tailnet}. Defaults to - (the credential's tailnet)."`
	TailscalePath string `wick:"desc=Optional path to the local tailscale executable. Defaults to tailscale found on PATH."`
}

type apiReadInput struct {
	Endpoint  string `wick:"required;desc=Path under /api/v2, for example /tailnet/{tailnet}/devices. No host or scheme is accepted."`
	QueryJSON string `wick:"key=query_json;textarea;desc=Optional JSON object of query parameter names and string values."`
}

type apiWriteInput struct {
	Method    string `wick:"required;desc=HTTP method: POST, PUT, PATCH, or DELETE."`
	Endpoint  string `wick:"required;desc=Path under /api/v2. No host or scheme is accepted."`
	QueryJSON string `wick:"key=query_json;textarea;desc=Optional JSON object of query parameter names and string values."`
	BodyJSON  string `wick:"key=body_json;textarea;desc=Optional JSON request body."`
}

type cliInput struct {
	ArgsJSON       string `wick:"key=args_json;required;textarea;desc=JSON array of literal arguments passed to the local tailscale executable. No shell is used."`
	TimeoutSeconds int    `wick:"desc=Timeout in seconds, defaults to 30 and is capped at 300."`
}

type sshInput struct {
	Host           string `wick:"required;desc=MagicDNS name or Tailscale IP of the destination device."`
	User           string `wick:"desc=Optional remote account name."`
	Command        string `wick:"required;textarea;desc=Remote command string. This runs with the remote account's permissions, use only for trusted devices."`
	TimeoutSeconds int    `wick:"desc=Timeout in seconds, defaults to 30 and is capped at 300."`
}

// Module defines full API access plus local Tailscale CLI and SSH operations.
func Module() connector.Module {
	return connector.Module{
		Meta: connector.Meta{
			Key:         "tailscale",
			Name:        "Tailscale",
			Description: "Manage a Tailscale tailnet through its API and local CLI, and run commands on permitted devices using Tailscale SSH.",
			Icon:        "🔐",
			DefaultTags: []entity.DefaultTag{tags.Connector, tags.Development},
		},
		Configs: entity.StructToConfigs(Config{}),
		Operations: []connector.Category{
			connector.Cat("Tailnet API", "Call the Tailscale API v2. API writes are destructive and require explicit opt-in.",
				connector.Op("api_get", "Read Tailscale API",
					"Send a GET request to a path under the official Tailscale API v2. Use {tailnet} to substitute the configured tailnet.",
					apiReadInput{}, apiGet, wickdocs.Docs{}),
				connector.OpDestructive("api_write", "Change Tailscale API state",
					"Send POST, PUT, PATCH, or DELETE to a path under the official Tailscale API v2. This can change or remove tailnet resources.",
					apiWriteInput{}, apiWrite, wickdocs.Docs{}),
			),
			connector.Cat("Local device", "Inspect or change the Tailscale client on the machine running this plugin. Arguments are passed directly without a shell.",
				connector.OpDestructive("cli", "Run Tailscale CLI",
					"Run the local tailscale executable with the supplied literal arguments. This can change local or tailnet settings.",
					cliInput{}, runCLI, wickdocs.Docs{}),
			),
			connector.Cat("Remote access", "Run a command on a remote device. The tailnet's Tailscale SSH policy still controls access.",
				connector.OpDestructive("ssh", "Run command over Tailscale SSH",
					"Run a command on a Tailscale SSH destination. The command has the selected remote account's permissions and is not sandboxed.",
					sshInput{}, runSSH, wickdocs.Docs{}),
			),
		},
		AllowSessionConfig: false,
	}
}
