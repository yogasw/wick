package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	wickplugin "github.com/yogasw/wick/pkg/plugin"
	"github.com/yogasw/wick/pkg/safeexec"
)

type runtimeConfig struct {
	Command     string   `json:"command"`
	Args        []string `json:"args"`
	FreeCADPath string   `json:"freecad_path"`
	WorkDir     string   `json:"work_dir"`
	AutoLaunch  bool     `json:"auto_launch"`
}

func loadConfig(path string, optional bool) (runtimeConfig, error) {
	cfg := runtimeConfig{
		Command: "python",
		Args:    []string{"-m", "freecad_mcp", "--mode", "stdio"},
	}
	if path == "" {
		return cfg, nil
	}
	b, err := os.ReadFile(path)
	if optional && errors.Is(err, os.ErrNotExist) {
		return cfg, nil
	}
	if err != nil {
		return cfg, fmt.Errorf("read FreeCAD MCP settings: %w", err)
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		return cfg, fmt.Errorf("read FreeCAD MCP JSON: %w", err)
	}
	if strings.TrimSpace(cfg.Command) == "" {
		return cfg, errors.New("FreeCAD MCP settings require a command")
	}
	return cfg, nil
}

func connectBackend(ctx context.Context, cfg runtimeConfig) (*mcp.ClientSession, error) {
	executable, err := safeexec.LookPath(cfg.Command)
	if err != nil {
		return nil, fmt.Errorf("find upstream FreeCAD MCP executable: %w", err)
	}
	cmd := safeexec.Command(executable, cfg.Args...)
	cmd.Stderr = os.Stderr
	cmd.Env = slices.DeleteFunc(os.Environ(), func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		return strings.EqualFold(name, "FREECAD_MCP_TOKEN")
	})
	// These variables force the upstream process to use stdio even on a
	// host that also runs the upstream Tauri sidecar.
	cmd.Env = append(cmd.Env, "FREECAD_TAURI=0", "FREECAD_MCP_TAURI=0", "FREECAD_SKIP_AUTO_LAUNCH=1")
	if cfg.AutoLaunch {
		cmd.Env = append(cmd.Env, "FREECAD_SKIP_AUTO_LAUNCH=0")
	}
	if cfg.FreeCADPath != "" {
		cmd.Env = append(cmd.Env, "FREECAD_PATH="+cfg.FreeCADPath)
	}
	if cfg.WorkDir != "" {
		cmd.Env = append(cmd.Env, "FREECAD_MCP_WORK_DIR="+cfg.WorkDir)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "Wick FreeCAD connector", Version: wickplugin.Version}, nil)
	startup, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	session, err := client.Connect(startup, &mcp.CommandTransport{Command: cmd, TerminateDuration: time.Second}, nil)
	if err != nil {
		return nil, fmt.Errorf("initialize upstream FreeCAD MCP: %w", err)
	}
	return session, nil
}

func proxyServer(upstream *mcp.ClientSession) *mcp.Server {
	info := upstream.InitializeResult()
	server := mcp.NewServer(&mcp.Implementation{Name: key, Version: wickplugin.Version}, &mcp.ServerOptions{
		Instructions: info.Instructions,
		Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}},
	})
	// Forward through middleware to preserve the upstream tool schemas,
	// pagination cursors and result content without recreating each tool.
	server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, request mcp.Request) (mcp.Result, error) {
			switch req := request.(type) {
			case *mcp.ListToolsRequest:
				return upstream.ListTools(ctx, req.Params)
			case *mcp.CallToolRequest:
				params := req.Params
				return upstream.CallTool(ctx, &mcp.CallToolParams{
					Name: params.Name, Arguments: params.Arguments, Meta: params.Meta,
					InputResponses: params.InputResponses, RequestState: params.RequestState,
				})
			default:
				return next(ctx, method, request)
			}
		}
	})
	return server
}
