package agy

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/rs/zerolog/log"
)

// acp.go drives `agy acp` (Agent Client Protocol, JSON-RPC over stdio) and
// presents it to wick as the stream-json process the rest of the agy code
// already speaks: wick writes {"event":"user",...} lines to Stdin and reads
// init / step_update / result lines from Stdout (see event.AgyParser).
//
// ACP is used because it is the only agy mode that takes MCP servers per
// session, headers included: wick's MCP bearer is unique per wick session
// and must never be shared through agy's user-level mcp_config.json.

// acpPlan is what the adapter sets on the ACP session after it opens.
type acpPlan struct {
	ResumeID string
	Model    string // full agy model id, "" = agy's default
	Effort   string // thought_level, only for models that take it apart from the id
	Cwd      string
	// MCPURL / MCPToken register wick's MCP server for this session only,
	// under MCPName (unique per wick session: agy caches each server's
	// tool schemas in a user-level folder named after it).
	MCPURL   string
	MCPToken string
	MCPName  string
	// AllowTools answers agy's permission requests with "allow"; without it
	// they are rejected (no human can answer them headless).
	AllowTools bool
}

type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *rpcError) Error() string { return fmt.Sprintf("%s (code %d)", e.Message, e.Code) }

// acpAdapter bridges one agy ACP process and wick's stream-json pipes.
type acpAdapter struct {
	plan   acpPlan
	toAgy  io.WriteCloser // agy's stdin
	outMu  sync.Mutex
	toWick io.Writer // the stream wick reads
	agyMu  sync.Mutex

	nextID  atomic.Int64
	pendMu  sync.Mutex
	pending map[int64]chan rpcMessage

	sessionID string

	stepMu sync.Mutex
	steps  map[string]int
	tools  map[string]acpTool
	nstep  int

	usageMu sync.Mutex
	usage   acpCumulative
}

func (a *acpAdapter) usageSnapshot() acpCumulative {
	a.usageMu.Lock()
	defer a.usageMu.Unlock()
	return a.usage
}

type acpTool struct {
	name  string
	input json.RawMessage
}

type acpCumulative struct {
	Input     int `json:"input_tokens"`
	Output    int `json:"output_tokens"`
	Thinking  int `json:"thinking_tokens"`
	CacheRead int `json:"cache_read_tokens"`
	Total     int `json:"total_tokens"`
}

func newACPAdapter(plan acpPlan, toAgy io.WriteCloser, toWick io.Writer) *acpAdapter {
	return &acpAdapter{
		plan: plan, toAgy: toAgy, toWick: toWick,
		pending: map[int64]chan rpcMessage{},
		steps:   map[string]int{}, tools: map[string]acpTool{},
	}
}

// readAgy consumes agy's stdout until EOF: responses go to their caller,
// session updates become stream-json lines, agent requests are answered.
// Every pending call is failed when the stream ends.
func (a *acpAdapter) readAgy(r io.Reader) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 256*1024), 64<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var m rpcMessage
		if json.Unmarshal([]byte(line), &m) != nil {
			continue
		}
		switch {
		case m.Method == "" && len(m.ID) > 0:
			id, err := strconv.ParseInt(string(m.ID), 10, 64)
			if err != nil {
				continue
			}
			a.pendMu.Lock()
			ch := a.pending[id]
			delete(a.pending, id)
			a.pendMu.Unlock()
			if ch != nil {
				ch <- m
			}
		case m.Method != "" && len(m.ID) > 0:
			// Answered off the read loop: writing to agy while agy is
			// itself blocked writing to us would deadlock both.
			go a.answerRequest(m)
		case m.Method == "session/update":
			a.onUpdate(m.Params)
		}
	}
	a.pendMu.Lock()
	for id, ch := range a.pending {
		ch <- rpcMessage{Error: &rpcError{Code: -32000, Message: "agy exited"}}
		delete(a.pending, id)
	}
	a.pendMu.Unlock()
}

