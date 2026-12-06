package plugin

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type mcpEndpoint struct {
	port    int
	route   string
	handler http.Handler
	oauth   *standaloneOAuth
}

// Reload the selected file by path so atomic file replacements are picked up.
// Keep the current listener and credentials until the replacement is usable.
func watchMCPProfile(ctx context.Context, key string, server *mcp.Server, opts mcpOptions, path string) error {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	lock, err := os.OpenFile(path+".lock", os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := tryStandaloneLock(lock); err != nil {
		return fmt.Errorf("MCP config is already in use or could not be locked (%s): %w", path, err)
	}
	approvalsPath := path + ".approved.json"
	var lastApprovals []approvedOAuthClient
	var approvalsWritten bool
	publishApprovals := func(endpoint mcpEndpoint) {
		clients := endpoint.oauth.approvedClients()
		if approvalsWritten && slices.Equal(lastApprovals, clients) {
			return
		}
		snapshot := struct {
			ApprovedClients []approvedOAuthClient `json:"approved_clients"`
		}{clients}
		if err := writeMCPProfileFile(approvalsPath, snapshot); err != nil {
			if !approvalsWritten {
				fmt.Fprintf(os.Stderr, "Write OAuth approved clients list: %v\n", err)
			}
			return
		}
		lastApprovals, approvalsWritten = clients, true
	}
	statusPath := path + ".status.json"
	defer os.Remove(statusPath)
	showReady := func(endpoint mcpEndpoint) {
		printMCPEndpoint(endpoint.port, endpoint.route)
		status := struct {
			PID  int    `json:"pid"`
			Port int    `json:"port"`
			URL  string `json:"url"`
		}{os.Getpid(), endpoint.port, fmt.Sprintf("http://localhost:%d%s", endpoint.port, endpoint.route)}
		data, _ := json.MarshalIndent(status, "", "  ")
		if err := os.WriteFile(statusPath, data, 0600); err != nil {
			fmt.Fprintf(os.Stderr, "Write MCP status: %v\n", err)
		}
	}
	original, err := readStandaloneProfile(path)
	if err != nil {
		return err
	}
	profile, secret, err := prepareMCPProfile(path, opts, original)
	opts.profileSecret = secret
	if err != nil {
		return err
	}
	opts.oauth.publicURL = ""
	if opts.oauthOnly {
		opts.oauthOnly = false
		opts.auth = ""
	}
	endpoint, err := configureMCPEndpoint(key, server, opts, profile)
	if err != nil {
		return err
	}
	var active atomic.Pointer[mcpEndpoint]
	active.Store(&endpoint)
	dispatch := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		active.Load().handler.ServeHTTP(w, r)
	})
	listener, err := listenMCP(endpoint.port)
	if err != nil {
		return err
	}
	if profile != original {
		if err := writeMCPProfileFile(path, profile); err != nil {
			_ = listener.Close()
			return err
		}
	}
	start := func() (context.CancelFunc, <-chan error) {
		runCtx, cancel := context.WithCancel(ctx)
		result := make(chan error, 1)
		bound := listener
		go func() { result <- serveMCPListener(runCtx, bound, dispatch) }()
		return cancel, result
	}
	cancel, result := start()
	defer func() { cancel(); <-result }()
	showReady(endpoint)
	publishApprovals(endpoint)
	fmt.Fprintf(os.Stderr, "OAuth approved clients: %s\n", approvalsPath)
	fmt.Fprintln(os.Stderr, "MCP config reloads after edits. OAuth commands: allow CODE, deny CODE, clients, revoke [CLIENT_ID].")
	go func() {
		scanner := bufio.NewScanner(os.Stdin)
		for scanner.Scan() {
			fields := strings.Fields(scanner.Text())
			if oauth := active.Load().oauth; oauth != nil && len(fields) > 0 {
				if err := oauth.command(fields); err != nil {
					fmt.Fprintln(os.Stderr, err)
				} else {
					fmt.Fprintln(os.Stderr, "OAuth command applied")
				}
			}
		}
	}()

	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	var lastError string
	for {
		select {
		case err := <-result:
			// The deferred cleanup also waits for this result.
			done := make(chan error)
			close(done)
			result = done
			return err
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
		publishApprovals(endpoint)
		next, err := readStandaloneProfile(path)
		if err == nil && next == profile {
			lastError = ""
			continue
		}
		if err == nil {
			var replacement mcpEndpoint
			replacement, err = configureMCPEndpoint(key, server, opts, next)
			if err == nil && replacement.oauth != nil && endpoint.oauth != nil &&
				replacement.oauth.binding == endpoint.oauth.binding &&
				replacement.oauth.opts.statePath == endpoint.oauth.opts.statePath {
				replacement.oauth.standaloneOAuthState = endpoint.oauth.standaloneOAuthState
			}
			if err == nil && replacement.port != endpoint.port {
				listener, err = listenMCP(replacement.port)
				if err == nil {
					cancel()
					<-result
					active.Store(&replacement)
					cancel, result = start()
				}
			}
			if err == nil {
				active.Store(&replacement)
				endpoint, profile = replacement, next
				showReady(endpoint)
				publishApprovals(endpoint)
				lastError = ""
			}
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) && err.Error() != lastError {
			lastError = err.Error()
			fmt.Fprintf(os.Stderr, "MCP config reload failed: %v\n", err)
		}
	}
}
