package mcp

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/yogasw/wick/internal/agents/askuser"
	agentconfig "github.com/yogasw/wick/internal/agents/config"
	agentpool "github.com/yogasw/wick/internal/agents/pool"
	"github.com/yogasw/wick/internal/agents/schedule"
	"github.com/yogasw/wick/internal/connectors"
	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/exchange"
	"github.com/yogasw/wick/internal/login"
	"github.com/yogasw/wick/internal/mcp/handlers"
	"gorm.io/gorm"
)

// supportedProtocolVersions lists every MCP revision this server can speak,
// newest first. latestProtocolVersion is returned when the client requests
// one we don't support, per spec §lifecycle.
var supportedProtocolVersions = []string{"2025-03-26", "2024-11-05"}

const latestProtocolVersion = "2025-03-26"

// Handler wires the MCP JSON-RPC surface — tools/list, tools/call, initialize.
// Bearer auth is applied by AuthMiddleware before this handler runs.
//
// Tool surface uses a meta-tool pattern: three stable tools (wick_list,
// wick_search, wick_execute) let the LLM discover connectors at runtime.
// Adding/removing connectors never changes the cached tool list.
type Handler struct {
	exchange   *exchange.Service
	connectors *connectors.Service
	version    string
	commit     string
	buildTime  string
	wickRoot   string // project root; set for CLI (stdio), empty for HTTP
	// appURL returns the live base URL at request time. Used to build
	// absolute redirect links for wick_encrypt / wick_decrypt.
	appURL func() string
	// askUsers handles the ask_user MCP tool (and wick_session_workspace
	// configure/add modals). In the HTTP server it's the in-process
	// askuser.Manager; in stdio mode it's an askuser.SocketAsker that
	// forwards to the running server over the askuser unix socket.
	// nil = tool returns an error.
	askUsers askuser.Asker
	// askUserAllowed is the policy check for ask_user / wick_session_workspace
	// asks, resolved per session origin (see api.askUserPolicy). The
	// argument is the request's session_id. nil = always allowed
	// (tests).
	askUserAllowed func(sessionID string) (bool, string)
	// pool is wired for wick_switch_provider and wick_kill_session.
	// nil in stdio mode and tests.
	pool   *agentpool.Pool
	layout agentconfig.Layout
	// accountQuota reads the provider ACCOUNT's remaining quota for
	// wick_usage — the 5-hour / weekly limits, not the token ledger. The
	// probe cache behind it lives in the agents tool, so the server
	// supplies the reader. nil in stdio mode and tests.
	accountQuota handlers.AccountQuotaFn
	// refreshSession reloads one session into the in-memory registry
	// after a handler mutates its meta on disk (wick_set_title). nil in
	// stdio mode and tests — the disk write still lands; only the live
	// dashboard cache misses the update until the next reload.
	refreshSession func(id string) error
	// threadListen backs wick_slack_listen (the channel registry). nil in
	// stdio mode and tests: the tool then says it is unavailable.
	threadListen handlers.ThreadListenFn
	// db is passed to wick_info so it can surface DB status/type.
	// May be nil (tests, smoke mode); handlers.WickInfo reports
	// "disabled" in that case. DSN is never exposed.
	db *gorm.DB
	// schedule backs wick_schedule_message (create/list/cancel future
	// message injections). nil in stdio mode and tests — the tool then
	// reports scheduling unavailable.
	schedule *schedule.Store
}

func NewHandler(c *connectors.Service) *Handler {
	return &Handler{connectors: c, version: "dev", commit: "", buildTime: "unknown"}
}

func (h *Handler) WithAppURL(get func() string) *Handler {
	h.appURL = get
	return h
}

func (h *Handler) WithWickRoot(root string) *Handler {
	h.wickRoot = root
	return h
}

func (h *Handler) WithAskUser(m askuser.Asker) *Handler {
	h.askUsers = m
	return h
}

func (h *Handler) WithAskUserPolicy(fn func(sessionID string) (bool, string)) *Handler {
	h.askUserAllowed = fn
	return h
}