func (a *acpAdapter) sendAgy(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	a.agyMu.Lock()
	defer a.agyMu.Unlock()
	_, err = a.toAgy.Write(append(b, '\n'))
	return err
}

// call sends one request and waits for its response.
func (a *acpAdapter) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := a.nextID.Add(1)
	ch := make(chan rpcMessage, 1)
	a.pendMu.Lock()
	a.pending[id] = ch
	a.pendMu.Unlock()
	if err := a.sendAgy(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
		a.pendMu.Lock()
		delete(a.pending, id)
		a.pendMu.Unlock()
		return nil, err
	}
	select {
	case m := <-ch:
		if m.Error != nil {
			return nil, m.Error
		}
		return m.Result, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (a *acpAdapter) answerRequest(m rpcMessage) {
	if m.Method != "session/request_permission" {
		_ = a.sendAgy(map[string]any{"jsonrpc": "2.0", "id": m.ID,
			"error": map[string]any{"code": -32601, "message": "method not supported by wick"}})
		return
	}
	var p struct {
		Options []struct {
			OptionID string `json:"optionId"`
			Kind     string `json:"kind"`
		} `json:"options"`
	}
	_ = json.Unmarshal(m.Params, &p)
	want := "reject"
	if a.plan.AllowTools {
		want = "allow"
	}
	choice := ""
	for _, o := range p.Options {
		if strings.HasPrefix(o.Kind, want) {
			choice = o.OptionID
			break
		}
	}
	outcome := map[string]any{"outcome": "cancelled"}
	if choice != "" {
		outcome = map[string]any{"outcome": "selected", "optionId": choice}
	}
	_ = a.sendAgy(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": map[string]any{"outcome": outcome}})
}

// emit writes one stream-json line for wick.
func (a *acpAdapter) emit(v any) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	a.outMu.Lock()
	defer a.outMu.Unlock()
	_, _ = a.toWick.Write(append(b, '\n'))
}

func (a *acpAdapter) emitError(text string) {
	a.emit(map[string]any{"event": "error", "error": text})
}

// mcpServers is the per-session server list: wick's own, with this
// session's bearer in the header.
func (a *acpAdapter) mcpServers() []any {
	if a.plan.MCPURL == "" || a.plan.MCPToken == "" {
		return []any{}
	}
	return []any{map[string]any{
		"type": "http", "name": firstNonEmpty(a.plan.MCPName, mcpServerName), "url": a.plan.MCPURL,
		"headers": []any{map[string]any{"name": "Authorization", "value": "Bearer " + a.plan.MCPToken}},
	}}
}

// open runs initialize and opens (or resumes) the session, then applies
// the model and effort. A resume agy refuses falls back to a new session.
func (a *acpAdapter) open(ctx context.Context) error {
	if _, err := a.call(ctx, "initialize", map[string]any{
		"protocolVersion": 1,
		"clientCapabilities": map[string]any{
			"fs":       map[string]any{"readTextFile": false, "writeTextFile": false},
			"terminal": false,
		},
	}); err != nil {
		return fmt.Errorf("agy acp initialize: %w", err)
	}
	params := map[string]any{"cwd": a.plan.Cwd, "mcpServers": a.mcpServers()}
	var res json.RawMessage
	var err error
	if a.plan.ResumeID != "" {
		resume := map[string]any{"sessionId": a.plan.ResumeID}
		for k, v := range params {
			resume[k] = v
		}
		if res, err = a.call(ctx, "session/resume", resume); err == nil {
			a.sessionID = a.plan.ResumeID
		} else {
			log.Warn().Err(err).Str("conversation", a.plan.ResumeID).
				Msg("agents.spawn: agy could not resume the conversation; starting a new one")
		}
	}
	if a.sessionID == "" {
		if res, err = a.call(ctx, "session/new", params); err != nil {
			return fmt.Errorf("agy acp session/new: %w", err)
		}
		var s struct {
			SessionID string `json:"sessionId"`
		}
		if err := json.Unmarshal(res, &s); err != nil || s.SessionID == "" {
			return errors.New("agy acp session/new: no sessionId in reply")
		}
		a.sessionID = s.SessionID
	}
	model := a.plan.Model
	if model != "" {
		if _, err := a.call(ctx, "session/set_model", map[string]any{"sessionId": a.sessionID, "modelId": model}); err != nil {
			log.Warn().Err(err).Str("model", model).Msg("agents.spawn: agy refused the model; keeping its default")
			model = ""
		}
	}
	if a.plan.Effort != "" {
		if _, err := a.call(ctx, "session/set_config_option", map[string]any{
			"sessionId": a.sessionID, "configId": "thought_level", "value": a.plan.Effort,
		}); err != nil {
			log.Warn().Err(err).Str("effort", a.plan.Effort).Msg("agents.spawn: agy refused the effort; keeping its default")
		}
	}
	if model == "" {
		model = currentModel(res)
	}
	a.emit(map[string]any{"event": "init", "conversation_id": a.sessionID, "init": map[string]any{"model": model}})
	return nil
}

func currentModel(res json.RawMessage) string {
	var s struct {
		Models struct {
			CurrentModelID string `json:"currentModelId"`
		} `json:"models"`
	}
	_ = json.Unmarshal(res, &s)
	return s.Models.CurrentModelID
}

// queueWick reads wick's lines from the moment the process starts, so a
// first message written before the session is open never blocks the
// writer (an OS pipe would have buffered it). The channel closes at EOF.
func queueWick(r io.Reader) <-chan string {
	ch := make(chan string, 256)
	go func() {
		defer close(ch)
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 0, 256*1024), 64<<20)
		for sc.Scan() {
			ch <- sc.Text()
		}
	}()
	return ch
}

