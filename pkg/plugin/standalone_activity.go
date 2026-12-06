package plugin

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const recentMCPEvents = 40

type mcpActivity struct {
	mu        sync.Mutex
	out       io.Writer
	recent    []string
	live      bool
	tail      bool
	requestID atomic.Uint64
}

func (a *mcpActivity) add(message string) {
	a.record(message, "")
}

func (a *mcpActivity) record(message, detail string) {
	stamp := time.Now().Format("15:04:05") + "  "
	entry := stamp + message
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.recent) == recentMCPEvents {
		a.recent = slices.Delete(a.recent, 0, 1)
	}
	a.recent = append(a.recent, entry)
	if a.tail && detail != "" {
		fmt.Fprintln(a.out, stamp+detail)
	} else if a.live {
		fmt.Fprintln(a.out, entry)
	}
}

func (a *mcpActivity) menu(fields []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	switch {
	case len(fields) == 1:
		if len(a.recent) == 0 {
			fmt.Fprintln(a.out, "No MCP activity yet.")
		}
		for _, event := range a.recent {
			fmt.Fprintln(a.out, event)
		}
	case len(fields) == 2 && fields[1] == "live":
		a.live, a.tail = true, false
		fmt.Fprintln(a.out, "Live MCP traffic on. Type logs off to pause display.")
	case len(fields) == 2 && fields[1] == "tail":
		a.live, a.tail = true, true
		fmt.Fprintln(a.out, "MCP tail on. Auth values, queries, and bodies are hidden. Type logs off to pause.")
	case len(fields) == 2 && fields[1] == "off":
		a.live, a.tail = false, false
		fmt.Fprintln(a.out, "Live MCP traffic display paused.")
	default:
		fmt.Fprintln(a.out, "Use logs, logs live, logs tail, or logs off.")
	}
}

func (a *mcpActivity) serve(endpoint *mcpEndpoint, w http.ResponseWriter, r *http.Request) {
	// Use route labels and known method names so headers, query values, and
	// arbitrary requested paths never appear in terminal traffic history.
	route := "other"
	switch r.URL.Path {
	case endpoint.route:
		route = "MCP"
	case "/oauth/authorize", "/oauth/pending", "/oauth/register", "/oauth/token":
		route = r.URL.Path
	case "/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource" + endpoint.route, "/.well-known/oauth-authorization-server":
		route = "OAuth discovery"
	}
	method := "OTHER"
	switch r.Method {
	case http.MethodGet, http.MethodPost, http.MethodDelete, http.MethodHead, http.MethodOptions:
		method = r.Method
	}
	id := a.requestID.Add(1)
	a.record(fmt.Sprintf("%s %s started", method, route), requestTailLine(id, method, r))
	start := time.Now()
	response := &mcpActivityResponse{ResponseWriter: w}
	endpoint.handler.ServeHTTP(response, r)
	code := response.status
	if code == 0 {
		code = http.StatusOK
	}
	elapsed := time.Since(start).Round(time.Millisecond)
	a.record(fmt.Sprintf("%s %s → %d (%s)", method, route, code, elapsed),
		fmt.Sprintf("#%d %s → %d (%s)", id, method, code, elapsed))
}

func requestTailLine(id uint64, method string, r *http.Request) string {
	auth := "missing"
	if r.Header.Get("Authorization") != "" || r.Header.Get("X-API-Key") != "" {
		auth = "present (redacted)"
	}
	return fmt.Sprintf("#%d %s %q ua=%q accept=%q content-type=%q mcp-version=%q auth=%s",
		id, method, boundedTraceValue(r.URL.EscapedPath()), boundedTraceValue(r.UserAgent()),
		boundedTraceValue(r.Header.Get("Accept")), boundedTraceValue(r.Header.Get("Content-Type")),
		boundedTraceValue(r.Header.Get("MCP-Protocol-Version")), auth)
}

func boundedTraceValue(value string) string {
	const limit = 240
	value = strings.ToValidUTF8(value, "?")
	if len(value) > limit {
		return strings.ToValidUTF8(value[:limit], "?") + "…"
	}
	return value
}

// Observe only protocol method names and the size of the tool catalog. HTTP
// status alone cannot tell whether an MCP response carried a JSON-RPC error.
func (a *mcpActivity) receiving(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		result, err := next(ctx, method, req)
		switch method {
		case "initialize", "tools/list", "tools/call", "notifications/initialized":
			outcome := "ok"
			if err != nil {
				outcome = "error"
			}
			if call, ok := result.(*mcp.CallToolResult); ok && call != nil && call.IsError {
				outcome = "error"
			}
			detail := "MCP " + method + " → " + outcome
			if list, ok := result.(*mcp.ListToolsResult); ok && list != nil {
				detail += fmt.Sprintf(" (%d tools)", len(list.Tools))
			}
			a.add(detail)
		}
		return result, err
	}
}

type mcpActivityResponse struct {
	http.ResponseWriter
	status int
}

func (w *mcpActivityResponse) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *mcpActivityResponse) WriteHeader(status int) {
	if w.status == 0 && status >= 200 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *mcpActivityResponse) Write(data []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(data)
}

func (w *mcpActivityResponse) Flush() {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}