func (h *Handler) WithPool(p *agentpool.Pool, layout agentconfig.Layout) *Handler {
	h.pool = p
	h.layout = layout
	return h
}

// WithAccountQuota wires the provider account quota reader — what
// wick_usage reports beside the token ledger. Optional: without it the
// tool omits the account section rather than guessing at one.
func (h *Handler) WithAccountQuota(fn handlers.AccountQuotaFn) *Handler {
	h.accountQuota = fn
	return h
}

func (h *Handler) WithDB(db *gorm.DB) *Handler {
	h.db = db
	return h
}

// WithSchedule wires the scheduled-message store that backs
// wick_schedule_message. nil (stdio/tests) disables the tool.
func (h *Handler) WithSchedule(s *schedule.Store) *Handler {
	h.schedule = s
	return h
}

// WithLayout wires the agents storage layout without a pool — stdio
// mode needs it for the session-scoped tools (wick_session_info,
// wick_set_title, wick_session_workspace) even though no agent pool
// runs in that process.
func (h *Handler) WithLayout(l agentconfig.Layout) *Handler {
	h.layout = l
	return h
}

// WithRefreshSession wires the registry-refresh callback used by
// wick_set_title to keep the dashboard's in-memory session cache in
// sync after the title is written to disk.
func (h *Handler) WithRefreshSession(fn func(id string) error) *Handler {
	h.refreshSession = fn
	return h
}

// WithThreadListen wires wick_slack_listen to the channel registry.
func (h *Handler) WithThreadListen(fn handlers.ThreadListenFn) *Handler {
	h.threadListen = fn
	return h
}

func (h *Handler) WithBuildInfo(version, commit, buildTime string) *Handler {
	h.version = version
	if len(commit) > 8 {
		commit = commit[:8]
	}
	h.commit = commit
	h.buildTime = buildTime
	return h
}

func (h *Handler) serverVersion() string {
	if h.commit != "" && h.commit != "dev" {
		return h.version + " (" + h.commit + ")"
	}
	return h.version
}

// responder builds the Responder the handlers subpackage uses to write
// JSON-RPC responses without importing the unexported write helpers.
func (h *Handler) responder() handlers.Responder {
	return handlers.Responder{
		WriteResult: writeRPCResult,
		WriteError:  writeRPCError,
	}
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Streamable HTTP transport (MCP spec 2025-03-26): POST carries
	// JSON-RPC, GET opens the server→client SSE channel the client needs
	// to complete its handshake, DELETE tears the session down.
	switch r.Method {
	case http.MethodPost:
		h.handlePost(w, r)
	case http.MethodGet:
		h.handleGetStream(w, r)
	case http.MethodDelete:
		// Stateless server — no per-session resources to free. Ack so
		// the client's teardown succeeds instead of seeing a 404/405.
		w.WriteHeader(http.StatusOK)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleGetStream holds open the server→client SSE channel. wick emits no
// server-initiated messages, so the stream just heartbeats until the
// client disconnects — but its presence is what lets the client's
// Streamable-HTTP handshake finish and register the tools.
func (h *Handler) handleGetStream(w http.ResponseWriter, r *http.Request) {
	if sid := r.Header.Get("Mcp-Session-Id"); sid != "" {
		w.Header().Set("Mcp-Session-Id", sid)
	}
	sess, ok := newSSESession(w)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	defer sess.close()
	ticker := time.NewTicker(sseHeartbeatInterval)
	defer ticker.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
			sess.writeKeepalive()
		}
	}
}

// newSessionID mints an opaque id for the Mcp-Session-Id header. The
// server is stateless (each POST is self-contained), so the id is only
// for client-side correlation of its GET stream with its session.
func newSessionID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "wick"
	}
	return hex.EncodeToString(b)
}

