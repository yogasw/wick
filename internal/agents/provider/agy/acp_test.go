package agy

import (
	"bufio"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeAgy answers the ACP calls the adapter makes, the way agy 1.5.30 does,
// and records every request it got.
type fakeAgy struct {
	t       *testing.T
	in      *io.PipeReader // what the adapter sends
	out     *io.PipeWriter // what agy prints
	mu      sync.Mutex
	got     []map[string]any
	resumeE bool // session/resume fails
	perm    chan map[string]any
	// steer: the first prompt stays open until a second one arrives, which
	// answers the first at once and carries the turn (agy's steering).
	steer  bool
	heldID any
}

func (f *fakeAgy) write(v any) {
	b, _ := json.Marshal(v)
	_, _ = f.out.Write(append(b, '\n'))
}

func (f *fakeAgy) update(u map[string]any) {
	f.write(map[string]any{"jsonrpc": "2.0", "method": "session/update",
		"params": map[string]any{"sessionId": "sess-1", "update": u}})
}

func (f *fakeAgy) run() {
	sc := bufio.NewScanner(f.in)
	for sc.Scan() {
		var m map[string]any
		if json.Unmarshal(sc.Bytes(), &m) != nil {
			continue
		}
		f.mu.Lock()
		f.got = append(f.got, m)
		f.mu.Unlock()
		method, _ := m["method"].(string)
		id := m["id"]
		if method == "" {
			if f.perm != nil {
				f.perm <- m
			}
			continue
		}
		reply := func(res any) { f.write(map[string]any{"jsonrpc": "2.0", "id": id, "result": res}) }
		switch method {
		case "initialize", "session/set_model", "session/set_config_option":
			reply(map[string]any{})
		case "session/resume":
			if f.resumeE {
				f.write(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": -32002, "message": "not found"}})
				continue
			}
			reply(map[string]any{"models": map[string]any{"currentModelId": "model-a-high"}})
		case "session/new":
			reply(map[string]any{"sessionId": "sess-1", "models": map[string]any{"currentModelId": "model-a-high"}})
		case "session/prompt":
			if f.steer {
				if f.heldID == nil {
					f.heldID = id
					continue
				}
				f.write(map[string]any{"jsonrpc": "2.0", "id": f.heldID, "result": map[string]any{"stopReason": "end_turn"}})
				f.update(map[string]any{"sessionUpdate": "tool_call", "toolCallId": "m1", "name": "call_mcp_tool", "status": "in_progress",
					"rawInput": map[string]any{"ServerName": "wick", "ToolName": "wick_list", "Arguments": map[string]any{"q": "slack"}}})
				f.update(map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "m1", "name": "call_mcp_tool", "status": "completed",
					"rawOutput": `{"connectors":["slack"]}`})
				f.update(map[string]any{"sessionUpdate": "agent_message_chunk", "messageId": "s9", "content": map[string]any{"type": "text", "text": "both"}})
				reply(map[string]any{"stopReason": "end_turn", "usage": map[string]any{"inputTokens": 7, "outputTokens": 1, "totalTokens": 8}})
				continue
			}
			f.update(map[string]any{"sessionUpdate": "agent_thought_chunk", "messageId": "t1", "content": map[string]any{"type": "text", "text": "hmm"}})
			f.update(map[string]any{"sessionUpdate": "tool_call", "toolCallId": "c1", "name": "run_command", "status": "in_progress",
				"rawInput": map[string]any{"CommandLine": "echo hi"}})
			f.write(map[string]any{"jsonrpc": "2.0", "id": 99, "method": "session/request_permission",
				"params": map[string]any{"options": []any{
					map[string]any{"optionId": "no", "kind": "reject_once"},
					map[string]any{"optionId": "yes", "kind": "allow_once"},
				}}})
			f.update(map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "c1", "name": "run_command", "status": "in_progress"})
			f.update(map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "c1", "name": "run_command", "status": "completed",
				"rawOutput": map[string]any{"output": "hi\n", "exit_code": 0},
				// agy sends content as a LIST on tool updates.
				"content": []any{map[string]any{"type": "content", "content": map[string]any{"type": "text", "text": "hi\n"}}}})
			f.update(map[string]any{"sessionUpdate": "agent_message_chunk", "messageId": "step-3", "content": map[string]any{"type": "text", "text": "Hel"}})
			f.update(map[string]any{"sessionUpdate": "agent_message_chunk", "messageId": "step-3", "content": map[string]any{"type": "text", "text": "lo"}})
			reply(map[string]any{"stopReason": "end_turn", "usage": map[string]any{
				"inputTokens": 10, "outputTokens": 2, "cachedReadTokens": 4, "thoughtTokens": 1, "totalTokens": 17}})
		default:
			f.write(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": -32601, "message": "nope"}})
		}
	}
	_ = f.out.Close()
}

