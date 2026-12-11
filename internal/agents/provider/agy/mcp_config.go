package agy

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// mcp_config.go registers wick's own MCP server with agy. agy has no MCP
// flag and its --settings rejects mcpServers, so the server goes into the
// user-level ~/.gemini/config/mcp_config.json (the file `agy mcp add`
// writes). The entry is the same for every spawn: the bearer is a
// ${WICK_MCP_TOKEN} reference agy expands from the spawn's env, so no
// token is ever written to disk and concurrent spawns never fight over it.

const (
	mcpServerName  = "wick"
	mcpTokenEnvVar = "WICK_MCP_TOKEN"
)

var mcpFileMu sync.Mutex

func mcpEndpointFromEnv() string {
	port := strings.TrimSpace(os.Getenv("WICK_PORT"))
	if port == "" {
		return ""
	}
	return "http://127.0.0.1:" + port + "/mcp"
}

// homeFor is the HOME agy will see: the instance's own HOME override when
// it sets one, else the process home.
func homeFor(env []string) string {
	for i := len(env) - 1; i >= 0; i-- {
		if v, ok := strings.CutPrefix(env[i], "HOME="); ok && v != "" {
			return v
		}
	}
	h, _ := os.UserHomeDir()
	return h
}

func mcpConfigPath(home string) string {
	return filepath.Join(home, ".gemini", "config", "mcp_config.json")
}

// ensureMCPEntry makes the wick entry in home's mcp_config.json point at
// endpoint, keeping every other server and key as it was. A file it
// cannot parse is left alone (an error): overwriting it would drop the
// user's own servers.
func ensureMCPEntry(home, endpoint string) error {
	mcpFileMu.Lock()
	defer mcpFileMu.Unlock()
	path := mcpConfigPath(home)
	doc := map[string]any{}
	if b, err := os.ReadFile(path); err == nil && len(strings.TrimSpace(string(b))) > 0 {
		if err := json.Unmarshal(b, &doc); err != nil {
			return fmt.Errorf("parse %s: %w", path, err)
		}
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}
	servers, _ := doc["mcpServers"].(map[string]any)
	if servers == nil {
		servers = map[string]any{}
	}
	want := map[string]any{
		"serverUrl": endpoint,
		"headers":   map[string]any{"Authorization": "Bearer ${" + mcpTokenEnvVar + "}"},
		"disabled":  false,
	}
	if cur, ok := servers[mcpServerName]; ok {
		a, _ := json.Marshal(cur)
		b, _ := json.Marshal(want)
		if string(a) == string(b) {
			return nil
		}
	}
	servers[mcpServerName] = want
	doc["mcpServers"] = servers
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".wick.tmp"
	if err := os.WriteFile(tmp, append(out, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
