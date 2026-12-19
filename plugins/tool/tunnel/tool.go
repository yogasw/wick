package main

import (
	"github.com/yogasw/wick/pkg/entity"
	"github.com/yogasw/wick/pkg/tool"
)

const Key = "tunnel"

// Config contains settings for the two independent provider connections.
type Config struct {
	OpenAIEnabled     bool   `wick:"key=openai_enabled;bool;group=OpenAI Secure MCP Tunnel|Provider connection settings.;desc=Use this tunnel. Only tunnels in use are shown on the dashboard."`
	OpenAITunnelID    string `wick:"key=openai_tunnel_id;group=OpenAI Secure MCP Tunnel;desc=Tunnel ID from OpenAI Platform. Starts with tunnel_."`
	OpenAIAPIKey      string `wick:"key=openai_api_key;group=OpenAI Secure MCP Tunnel;secret;desc=OpenAI API key from OpenAI Platform (starts with sk-) with Tunnels Read and Use permission. Only the tunnel client receives it. Not the Wick PAT."`
	OpenAIWickToken   string `wick:"key=openai_wick_token;group=OpenAI Secure MCP Tunnel;secret;desc=Optional. A Wick personal access token from your Wick profile, not an OpenAI key. ChatGPT uses it to call this Wick MCP server. Leave empty to sign in with OAuth instead."`
	CloudflareEnabled bool   `wick:"key=cloudflare_enabled;bool;group=Cloudflare Tunnel|Provider connection settings.;desc=Use this tunnel. Only tunnels in use are shown on the dashboard."`
	CloudflareToken   string `wick:"key=cloudflare_token;group=Cloudflare Tunnel;secret;desc=Cloudflare named tunnel token from Cloudflare Zero Trust (Networks › Tunnels)."`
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
