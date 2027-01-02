package mcp

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/yogasw/wick/internal/accesstoken"
	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/mcp/handlers"
)

const (
	ticketLife  = time.Minute
	sessionLife = time.Hour
	idleLife    = 15 * time.Minute
)

// Only AuthMiddleware can establish a credential binding. Never derive it
// from tool arguments, a plugin-supplied owner, or a session header.
type bindingKey struct{}
type binding struct{ user, kind, id string }

type oauthReference interface {
	AuthenticateToken(context.Context, string) (*entity.OAuthToken, error)
	Revalidate(context.Context, string, string) error
}

func (m *AuthMiddleware) bindToken(ctx context.Context, token string) (binding, error) {
	if strings.HasPrefix(token, accesstoken.Prefix) {
		row, err := m.tokens.AuthenticateToken(ctx, token)
		if err != nil {
			return binding{}, err
		}
		return binding{row.UserID, "pat", row.ID}, nil
	}
	if oauth, ok := m.oauth.(oauthReference); ok {
		row, err := oauth.AuthenticateToken(ctx, token)
		if err != nil {
			return binding{}, err
		}
		return binding{row.UserID, "oauth", row.ID}, nil
	}
	id, err := m.resolveToken(ctx, token)
	return binding{user: id}, err
}

func (m *AuthMiddleware) recheck(ctx context.Context, b binding) bool {
	switch b.kind {
	case "pat":
		return m.tokens != nil && m.tokens.Revalidate(ctx, b.id, b.user) == nil
	case "oauth":
		oauth, ok := m.oauth.(oauthReference)
		return ok && oauth.Revalidate(ctx, b.id, b.user) == nil
	}
	return false
}

type lease struct {
	owner                   binding
	challenge               [32]byte
	deadline, last          time.Time
	session, ticket, handle string
	ctx                     context.Context
	cancel                  context.CancelFunc
	calls                   int
}

// Realtime stores only transient handles and verified credential row IDs.
// Its HTTP handler must be mounted behind the realtime service callback gate.
type Realtime struct {
	mu      sync.Mutex
	leases  map[string]*lease
	auth    *AuthMiddleware
	handler *Handler
	enabled func() bool
	skills  func(context.Context) (string, error)
	now     func() time.Time
}

// EnableRealtime wires the optional service before HTTP traffic starts.
func (h *Handler) EnableRealtime(auth *AuthMiddleware, enabled func() bool, skills func(context.Context) (string, error)) *Realtime {
	h.realtime = &Realtime{leases: make(map[string]*lease), auth: auth, handler: h, enabled: enabled, skills: skills, now: time.Now}
	return h.realtime
}

func (rt *Realtime) available(r *http.Request) bool {
	if rt == nil || handlers.SessionOf(r) != "" {
		return false
	}
	b, ok := r.Context().Value(bindingKey{}).(binding)
	return ok && b.id != "" && b.user != "" && b.user != InternalAgentUserID && rt.enabled()
}

func realtimeDescriptor() handlers.ToolDescriptor {
	return handlers.ToolDescriptor{
		Name:        "wick_realtime",
		Description: "Optional persistent WebSocket for repeated MCP calls and progress. Read skills first. Reuse a single connection and fall back to HTTP. Only the original direct MCP credential can open or close sessions.",
		InputSchema: map[string]any{"type": "object", "required": []string{"action"}, "additionalProperties": false, "properties": map[string]any{
			"action":    map[string]any{"type": "string", "enum": []string{"skills", "open", "status", "close"}},
			"challenge": map[string]any{"type": "string", "description": "For open, base64url SHA-256 of a fresh client verifier. Never send the verifier here."},
			"session":   map[string]any{"type": "string", "description": "Session identifier for status or close."},
		}},
	}
}

func randomHandle() string {
	var b [32]byte
	rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}