func (h *Handler) handlePost(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		writeRPCError(w, nil, errParseError, "could not read request", nil)
		return
	}
	defer r.Body.Close()

	var req rpcRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeRPCError(w, nil, errParseError, "invalid JSON", nil)
		return
	}
	if req.JSONRPC != "2.0" {
		writeRPCError(w, req.ID, errInvalidRequest, "jsonrpc must be 2.0", nil)
		return
	}
	if req.isNotification() {
		w.WriteHeader(http.StatusAccepted)
		return
	}

	// Streamable HTTP (spec 2025-03-26): SSE for tools/call when client accepts it.
	if req.Method == "tools/call" && wantsSSE(r) {
		h.handleToolsCallSSE(w, r, req)
		return
	}

	switch req.Method {
	case "initialize":
		h.handleInitialize(w, r, req)
	case "tools/list":
		h.handleToolsList(w, r, req)
	case "tools/call":
		h.handleToolsCall(w, r, req)
	case "ping":
		writeRPCResult(w, req.ID, struct{}{})
	default:
		writeRPCError(w, req.ID, errMethodNotFound, "unknown method: "+req.Method, nil)
	}
}

// ── initialize ───────────────────────────────────────────────────────

type initializeResult struct {
	ProtocolVersion string             `json:"protocolVersion"`
	ServerInfo      serverInfo         `json:"serverInfo"`
	Capabilities    serverCapabilities `json:"capabilities"`
	Instructions    string             `json:"instructions,omitempty"`
}

type serverInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type serverCapabilities struct {
	Tools toolsCapability `json:"tools"`
}

type toolsCapability struct {
	ListChanged bool `json:"listChanged"`
}

type initializeParams struct {
	ProtocolVersion string `json:"protocolVersion"`
}

func (h *Handler) handleInitialize(w http.ResponseWriter, _ *http.Request, req rpcRequest) {
	w.Header().Set("Mcp-Session-Id", newSessionID())
	var p initializeParams
	_ = json.Unmarshal(req.Params, &p)
	writeRPCResult(w, req.ID, initializeResult{
		ProtocolVersion: negotiateProtocolVersion(p.ProtocolVersion),
		ServerInfo:      serverInfo{Name: "wick", Version: h.serverVersion()},
		Capabilities:    serverCapabilities{Tools: toolsCapability{ListChanged: false}},
		Instructions:    serverInstructions,
	})
}

func negotiateProtocolVersion(requested string) string {
	for _, v := range supportedProtocolVersions {
		if v == requested {
			return v
		}
	}
	return latestProtocolVersion
}

// ── tools/list ───────────────────────────────────────────────────────

func (h *Handler) handleToolsList(w http.ResponseWriter, r *http.Request, req rpcRequest) {
	tools := handlers.MetaToolDescriptors()
	// Two connectors also surface their ops as top-level tools:
	// wickmanager (admin) and sub-agents (delegation). Both stay real
	// connector rows — wick_list discovery, the admin page, tag
	// visibility and connector_runs audit hang off the row — the
	// top-level names just skip the wick_get→wick_execute hop for ops
	// hot enough to be called every turn.
	if user := login.GetUser(r.Context()); user != nil {
		tagIDs := login.GetUserTagIDs(r.Context())
		tools = append(tools, handlers.WickManagerToolDescriptors(r.Context(), h.connectors, tagIDs, user.IsAdmin())...)
		tools = append(tools, handlers.SubAgentsToolDescriptors(r.Context(), h.connectors, tagIDs, user.IsAdmin())...)
		tools = append(tools, handlers.TeamToolDescriptors(r.Context(), h.connectors, tagIDs, user.IsAdmin())...)
	}
	tools = accessRequestTools(tools, handlers.SessionOf(r))
	writeRPCResult(w, req.ID, handlers.ToolListResult{Tools: featureAllowedTools(r.Context(), tools)})
}

// accessRequestTools drops wick_request_access unless the session's
// project turned access requests on: elsewhere nothing about them shows.
func accessRequestTools(tools []handlers.ToolDescriptor, sessionID string) []handlers.ToolDescriptor {
	if handlers.AccessRequestListed(sessionID) {
		return tools
	}
	kept := tools[:0:0]
	for _, t := range tools {
		if t.Name != "wick_request_access" {
			kept = append(kept, t)
		}
	}
	return kept
}

