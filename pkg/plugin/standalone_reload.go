package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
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
func watchMCPProfile(ctx context.Context, key string, newServer func(standaloneProfile) (*mcp.Server, error), opts mcpOptions, path string) error {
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
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	prompt := newMCPPrompt()
	defer prompt.restore()
	out := prompt.out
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
				fmt.Fprintf(out, "Write OAuth approved clients list: %v\n", err)
			}
			return
		}
		lastApprovals, approvalsWritten = clients, true
	}
	statusPath := path + ".status.json"
	defer os.Remove(statusPath)
	showReady := func(endpoint mcpEndpoint) {
		printMCPEndpoint(out, endpoint.port, endpoint.route)
		status := struct {
			PID  int    `json:"pid"`
			Port int    `json:"port"`
			URL  string `json:"url"`
		}{os.Getpid(), endpoint.port, fmt.Sprintf("http://localhost:%d%s", endpoint.port, endpoint.route)}
		data, _ := json.MarshalIndent(status, "", "  ")
		if err := os.WriteFile(statusPath, data, 0600); err != nil {
			fmt.Fprintf(out, "Write MCP status: %v\n", err)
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
	opts.oauth.extraRedirect = ""
	opts.oauth.redirectWhitelist = nil
	if opts.oauthOnly {
		opts.oauthOnly = false
		opts.auth = ""
	}
	server, err := newServer(profile)
	if err != nil {
		return err
	}
	endpoint, err := configureMCPEndpoint(key, server, opts, profile, out)
	if err != nil {
		return err
	}
	activity := &mcpActivity{out: out}
	server.AddReceivingMiddleware(activity.receiving)
	var active atomic.Pointer[mcpEndpoint]
	active.Store(&endpoint)
	dispatch := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		activity.serve(active.Load(), w, r)
	})
	listener, err := listenMCP(endpoint.port)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(profile, original) {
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
	activity.add("MCP listener ready")
	publishApprovals(endpoint)
	fmt.Fprintf(out, "OAuth approved clients: %s\n", approvalsPath)
	go prompt.readCommands(ctx, stop, func(line string) {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			return
		}
		if strings.EqualFold(fields[0], "logs") {
			activity.menu(fields)
			return
		}
		if err := runMCPMenu(out, active.Load(), path, fields); err != nil {
			fmt.Fprintln(out, err)
			return
		}
		switch strings.ToLower(fields[0]) {
		case "set":
			fmt.Fprintln(out, "Config saved. Reloading settings.")
			activity.add("MCP settings saved")
		case "y", "n", "allow", "deny", "revoke":
			fmt.Fprintln(out, "OAuth command applied")
			activity.add("OAuth approval or revocation command applied")
		}
	})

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
		if err == nil && reflect.DeepEqual(next, profile) {
			lastError = ""
			continue
		}
		if err == nil {
			var replacement mcpEndpoint
			nextServer := server
			if next.FullAccess != profile.FullAccess || !reflect.DeepEqual(next.BlockedOperations, profile.BlockedOperations) {
				nextServer, err = newServer(next)
				if err == nil {
					nextServer.AddReceivingMiddleware(activity.receiving)
				}
			}
			if err == nil {
				replacement, err = configureMCPEndpoint(key, nextServer, opts, next, out)
			}
			if err == nil {
				server = nextServer
			}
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
				activity.add("MCP settings reloaded")
				publishApprovals(endpoint)
				lastError = ""
			}
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) && err.Error() != lastError {
			lastError = err.Error()
			fmt.Fprintf(out, "MCP config reload failed: %v\n", err)
		}
	}
}
