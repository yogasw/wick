package mcp

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/yogasw/wick/internal/mcp/handlers"
	plugin "github.com/yogasw/wick/internal/services/plugin"
)

const servicePrefix = "wick_service_"
const delegateScope = "mcp.delegate"

// A service only receives authority when a direct caller explicitly opens
// a delegation. A service token or a caller-supplied user ID alone never works.
type serviceTools struct {
	host    *plugin.Host
	auth    *AuthMiddleware
	handler *Handler
	mu      sync.Mutex
	grants  map[string]*grant
}
type grant struct {
	key    string
	owner  binding
	ctx    context.Context
	cancel context.CancelFunc
	calls  int
}

func (h *Handler) EnableServiceTools(host *plugin.Host, auth *AuthMiddleware) {
	if host == nil || host.Tokens == nil {
		return
	}
	h.services = &serviceTools{host: host, auth: auth, handler: h, grants: make(map[string]*grant)}
	host.HandleCallback("POST /api/mcp", delegateScope, h.services)
}

func direct(r *http.Request) (binding, bool) {
	b, ok := r.Context().Value(bindingKey{}).(binding)
	return b, ok && b.id != "" && b.user != "" && b.user != InternalAgentUserID && handlers.SessionOf(r) == ""
}

func (s *serviceTools) available(svc *plugin.Service) bool {
	if !slices.Contains(svc.Manifest.CallbackScopes, delegateScope) || s.host.Tokens.CallbackRevoked(svc.Key) {
		return false
	}
	switch svc.Sup.Status().State {
	case plugin.StateSleeping, plugin.StateStarting:
		return true
	case plugin.StateRunning:
		return s.host.Tokens.CallbackContext(svc.Key) != nil
	}
	return false
}

func (s *serviceTools) list(r *http.Request) []handlers.ToolDescriptor {
	if _, ok := direct(r); s == nil || !ok {
		return nil
	}
	var out []handlers.ToolDescriptor
	for _, svc := range s.host.List() {
		if !s.available(svc) {
			continue
		}
		out = append(out, handlers.ToolDescriptor{Name: servicePrefix + svc.Key, Description: svc.Manifest.Meta.Description,
			InputSchema: map[string]any{"type": "object", "required": []string{"action"}, "properties": map[string]any{
				"action": map[string]string{"type": "string", "description": "Read skills first. Only open grants access under your MCP identity."},
				"input":  map[string]string{"type": "object", "description": "Service-specific arguments described by skills."}}, "additionalProperties": false}})
	}
	return out
}

func (s *serviceTools) call(w http.ResponseWriter, r *http.Request, rsp handlers.Responder, req handlers.RPCRequest, key string, args map[string]any, user string) {
	w.Header().Set("Cache-Control", "no-store")
	fail := func() { rsp.ToolError(w, req.ID, "service unavailable or request denied", servicePrefix+key) }
	b, ok := direct(r)
	if !ok || s == nil || b.user != user {
		fail()
		return
	}
	svc, ok := s.host.Get(key)
	action, _ := args["action"].(string)
	if !ok || !s.available(svc) || action == "" {
		fail()
		return
	}
	transport, err := svc.Sup.Transport()
	if err != nil {
		fail()
		return
	}
	process := s.host.Tokens.CallbackContext(key)
	if process == nil {
		fail()
		return
	}
	// Keep trusted fields separate from all untrusted arguments.
	payload := map[string]any{"action": action, "input": args["input"], "user": b.user, "kind": b.kind, "credential": b.id}
	var handle string
	if action == "open" {
		handle = s.issue(process, key, b)
		if handle == "" {
			fail()
			return
		}
		defer func() {
			if handle != "" {
				s.release(handle)
			}
		}()
		payload["grant"] = handle
	}
	data, err := json.Marshal(payload)
	if err != nil {
		fail()
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	stop := context.AfterFunc(process, cancel)
	defer stop()
	request, err := http.NewRequestWithContext(ctx, "POST", "http://plugin/_wick/mcp", bytes.NewReader(data))
	if err != nil {
		fail()
		return
	}
	request.Header.Set("Content-Type", "application/json")
	res, err := transport.RoundTrip(request)
	if err != nil {
		fail()
		return
	}
	defer res.Body.Close()
	data, err = io.ReadAll(io.LimitReader(res.Body, 65537))
	var result any
	if err != nil || res.StatusCode != 200 || len(data) > 65536 || json.Unmarshal(data, &result) != nil || ctx.Err() != nil || process.Err() != nil {
		fail()
		return
	}
	handle = ""
	rsp.ToolJSON(w, req.ID, result)
}

func (s *serviceTools) issue(process context.Context, key string, b binding) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	count := 0
	for id, g := range s.grants {
		if g.ctx.Err() != nil {
			delete(s.grants, id)
			continue
		}
		if g.owner.user == b.user {
			count++
		}
	}
	if process.Err() != nil || count >= 4 || len(s.grants) >= 64 {
		return ""
	}
	var raw [32]byte
	rand.Read(raw[:])
	id := base64.RawURLEncoding.EncodeToString(raw[:])
	ctx, cancel := context.WithTimeout(process, time.Hour)
	s.grants[id] = &grant{key: key, owner: b, ctx: ctx, cancel: cancel}
	context.AfterFunc(ctx, func() { s.release(id) })
	return id
}

func (s *serviceTools) release(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if g := s.grants[id]; g != nil {
		delete(s.grants, id)
		g.cancel()
	}
}

func (s *serviceTools) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	caller, ok := plugin.CallerFrom(r.Context())
	svc, installed := s.host.Get(caller.Key)
	if !ok || !installed || !s.available(svc) || svc.Sup.Status().State != plugin.StateRunning {
		w.WriteHeader(403)
		return
	}
	id := r.Header.Get("Mcp-Grant")
	action := r.Header.Get("Mcp-Action")
	s.mu.Lock()
	g := s.grants[id]
	if g == nil || g.key != caller.Key || g.ctx.Err() != nil {
		s.mu.Unlock()
		w.WriteHeader(401)
		return
	}
	if action == "forward" {
		if g.calls >= 8 {
			s.mu.Unlock()
			w.WriteHeader(429)
			return
		}
		g.calls++
		defer func() { s.mu.Lock(); g.calls--; s.mu.Unlock() }()
	}
	s.mu.Unlock()
	if action == "release" {
		s.release(id)
		w.WriteHeader(204)
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	stop := context.AfterFunc(g.ctx, cancel)
	defer stop()
	if !s.auth.recheck(ctx, g.owner) {
		if ctx.Err() == nil {
			s.release(id)
		}
		w.WriteHeader(401)
		return
	}
	ctx, rejection := s.auth.userContext(ctx, g.owner.user)
	if rejection != "" || ctx.Err() != nil || g.ctx.Err() != nil {
		if rejection != "" && ctx.Err() == nil {
			s.release(id)
		}
		w.WriteHeader(401)
		return
	}
	switch action {
	case "check":
		w.WriteHeader(204)
	case "forward":
		// No original bearer, client headers or issuer binding enter the dispatcher.
		req, err := http.NewRequestWithContext(ctx, "POST", "/mcp", http.MaxBytesReader(w, r.Body, 1<<20))
		if err != nil {
			w.WriteHeader(400)
			return
		}
		req.RemoteAddr = r.RemoteAddr
		req.Header.Set("User-Agent", servicePrefix+caller.Key)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		s.handler.ServeHTTP(w, req)
	default:
		w.WriteHeader(400)
	}
}