// serveWick sends each user line to agy as soon as it arrives, until the
// queue closes. A line that arrives while a prompt runs steers that turn
// (agy folds a new session/prompt into the running one and answers the
// older prompt at once), which is what wick means by a mid-turn send. The
// result line is held until no prompt is outstanding: a result per prompt
// would tell wick the turn ended while later messages were still being
// worked on, and a pool that then stopped the process lost them. The
// first failed prompt of a turn is the result reported.
func (a *acpAdapter) serveWick(ctx context.Context, lines <-chan string) {
	var (
		mu          sync.Mutex
		outstanding int
		failed      map[string]any
		wg          sync.WaitGroup
	)
	for line := range lines {
		text, ok := userText(line)
		if !ok {
			continue
		}
		mu.Lock()
		outstanding++
		mu.Unlock()
		wg.Add(1)
		go func(text string) {
			defer wg.Done()
			res := a.prompt(ctx, text)
			mu.Lock()
			defer mu.Unlock()
			outstanding--
			if failed == nil && res["status"] != "SUCCESS" {
				failed = res
			}
			if outstanding > 0 {
				return // the turn goes on with a later prompt
			}
			if failed != nil {
				res = failed
				res["usage"] = a.usageSnapshot()
			}
			failed = nil
			a.emit(map[string]any{"event": "result", "result": res})
		}(text)
	}
	wg.Wait()
}

