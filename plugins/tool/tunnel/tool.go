package main

import (
	"github.com/yogasw/wick/pkg/entity"
	"github.com/yogasw/wick/pkg/tool"
)

const Key = "tunnel"

// Config contains settings for the two independent provider connections.
type Config struct {
	OpenAIEnabled     bool   `wick:"key=openai_enabled;bool;group=OpenAI Secure MCP Tunnel|Provider connection settings.;desc=Keep the OpenAI connection running."`
	OpenAITunnelID    string `wick:"key=openai_tunnel_id;group=OpenAI Secure MCP Tunnel;desc=Tunnel ID from OpenAI Platform."`
	OpenAIRuntimeKey  string `wick:"key=openai_runtime_key;group=OpenAI Secure MCP Tunnel;secret;desc=OpenAI Runtime API key with Tunnels Read and Use. Used only by tunnel-client."`
	OpenAIWickToken   string `wick:"key=openai_wick_token;group=OpenAI Secure MCP Tunnel;secret;desc=Wick personal access token for MCP bearer authentication. When set, OAuth discovery is disabled for this tunnel."`
	OpenAIMCPURL      string `wick:"key=openai_mcp_url;group=OpenAI Secure MCP Tunnel;url;desc=Private Wick MCP base URL reachable from this host (for example http://127.0.0.1:9425). The /mcp path is appended automatically."`
	CloudflareEnabled bool   `wick:"key=cloudflare_enabled;bool;group=Cloudflare Tunnel|Provider connection settings.;desc=Keep the Cloudflare connection running."`
	CloudflareToken   string `wick:"key=cloudflare_token;group=Cloudflare Tunnel;secret;desc=Cloudflare named tunnel token."`
}

func module() tool.Module {
	return tool.Module{
		Meta: tool.Tool{
			Key: Key, Name: "Tunnel", Description: "Configure, start and monitor OpenAI and Cloudflare tunnels from Wick.", Icon: "🔐", Category: "Plugins",
			DefaultVisibility: entity.VisibilityPrivate,
		},
		Configs:  entity.StructToConfigs(Config{}),
		Register: register,
	}
}

func register(r tool.Router) {
	r.GET("/", page)
	r.GET("/api/status", status)
	r.POST("/api/action/{provider}/{action}", action)
	r.Static("/static/", staticFiles)
}