func (rt *Realtime) control(w http.ResponseWriter, r *http.Request, rsp handlers.Responder, req handlers.RPCRequest, args map[string]any, user string) {
	const tool = "wick_realtime"
	if !rt.available(r) {
		rsp.ToolError(w, req.ID, "requires direct authenticated MCP and the realtime service", tool)
		return
	}
	b := r.Context().Value(bindingKey{}).(binding)
	if b.user != user {
		rsp.ToolError(w, req.ID, "credential mismatch", tool)
		return
	}
	action, _ := args["action"].(string)
	session, _ := args["session"].(string)
	challenge, _ := args["challenge"].(string)
	w.Header().Set("Cache-Control", "no-store")
	var out any
	var err error
	switch action {
	case "skills":
		out, err = rt.skills(r.Context())
	case "open":
		out, err = rt.issue(b, challenge)
	case "status", "close":
		out, err = rt.inspect(b, session, action == "close")
	default:
		err = errors.New("unknown realtime action")
	}
	if err != nil {
		rsp.ToolError(w, req.ID, err.Error(), tool)
		return
	}
	rsp.ToolJSON(w, req.ID, out)
}

func (rt *Realtime) prune(now time.Time) {
	for key, l := range rt.leases {
		if !now.Before(l.deadline) || now.Sub(l.last) >= idleLife || l.ctx.Err() != nil {
			l.cancel()
			delete(rt.leases, key)
		}
	}
}

func (rt *Realtime) issue(b binding, challenge string) (map[string]any, error) {
	digest, err := base64.RawURLEncoding.Strict().DecodeString(challenge)
	if err != nil || len(digest) != 32 || len(challenge) != 43 {
		return nil, errors.New("expected a fresh S256 challenge")
	}
	if rt.handler.appURL == nil {
		return nil, errors.New("missing app URL")
	}
	u, err := url.Parse(rt.handler.appURL())
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.Trim(u.Path, "/") != "" {
		return nil, errors.New("realtime requires an HTTPS app origin")
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	now := rt.now()
	rt.prune(now)
	count := 0
	for _, l := range rt.leases {
		if l.owner.user == b.user {
			count++
		}
	}
	if len(rt.leases) >= 64 || count >= 4 {
		return nil, errors.New("realtime session limit reached")
	}
	ctx, cancel := context.WithCancel(context.Background())
	l := &lease{owner: b, challenge: [32]byte(digest), deadline: now.Add(ticketLife), last: now, session: randomHandle(), ticket: randomHandle(), ctx: ctx, cancel: cancel}
	rt.leases[l.session] = l
	return map[string]any{"url": "wss://" + u.Host + "/x/realtime/ws", "ticket": l.ticket, "session": l.session, "ticket_ttl": 60, "session_ttl": 3600, "idle_ttl": 900}, nil
}

func (rt *Realtime) inspect(b binding, session string, closeIt bool) (map[string]any, error) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.prune(rt.now())
	l := rt.leases[session]
	if l == nil || l.owner != b {
		return nil, errors.New("no such session")
	}
	if closeIt {
		l.cancel()
		delete(rt.leases, session)
		return map[string]any{"closed": true}, nil
	}
	return map[string]any{"connected": l.handle != "", "expires_at": l.deadline, "in_flight": l.calls}, nil
}

func (rt *Realtime) claim(session, ticket, verifier string) string {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	now := rt.now()
	rt.prune(now)
	l := rt.leases[session]
	if l == nil || l.ticket == "" || subtle.ConstantTimeCompare([]byte(ticket), []byte(l.ticket)) != 1 {
		return ""
	}
	proof := sha256.Sum256([]byte(verifier))
	if len(verifier) < 43 || len(verifier) > 128 || subtle.ConstantTimeCompare(proof[:], l.challenge[:]) != 1 {
		return ""
	}
	l.ticket = ""
	l.handle = randomHandle()
	l.deadline = now.Add(sessionLife)
	l.last = now
	return l.handle
}
