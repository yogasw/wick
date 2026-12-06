package plugin

import (
	"fmt"
	"io"
	"net/http"
	"slices"
	"sync"
	"time"
)

const recentMCPEvents = 40

type mcpActivity struct {
	mu     sync.Mutex
	out    io.Writer
	recent []string
	live   bool
}

func (a *mcpActivity) add(message string) {
	entry := time.Now().Format("15:04:05") + "  " + message
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.recent) == recentMCPEvents {
		a.recent = slices.Delete(a.recent, 0, 1)
	}
	a.recent = append(a.recent, entry)
	if a.live {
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
		a.live = true
		fmt.Fprintln(a.out, "Live MCP traffic on. Type logs off to pause display.")
	case len(fields) == 2 && fields[1] == "off":
		a.live = false
		fmt.Fprintln(a.out, "Live MCP traffic display paused.")
	default:
		fmt.Fprintln(a.out, "Use logs, logs live, or logs off.")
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
	a.add(fmt.Sprintf("%s %s started", method, route))
	start := time.Now()
	response := &mcpActivityResponse{ResponseWriter: w}
	endpoint.handler.ServeHTTP(response, r)
	code := response.status
	if code == 0 {
		code = http.StatusOK
	}
	a.add(fmt.Sprintf("%s %s → %d (%s)", method, route, code, time.Since(start).Round(time.Millisecond)))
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