// userText pulls the message out of {"event":"user","message":{"content":...}}.
func userText(line string) (string, bool) {
	line = strings.TrimSpace(line)
	if line == "" {
		return "", false
	}
	var m struct {
		Event   string `json:"event"`
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal([]byte(line), &m) != nil || m.Event != "user" {
		return "", false
	}
	return m.Message.Content, true
}

// prompt runs one session/prompt and returns its stream-json result
// (cumulative usage); serveWick decides when to emit it.
func (a *acpAdapter) prompt(ctx context.Context, text string) map[string]any {
	res, err := a.call(ctx, "session/prompt", map[string]any{
		"sessionId": a.sessionID,
		"prompt":    []any{map[string]any{"type": "text", "text": text}},
	})
	if err != nil {
		return map[string]any{
			"conversation_id": a.sessionID, "status": "ERROR", "error": err.Error(), "usage": a.usageSnapshot(),
		}
	}
	var r struct {
		StopReason string `json:"stopReason"`
		Usage      struct {
			InputTokens      int `json:"inputTokens"`
			OutputTokens     int `json:"outputTokens"`
			CachedReadTokens int `json:"cachedReadTokens"`
			ThoughtTokens    int `json:"thoughtTokens"`
			TotalTokens      int `json:"totalTokens"`
		} `json:"usage"`
	}
	_ = json.Unmarshal(res, &r)
	a.usageMu.Lock()
	a.usage.Input += r.Usage.InputTokens
	a.usage.Output += r.Usage.OutputTokens
	a.usage.Thinking += r.Usage.ThoughtTokens
	a.usage.CacheRead += r.Usage.CachedReadTokens
	a.usage.Total += r.Usage.TotalTokens
	usage := a.usage
	a.usageMu.Unlock()
	result := map[string]any{"conversation_id": a.sessionID, "status": "SUCCESS", "usage": usage}
	switch r.StopReason {
	case "", "end_turn", "max_tokens", "max_turn_requests":
	case "cancelled":
		result["status"] = "CANCELLED"
		result["error"] = "agy turn cancelled"
	case "refusal":
		result["status"] = "REFUSED"
		result["error"] = "agy refused to continue"
	}
	return result
}

// stepIndex numbers each message or tool call of the stream, as the
// stream-json step_index the parser pairs updates by.
func (a *acpAdapter) stepIndex(key string) int {
	a.stepMu.Lock()
	defer a.stepMu.Unlock()
	if i, ok := a.steps[key]; ok {
		return i
	}
	a.nstep++
	a.steps[key] = a.nstep
	return a.nstep
}

type acpUpdate struct {
	SessionUpdate string `json:"sessionUpdate"`
	MessageID     string `json:"messageId"`
	// Content is one block on a message chunk but a list on a tool
	// update, so it is decoded per kind.
	Content    json.RawMessage `json:"content"`
	ToolCallID string          `json:"toolCallId"`
	Name       string          `json:"name"`
	Title      string          `json:"title"`
	Status     string          `json:"status"`
	RawInput   json.RawMessage `json:"rawInput"`
	Args       json.RawMessage `json:"args"`
	RawOutput  json.RawMessage `json:"rawOutput"`
}

func (a *acpAdapter) onUpdate(params json.RawMessage) {
	var p struct {
		Update json.RawMessage `json:"update"`
	}
	if json.Unmarshal(params, &p) != nil {
		return
	}
	var u acpUpdate
	if json.Unmarshal(p.Update, &u) != nil {
		return
	}
	switch u.SessionUpdate {
	case "agent_message_chunk", "agent_thought_chunk":
		var c struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(u.Content, &c) != nil || c.Type != "text" || c.Text == "" {
			return
		}
		stepType := "agent_response"
		if u.SessionUpdate == "agent_thought_chunk" {
			stepType = "thinking"
		}
		key := u.SessionUpdate + "|" + u.MessageID
		a.emit(map[string]any{"event": "step_update", "step_update": map[string]any{
			"conversation_id": a.sessionID, "step_index": a.stepIndex(key),
			"state": "ACTIVE", "step_type": stepType, "text_delta": c.Text,
		}})
	case "tool_call", "tool_call_update":
		a.onTool(u, p.Update)
	}
}

func (a *acpAdapter) onTool(u acpUpdate, raw json.RawMessage) {
	if u.ToolCallID == "" {
		return
	}
	a.stepMu.Lock()
	t := a.tools[u.ToolCallID]
	if name := firstNonEmpty(u.Name, u.Title); name != "" && t.name == "" {
		t.name = name
	}
	if in := firstRaw(u.RawInput, u.Args); len(in) > 0 {
		t.input = in
	}
	if name, in, ok := mcpCall(t.name, t.input); ok {
		t.name, t.input = name, in
	}
	a.tools[u.ToolCallID] = t
	a.stepMu.Unlock()

	info := map[string]any{"name": t.name}
	if len(t.input) > 0 {
		info["parameters"] = t.input
	}
	state := "ACTIVE"
	switch u.Status {
	case "completed":
		state = "DONE"
		info["output"] = toolOutput(u.RawOutput, raw)
	case "failed":
		state = "DONE"
		msg := toolOutput(u.RawOutput, raw)
		if msg == "" {
			msg = "tool failed"
		}
		info["error"] = map[string]any{"type": "failed", "message": msg}
	default:
		if u.SessionUpdate == "tool_call_update" {
			return // progress of a tool already announced
		}
	}
	a.emit(map[string]any{"event": "step_update", "step_update": map[string]any{
		"conversation_id": a.sessionID, "step_index": a.stepIndex("tool|" + u.ToolCallID),
		"state": state, "step_type": "tool", "tool_name": t.name, "tool_info": info,
	}})
}

// toolOutput is the tool's text: rawOutput.output when agy gives it, else
// the text blocks of the update's content.
func toolOutput(rawOutput, update json.RawMessage) string {
	var o struct {
		Output string `json:"output"`
	}
	if json.Unmarshal(rawOutput, &o) == nil && o.Output != "" {
		return o.Output
	}
	var str string
	if json.Unmarshal(rawOutput, &str) == nil && str != "" {
		return str // an MCP tool's raw text
	}
	var c struct {
		Content []struct {
			Type    string `json:"type"`
			Content struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"content"`
	}
	_ = json.Unmarshal(update, &c)
	var parts []string
	for _, b := range c.Content {
		if b.Content.Text != "" {
			parts = append(parts, b.Content.Text)
		}
	}
	if len(parts) > 0 {
		return strings.Join(parts, "\n")
	}
	if len(rawOutput) > 0 && string(rawOutput) != "null" {
		return string(rawOutput)
	}
	return ""
}

// mcpCall rewrites agy's generic MCP tool ("call_mcp_tool" with
// {ServerName, ToolName, Arguments}) to claude's mcp__<server>__<tool>
// naming with the arguments as its input, the shape wick renders as a
// connector call card. Anything else is left as it is.
func mcpCall(name string, input json.RawMessage) (string, json.RawMessage, bool) {
	if name != "call_mcp_tool" || len(input) == 0 {
		return "", nil, false
	}
	var c struct {
		ServerName string          `json:"ServerName"`
		ToolName   string          `json:"ToolName"`
		Arguments  json.RawMessage `json:"Arguments"`
	}
	if json.Unmarshal(input, &c) != nil || c.ServerName == "" || c.ToolName == "" {
		return "", nil, false
	}
	args := c.Arguments
	if len(args) == 0 || string(args) == "null" {
		args = json.RawMessage(`{}`)
	}
	server := c.ServerName
	if strings.HasPrefix(server, mcpServerName+"_") {
		server = mcpServerName // this session's wick server, see sessionMCPName
	}
	return "mcp__" + server + "__" + c.ToolName, args, true
}

// sessionMCPName is the name wick's MCP server gets in one wick session's
// agy: "wick_" + a short hash of the session id. agy caches every server's
// tool schemas and instructions under ~/.gemini/antigravity-cli/mcp/<name>/,
// a folder shared by every agy process of the user; one name for all
// sessions let each connect overwrite the cache the others read.
func sessionMCPName(sessionID string) string {
	if sessionID == "" {
		return mcpServerName
	}
	sum := sha256.Sum256([]byte(sessionID))
	return mcpServerName + "_" + hex.EncodeToString(sum[:])[:10]
}

// mcpCacheDir is the folder agy keeps a server's schema cache in.
func mcpCacheDir(home, name string) string {
	return filepath.Join(home, ".gemini", "antigravity-cli", "mcp", name)
}

func firstNonEmpty(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}

func firstRaw(r ...json.RawMessage) json.RawMessage {
	for _, v := range r {
		if len(v) > 0 && string(v) != "null" {
			return v
		}
	}
	return nil
}
