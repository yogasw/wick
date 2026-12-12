package agy

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// mcp_config.go cleans up after the old way wick registered its MCP
// server with agy: a user-level ~/.gemini/config/mcp_config.json entry
// whose bearer was a ${WICK_MCP_TOKEN} reference. agy never expands that
// reference (it sends the literal text, so wick answers 401), and the file
// is shared by every agy session while the token is per session. The server
// now rides on each ACP session instead (acp.go); the stale entry is
// removed so agy stops dialing it.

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

// removeLegacyMCPEntry drops the "wick" server from home's mcp_config.json
// when it is the entry wick used to write (its header names
// ${WICK_MCP_TOKEN}). Every other server and key stays; a "wick" entry
// someone wrote by hand stays too. A file it cannot parse is left alone.
func removeLegacyMCPEntry(home string) error {
	mcpFileMu.Lock()
	defer mcpFileMu.Unlock()
	path := mcpConfigPath(home)
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) || (err == nil && len(strings.TrimSpace(string(b))) == 0) {
		return nil
	}
	if err != nil {
		return err
	}
	doc := map[string]any{}
	if err := json.Unmarshal(b, &doc); err != nil {
		return fmt.Errorf("parse %s: %w", path, err)
	}
	servers, _ := doc["mcpServers"].(map[string]any)
	cur, ok := servers[mcpServerName]
	if !ok {
		return nil
	}
	raw, _ := json.Marshal(cur)
	if !strings.Contains(string(raw), "${"+mcpTokenEnvVar+"}") {
		return nil
	}
	delete(servers, mcpServerName)
	doc["mcpServers"] = servers
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".wick.tmp"
	if err := os.WriteFile(tmp, append(out, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