// featureAllowedTools drops the tools an agent's switched-off features
// cover. Without an agent scope on ctx it returns tools unchanged.
func featureAllowedTools(ctx context.Context, tools []handlers.ToolDescriptor) []handlers.ToolDescriptor {
	out := tools[:0:0]
	for _, t := range tools {
		if connectors.ToolAllowed(ctx, t.Name) {
			out = append(out, t)
		}
	}
	return out
}

// ── tools/call ───────────────────────────────────────────────────────

type toolCallParams struct {
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments"`
	Meta      *callMeta      `json:"_meta,omitempty"`
}

type callMeta struct {
	ProgressToken json.RawMessage `json:"progressToken,omitempty"`
}

// type aliases for test files in this package.
type listResult = handlers.ListResult
type toolListResult = handlers.ToolListResult

func (h *Handler) handleToolsCall(w http.ResponseWriter, r *http.Request, req rpcRequest) {
	user := login.GetUser(r.Context())
	if user == nil {
		writeRPCError(w, req.ID, errInternal, "no authenticated user on context", nil)
		return
	}
	tagIDs := login.GetUserTagIDs(r.Context())

	var p toolCallParams
	if err := json.Unmarshal(req.Params, &p); err != nil {
		writeRPCError(w, req.ID, errInvalidParams, "invalid params: "+err.Error(), nil)
		return
	}

	rsp := h.responder()
	hreq := handlers.RPCRequest{ID: req.ID, Params: req.Params}
	h.dispatchTool(w, r, hreq, rsp, p.Name, p.Arguments, user, tagIDs)
}

// sessionSender exposes the pool's message delivery to wick_compact, or
// nil when no pool runs in this process (stdio, tests) — the tool then
// reports itself unavailable instead of silently doing nothing.
func (h *Handler) sessionSender() handlers.SessionSender {
	if h.pool == nil {
		return nil
	}
	return h.pool.Send
}