func (f *fakeAgy) request(method string) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, m := range f.got {
		if m["method"] == method {
			return m
		}
	}
	return nil
}

type harness struct {
	agy    *fakeAgy
	wickIn *io.PipeWriter
	lines  chan map[string]any
	done   chan struct{}
}

func startAdapter(t *testing.T, plan acpPlan, resumeFails bool, steer ...bool) *harness {
	t.Helper()
	toAgyR, toAgyW := io.Pipe()
	fromAgyR, fromAgyW := io.Pipe()
	wickInR, wickInW := io.Pipe()
	wickOutR, wickOutW := io.Pipe()
	f := &fakeAgy{t: t, in: toAgyR, out: fromAgyW, resumeE: resumeFails, perm: make(chan map[string]any, 4), steer: len(steer) > 0 && steer[0]}
	go f.run()
	ad := newACPAdapter(plan, toAgyW, wickOutW)
	userLines := queueWick(wickInR)
	h := &harness{agy: f, wickIn: wickInW, lines: make(chan map[string]any, 64), done: make(chan struct{})}
	readDone := make(chan struct{})
	go func() {
		ad.readAgy(fromAgyR)
		close(readDone)
		_ = wickInR.CloseWithError(io.EOF)
	}()
	go func() {
		defer close(h.done)
		defer func() { _ = wickOutW.Close() }()
		if err := ad.open(t.Context()); err != nil {
			ad.emitError(err.Error())
			_ = toAgyW.Close()
			<-readDone
			return
		}
		ad.serveWick(t.Context(), userLines)
		_ = toAgyW.Close()
		<-readDone
	}()
	go func() {
		sc := bufio.NewScanner(wickOutR)
		for sc.Scan() {
			var m map[string]any
			if json.Unmarshal(sc.Bytes(), &m) == nil {
				h.lines <- m
			}
		}
		close(h.lines)
	}()
	return h
}

// next returns wick-side lines until one with event ev arrives.
func (h *harness) until(t *testing.T, ev string) []map[string]any {
	t.Helper()
	var seen []map[string]any
	timeout := time.After(5 * time.Second)
	for {
		select {
		case m, ok := <-h.lines:
			if !ok {
				t.Fatalf("stream ended before %q; saw %v", ev, seen)
			}
			seen = append(seen, m)
			if m["event"] == ev {
				return seen
			}
		case <-timeout:
			t.Fatalf("timed out waiting for %q; saw %v", ev, seen)
		}
	}
}

