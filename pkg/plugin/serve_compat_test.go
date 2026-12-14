package plugin

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"testing"
	"time"

	goplugin "github.com/hashicorp/go-plugin"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/yogasw/wick/pkg/safeexec"
)

// Exercise the public entry point in a child process, as a connector main would.
func TestConnectorServeCompatibility(t *testing.T) {
	const modeEnv = "WICK_TEST_SERVE_CHILD"
	if mode := os.Getenv(modeEnv); mode != "" {
		os.Args = os.Args[:1]
		if mode == "stdio" {
			os.Args = append(os.Args, "--stdio")
		}
		Serve(sampleModule())
		os.Exit(0)
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	child := func(mode string) *exec.Cmd {
		cmd := safeexec.CommandContext(ctx, exe, "-test.run=^TestConnectorServeCompatibility$")
		cmd.Env = append(os.Environ(), modeEnv+"="+mode)
		return cmd
	}
	t.Run("wick", func(t *testing.T) {
		client := goplugin.NewClient(&goplugin.ClientConfig{
			Cmd: child("wick"), HandshakeConfig: Handshake, VersionedPlugins: VersionedPlugins,
			AllowedProtocols: []goplugin.Protocol{goplugin.ProtocolGRPC},
		})
		defer client.Kill()
		rpc, err := client.Client()
		if err != nil {
			t.Fatal(err)
		}
		raw, err := rpc.Dispense(PluginName)
		if err != nil {
			t.Fatal(err)
		}
		schema, err := raw.(GRPCConn).Schema(ctx)
		if err != nil || !bytes.Contains(schema, []byte(`"say"`)) {
			t.Fatalf("connector schema: %s, %v", schema, err)
		}
	})
	t.Run("stdio", func(t *testing.T) {
		client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
		session, err := client.Connect(ctx, &mcp.CommandTransport{Command: child("stdio")}, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer session.Close()
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "say", Arguments: map[string]string{"text": "hello"}})
		if err != nil || result.IsError {
			t.Fatalf("say: %v, %v", result, err)
		}
	})
}