// dispatchTool routes one tool call to its handler. Extracted from
// handleToolsCall so the in-process agent path (CallAgentTool, used by
// the built-in wick provider) shares the exact same routing + handlers
// as the HTTP MCP transport — one dispatch, no drift.
func (h *Handler) dispatchTool(w http.ResponseWriter, r *http.Request, hreq handlers.RPCRequest, rsp handlers.Responder, name string, args map[string]any, user *entity.User, tagIDs []string) {
	// An agent's switched-off feature takes its tools away at dispatch
	// too, not only from tools/list: a client may call a name it was
	// never shown.
	if !connectors.ToolAllowed(r.Context(), name) {
		rsp.ToolError(w, hreq.ID, "tool "+name+" is switched off for this agent", name)
		return
	}
	switch name {
	case "wick_list":
		handlers.WickList(w, r, hreq, rsp, h.connectors, h.layout, args, tagIDs, user)
	case "wick_search":
		handlers.WickSearch(w, r, hreq, rsp, h.connectors, h.layout, args, tagIDs, user.IsAdmin())
	case "wick_get":
		handlers.WickGet(w, r, hreq, rsp, h.connectors, h.layout, args, tagIDs, user.IsAdmin())
	case "wick_execute":
		handlers.WickExecute(w, r, hreq, rsp, h.connectors, h.layout, args, user, tagIDs)
	case "wick_run_code":
		handlers.WickRunCode(w, r, hreq, rsp, h.connectors, h.layout, args, user, tagIDs)
	case "wick_info":
		handlers.WickInfo(w, hreq, rsp, h.version, h.commit, h.buildTime, h.wickRoot, h.db)
	case "wick_exchange":
		if h.exchange == nil || user == nil || !user.Approved || user.ID == "" || user.ID == "wick-agent-internal" || login.IsScopedPrincipal(r.Context()) {
			rsp.ToolError(w, hreq.ID, "requires a signed-in Wick account", name)
			return
		}
		origin := ""
		if h.appURL != nil {
			origin = h.appURL()
		}
		rec, err := h.exchange.Control(r.Context(), user.ID, origin, args)
		if err != nil {
			rsp.ToolError(w, hreq.ID, err.Error(), name)
			return
		}
		rsp.ToolJSON(w, hreq.ID, rec)
	case "wick_encrypt":
		handlers.WickEncrypt(w, hreq, rsp, func(s string) string { return handlers.EncfieldsURL(h.appURL, s) })
	case "wick_decrypt":
		handlers.WickDecrypt(w, hreq, rsp, func(s string) string { return handlers.EncfieldsURL(h.appURL, s) })
	case "todo":
		handlers.WickTodo(w, r, hreq, rsp, h.layout, args)
	case "ask_user":
		handlers.AskUser(w, r, hreq, rsp, h.askUsers, h.askUserAllowed, args)
	case "wick_session_workspace":
		handlers.WickSessionWorkspace(w, r, hreq, rsp, h.connectors, h.layout, h.askUsers, h.askUserAllowed, args, user, tagIDs)
	case "wick_list_providers":
		handlers.WickListProviders(w, hreq, rsp, h.layout, args)
	case "wick_skill_list":
		handlers.WickSkillList(w, hreq, rsp)
	case "wick_skill_sync":
		handlers.WickSkillSync(w, r, hreq, rsp)
	case "wick_me":
		handlers.WickMe(w, r, hreq, rsp)
	case "wick_session_info":
		handlers.WickSessionInfo(w, r, hreq, rsp, h.layout, args)
	case "wick_set_title":
		handlers.WickSetTitle(w, r, hreq, rsp, h.layout, h.refreshSession, args)
	case "wick_slack_listen":
		handlers.WickSlackListen(w, r, hreq, rsp, h.layout, h.threadListen, args)
	case "wick_session_link":
		handlers.WickSessionLink(w, r, hreq, rsp, h.layout, h.refreshSession, args)
	case "wick_session_model":
		handlers.WickSessionModel(w, r, hreq, rsp, h.layout, args)
	case "wick_roles":
		handlers.WickRoles(w, r, hreq, rsp)
	case "wick_roles_set":
		handlers.WickRolesSet(w, r, hreq, rsp, args)
	case "wick_request_access":
		handlers.WickRequestAccess(w, r, hreq, rsp, args)
	// Tickets, notes and the source-repo selection are connectors
	// (internal/connectors/{tickets,notes,source}), not meta-tools: a
	// connector is taggable and auditable per user, which a hard-coded
	// tool is not, and each op keeps its own name and schema instead of
	// being an action string on one overloaded tool.
	case "wick_context":
		handlers.WickContext(w, r, hreq, rsp, h.layout, args)
	case "wick_usage":
		handlers.WickUsage(w, r, hreq, rsp, h.layout, h.accountQuota, args)
	case "wick_compact":
		handlers.WickCompact(w, r, hreq, rsp, h.layout, h.sessionSender(), args)
	case "wick_cli_token":
		handlers.WickCLIToken(w, r, hreq, rsp, h.layout, args)
	case "wick_schedule_message":
		handlers.WickScheduleMessage(w, r, hreq, rsp, h.schedule, h.layout, args, user)
	default:
		switch {
		case strings.HasPrefix(name, handlers.WickManagerPrefix):
			handlers.WickManagerExecute(w, r, hreq, rsp, h.connectors, name, args, user, tagIDs)
		case strings.HasPrefix(name, handlers.SubAgentsPrefix):
			handlers.SubAgentsExecute(w, r, hreq, rsp, h.connectors, h.layout, name, args, user, tagIDs)
		case strings.HasPrefix(name, handlers.TeamPrefix):
			handlers.TeamExecute(w, r, hreq, rsp, h.connectors, h.layout, name, args, user, tagIDs)
		default:
			rsp.WriteError(w, hreq.ID, errInvalidParams, "unknown tool: "+name, nil)
		}
	}
}

// WithExchange enables owner-bound browser and terminal transfers.
func (h *Handler) WithExchange(s *exchange.Service) *Handler {
	h.exchange = s
	return h
}