func TestACPAdapterTurn(t *testing.T) {
	h := startAdapter(t, acpPlan{Cwd: "/w", Model: "model-a-low", Effort: "max", MCPURL: "http://127.0.0.1:9/mcp", MCPToken: "tok-1", AllowTools: true}, false)
	init := h.until(t, "init")
	if c := init[len(init)-1]; c["conversation_id"] != "sess-1" || c["init"].(map[string]any)["model"] != "model-a-low" {
		t.Fatalf("init %v", c)
	}
	newReq := h.agy.request("session/new")
	b, _ := json.Marshal(newReq["params"])
	for _, want := range []string{`"cwd":"/w"`, `"url":"http://127.0.0.1:9/mcp"`, `"value":"Bearer tok-1"`, `"name":"wick"`} {
		if !strings.Contains(string(b), want) {
			t.Fatalf("session/new params lack %s: %s", want, b)
		}
	}
	if m := h.agy.request("session/set_model"); m == nil || m["params"].(map[string]any)["modelId"] != "model-a-low" {
		t.Fatalf("set_model %v", m)
	}
	if m := h.agy.request("session/set_config_option"); m == nil || m["params"].(map[string]any)["value"] != "max" {
		t.Fatalf("set_config_option %v", m)
	}

	if _, err := h.wickIn.Write([]byte(EncodeUser("hi there") + "\n")); err != nil {
		t.Fatal(err)
	}
	lines := h.until(t, "result")
	if p := h.agy.request("session/prompt"); p == nil || !strings.Contains(mustJSON(p), `"text":"hi there"`) {
		t.Fatalf("prompt %v", p)
	}
	var text, thought string
	var toolStates []string
	var toolOut string
	for _, l := range lines {
		su, _ := l["step_update"].(map[string]any)
		if su == nil {
			continue
		}
		switch su["step_type"] {
		case "agent_response":
			text += su["text_delta"].(string)
		case "thinking":
			thought += su["text_delta"].(string)
		case "tool":
			toolStates = append(toolStates, su["state"].(string))
			if info, _ := su["tool_info"].(map[string]any); su["state"] == "DONE" {
				toolOut, _ = info["output"].(string)
			}
		}
	}
	if text != "Hello" || thought != "hmm" {
		t.Fatalf("text %q thought %q", text, thought)
	}
	if strings.Join(toolStates, ",") != "ACTIVE,DONE" || toolOut != "hi\n" {
		t.Fatalf("tool states %v output %q", toolStates, toolOut)
	}
	res := lines[len(lines)-1]["result"].(map[string]any)
	u := res["usage"].(map[string]any)
	if res["status"] != "SUCCESS" || u["input_tokens"] != float64(10) || u["cache_read_tokens"] != float64(4) || u["thinking_tokens"] != float64(1) {
		t.Fatalf("result %v", res)
	}
	select {
	case ans := <-h.agy.perm:
		if !strings.Contains(mustJSON(ans), `"optionId":"yes"`) {
			t.Fatalf("permission answer %v", ans)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("permission request never answered")
	}

	// A second turn adds to the cumulative usage the parser diffs.
	if _, err := h.wickIn.Write([]byte(EncodeUser("again") + "\n")); err != nil {
		t.Fatal(err)
	}
	lines = h.until(t, "result")
	if u := lines[len(lines)-1]["result"].(map[string]any)["usage"].(map[string]any); u["input_tokens"] != float64(20) {
		t.Fatalf("usage is not cumulative: %v", u)
	}
	_ = h.wickIn.Close()
	select {
	case <-h.done:
	case <-time.After(5 * time.Second):
		t.Fatal("adapter did not finish after wick closed stdin")
	}
}

func TestACPAdapterRejectsToolsWithoutBypass(t *testing.T) {
	h := startAdapter(t, acpPlan{Cwd: "/w"}, false)
	h.until(t, "init")
	if b := mustJSON(h.agy.request("session/new")); !strings.Contains(b, `"mcpServers":[]`) {
		t.Fatalf("no token, no server: %s", b)
	}
	if _, err := h.wickIn.Write([]byte(EncodeUser("x") + "\n")); err != nil {
		t.Fatal(err)
	}
	h.until(t, "result")
	select {
	case ans := <-h.agy.perm:
		if !strings.Contains(mustJSON(ans), `"optionId":"no"`) {
			t.Fatalf("permission answer %v", ans)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("permission request never answered")
	}
	_ = h.wickIn.Close()
	<-h.done
}

func TestACPAdapterResumeFallsBackToNew(t *testing.T) {
	h := startAdapter(t, acpPlan{Cwd: "/w", ResumeID: "gone"}, true)
	init := h.until(t, "init")
	if c := init[len(init)-1]; c["conversation_id"] != "sess-1" {
		t.Fatalf("init %v", c)
	}
	if h.agy.request("session/resume") == nil || h.agy.request("session/new") == nil {
		t.Fatal("want a resume attempt, then a new session")
	}
	_ = h.wickIn.Close()
	<-h.done
}

func TestACPAdapterResumesConversation(t *testing.T) {
	h := startAdapter(t, acpPlan{Cwd: "/w", ResumeID: "conv-9"}, false)
	init := h.until(t, "init")
	if c := init[len(init)-1]; c["conversation_id"] != "conv-9" || c["init"].(map[string]any)["model"] != "model-a-high" {
		t.Fatalf("init %v", c)
	}
	if h.agy.request("session/new") != nil {
		t.Fatal("a resumed conversation must not open a new session")
	}
	_ = h.wickIn.Close()
	<-h.done
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// A message sent while a prompt runs steers it: one turn, one result, and
// it comes only after the last prompt is answered.
func TestACPAdapterSteersMidTurnMessages(t *testing.T) {
	h := startAdapter(t, acpPlan{Cwd: "/w"}, false, true)
	h.until(t, "init")
	for _, m := range []string{"first", "second"} {
		if _, err := h.wickIn.Write([]byte(EncodeUser(m) + "\n")); err != nil {
			t.Fatal(err)
		}
	}
	lines := h.until(t, "result")
	var tool map[string]any
	for _, l := range lines {
		if su, _ := l["step_update"].(map[string]any); su != nil && su["step_type"] == "tool" && su["state"] == "DONE" {
			tool = su
		}
	}
	if tool == nil || tool["tool_name"] != "mcp__wick__wick_list" {
		t.Fatalf("MCP call not renamed: %v", tool)
	}
	info := tool["tool_info"].(map[string]any)
	if mustJSON(info["parameters"]) != `{"q":"slack"}` || info["output"] != `{"connectors":["slack"]}` {
		t.Fatalf("MCP call input/output: %v", info)
	}
	res := lines[len(lines)-1]["result"].(map[string]any)
	if res["status"] != "SUCCESS" || res["usage"].(map[string]any)["input_tokens"] != float64(7) {
		t.Fatalf("result %v", res)
	}
	select {
	case extra := <-h.lines:
		if extra["event"] == "result" {
			t.Fatalf("a second result for one turn: %v", extra)
		}
	case <-time.After(300 * time.Millisecond):
	}
	_ = h.wickIn.Close()
	<-h.done
}

func TestMCPCallRename(t *testing.T) {
	name, in, ok := mcpCall("call_mcp_tool", json.RawMessage(`{"ServerName":"wick","ToolName":"wick_get","Arguments":null}`))
	if !ok || name != "mcp__wick__wick_get" || string(in) != `{}` {
		t.Fatalf("got %q %s %v", name, in, ok)
	}
	if _, _, ok := mcpCall("run_command", json.RawMessage(`{}`)); ok {
		t.Fatal("other tools stay as they are")
	}
}

func TestSessionMCPName(t *testing.T) {
	a, b := sessionMCPName("session-a"), sessionMCPName("session-b")
	if a == b || !strings.HasPrefix(a, "wick_") || len(a) != len("wick_")+10 || a != sessionMCPName("session-a") {
		t.Fatalf("names %q %q", a, b)
	}
	if sessionMCPName("") != "wick" {
		t.Fatal("no session id keeps the plain name")
	}
	name, _, ok := mcpCall("call_mcp_tool", json.RawMessage(`{"ServerName":"`+a+`","ToolName":"wick_list","Arguments":{}}`))
	if !ok || name != "mcp__wick__wick_list" {
		t.Fatalf("session server not mapped back to wick: %q", name)
	}
}
