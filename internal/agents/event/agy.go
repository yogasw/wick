package event

import (
	"encoding/json"
	"strconv"
	"strings"
)

// AgyParser parses the Antigravity CLI's
// `agy -p --output-format stream-json` stream. One JSON object per line,
// keyed by "event":
//
//	{"event":"init","conversation_id":"c1","init":{"cwd":"/w","tools":[...],"permission_mode":"...","model":"..."}}
//	{"event":"step_update","step_update":{"conversation_id":"c1","step_index":2,"state":"ACTIVE",
//	    "step_type":"agent_response","text_delta":"Hel"}}
//	{"event":"step_update","step_update":{"step_index":3,"state":"ACTIVE","step_type":"tool",
//	    "tool_name":"run_command","tool_info":{"name":"run_command","parameters":{...}}}}
//	{"event":"step_update","step_update":{"step_index":3,"state":"DONE","step_type":"tool",
//	    "tool_info":{"name":"run_command","output":"...","error":{"type":"...","message":"..."}}}}
//	{"event":"result","result":{"conversation_id":"c1","status":"SUCCESS","response":"...",
//	    "usage":{"input_tokens":1,"output_tokens":2,"thinking_tokens":0,"cache_read_tokens":3,"total_tokens":6}}}
//
// Quirks the parser papers over:
//   - there is no tool_result event: a tool step's DONE update carries the
//     output (or error) in tool_info, so ACTIVE → ToolUse and DONE →
//     ToolResult, paired by step index.
//   - a tool step can reach DONE without an ACTIVE update; ParseAll then
//     yields ToolUse + ToolResult from the one line.
//   - a response step may repeat its full text on DONE; text already
//     streamed for that step is not sent again.
//   - with --input-format stream-json the result's usage is cumulative for
//     the process, so the per-turn figure is the difference from the last
//     result.
//   - there is no error event: a failed turn is a result whose status is
//     not SUCCESS, carrying "error".
//
// Concurrency: one parser per subprocess.
type AgyParser struct {
	tools          toolCalls
	instance       string
	sessionEmitted bool
	model          string
	// streamed: text already emitted per response step this turn.
	streamed map[int]string
	// announced: tool steps already reported as started.
	announced map[int]bool
	// prev: cumulative usage at the previous result (stream-json input).
	prev agyUsage
}

// NewAgyParser returns a parser for one agy spawn of instance.
func NewAgyParser(instance string) *AgyParser {
	return &AgyParser{instance: instance}
}

type agyRaw struct {
	Event          string          `json:"event"`
	ConversationID string          `json:"conversation_id,omitempty"`
	Init           *agyInit        `json:"init,omitempty"`
	StepUpdate     *agyStep        `json:"step_update,omitempty"`
	Result         *agyResult      `json:"result,omitempty"`
	Error          json.RawMessage `json:"error,omitempty"`
}

type agyInit struct {
	Model string `json:"model,omitempty"`
}

type agyStep struct {
	ConversationID string       `json:"conversation_id,omitempty"`
	StepIndex      int          `json:"step_index"`
	State          string       `json:"state"`
	StepType       string       `json:"step_type"`
	ToolName       string       `json:"tool_name,omitempty"`
	TextDelta      string       `json:"text_delta,omitempty"`
	ToolInfo       *agyToolInfo `json:"tool_info,omitempty"`
}

type agyToolInfo struct {
	Name       string          `json:"name,omitempty"`
	Parameters json.RawMessage `json:"parameters,omitempty"`
	Output     json.RawMessage `json:"output,omitempty"`
	Error      *struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

type agyResult struct {
	ConversationID string    `json:"conversation_id,omitempty"`
	Status         string    `json:"status"`
	Response       string    `json:"response,omitempty"`
	Error          string    `json:"error,omitempty"`
	Usage          *agyUsage `json:"usage,omitempty"`
}

type agyUsage struct {
	Input     int `json:"input_tokens"`
	Output    int `json:"output_tokens"`
	Thinking  int `json:"thinking_tokens"`
	CacheRead int `json:"cache_read_tokens"`
	Total     int `json:"total_tokens"`
}

// Parse returns the FIRST event of the line; the agent loop uses ParseAll.
func (p *AgyParser) Parse(line string) (AgentEvent, error) {
	evs, err := p.ParseAll(line)
	if err != nil || len(evs) == 0 {
		return AgentEvent{}, err
	}
	return evs[0], nil
}

// ParseAll decodes one agy line into its events, in order.
func (p *AgyParser) ParseAll(line string) ([]AgentEvent, error) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return []AgentEvent{{}}, nil
	}
	if trimmed[0] != '{' {
		return []AgentEvent{{Type: Thinking, Text: trimmed, Raw: trimmed}}, nil
	}
	var raw agyRaw
	if err := json.Unmarshal([]byte(trimmed), &raw); err != nil {
		return []AgentEvent{{Type: Thinking, Text: trimmed, Raw: trimmed}}, nil
	}
	var out []AgentEvent
	if !p.sessionEmitted {
		if id := raw.conversationID(); id != "" {
			p.sessionEmitted = true
			out = append(out, AgentEvent{Type: SessionStart, SessionID: id, Raw: trimmed})
		}
	}
	out = append(out, p.events(raw, trimmed)...)
	for i := range out {
		p.tools.decorate(&out[i])
	}
	return out, nil
}

func (r agyRaw) conversationID() string {
	switch {
	case r.ConversationID != "":
		return r.ConversationID
	case r.StepUpdate != nil && r.StepUpdate.ConversationID != "":
		return r.StepUpdate.ConversationID
	case r.Result != nil && r.Result.ConversationID != "":
		return r.Result.ConversationID
	}
	return ""
}

func (p *AgyParser) events(raw agyRaw, trimmed string) []AgentEvent {
	switch raw.Event {
	case "init":
		if raw.Init != nil && raw.Init.Model != "" {
			p.model = raw.Init.Model
		}
		return []AgentEvent{{Raw: trimmed}}
	case "step_update":
		if raw.StepUpdate == nil {
			return []AgentEvent{{Type: Trace, Text: trimmed, Raw: trimmed}}
		}
		return p.step(*raw.StepUpdate, trimmed)
	case "result":
		if raw.Result == nil {
			return []AgentEvent{{Type: Trace, Text: trimmed, Raw: trimmed}}
		}
		return []AgentEvent{p.result(*raw.Result, trimmed)}
	case "error":
		text := agyErrorText(raw.Error)
		msg := accountErrorMsg("agy", p.instance, text)
		return []AgentEvent{classifyErr(AgentEvent{Type: Error, ErrorMsg: msg, Raw: trimmed}, text)}
	}
	return []AgentEvent{{Type: Trace, Text: trimmed, Raw: trimmed}}
}

func (p *AgyParser) step(s agyStep, trimmed string) []AgentEvent {
	switch s.StepType {
	case "agent_response":
		return p.text(s, trimmed, TextDelta)
	case "thinking", "agent_thinking", "planner_response":
		return p.text(s, trimmed, Thinking)
	case "tool":
		return p.tool(s, trimmed)
	case "user_input", "checkpoint":
		return []AgentEvent{{Raw: trimmed}}
	}
	return []AgentEvent{{Type: Trace, Text: trimmed, Raw: trimmed}}
}

// text emits a response step's new text. A DONE update that repeats
// everything already streamed for the step yields nothing; one that
// extends it yields only the extension.
func (p *AgyParser) text(s agyStep, trimmed string, typ EventType) []AgentEvent {
	if s.TextDelta == "" {
		return []AgentEvent{{Raw: trimmed}}
	}
	if p.streamed == nil {
		p.streamed = map[int]string{}
	}
	seen := p.streamed[s.StepIndex]
	delta := s.TextDelta
	if s.State == "DONE" && seen != "" {
		if delta == seen {
			return []AgentEvent{{Raw: trimmed}}
		}
		if strings.HasPrefix(delta, seen) {
			delta = delta[len(seen):]
		}
	}
	p.streamed[s.StepIndex] = seen + delta
	return []AgentEvent{{Type: typ, Text: delta, Raw: trimmed}}
}

func (p *AgyParser) tool(s agyStep, trimmed string) []AgentEvent {
	id := "step-" + strconv.Itoa(s.StepIndex)
	name := s.ToolName
	var in, output string
	var toolErr string
	if ti := s.ToolInfo; ti != nil {
		if ti.Name != "" {
			name = ti.Name
		}
		in = toolInput(ti.Parameters)
		output = agyOutputText(ti.Output)
		if ti.Error != nil {
			toolErr = strings.TrimSpace(ti.Error.Message)
			if toolErr == "" {
				toolErr = ti.Error.Type
			}
		}
	}
	use := AgentEvent{Type: ToolUse, ToolName: name, ToolUseID: id, ToolInput: in, Raw: trimmed}
	if s.State != "DONE" {
		if p.announced[s.StepIndex] {
			return []AgentEvent{{Raw: trimmed}}
		}
		if p.announced == nil {
			p.announced = map[int]bool{}
		}
		p.announced[s.StepIndex] = true
		return []AgentEvent{use}
	}
	res := AgentEvent{Type: ToolResult, Text: output, ToolUseID: id, Raw: trimmed}
	if toolErr != "" {
		res.IsError = true
		res.Text = toolErr
	}
	if p.announced[s.StepIndex] {
		delete(p.announced, s.StepIndex)
		return []AgentEvent{res}
	}
	return []AgentEvent{use, res}
}

func (p *AgyParser) result(r agyResult, trimmed string) AgentEvent {
	var usage *TokenUsage
	if u := r.Usage; u != nil {
		d := agyUsage{
			Input:     u.Input - p.prev.Input,
			Output:    u.Output - p.prev.Output,
			Thinking:  u.Thinking - p.prev.Thinking,
			CacheRead: u.CacheRead - p.prev.CacheRead,
		}
		// A counter that went down is a fresh process total, not a
		// cumulative one: take it as is.
		if d.Input < 0 || d.Output < 0 || d.Thinking < 0 || d.CacheRead < 0 {
			d = *u
		}
		p.prev = *u
		usage = &TokenUsage{
			Input:       d.Input,
			CacheRead:   d.CacheRead,
			Output:      d.Output + d.Thinking,
			ContextUsed: d.Input + d.CacheRead,
			Model:       p.model,
		}
	}
	p.streamed = nil
	p.announced = nil
	if r.Status != "" && !strings.EqualFold(r.Status, "SUCCESS") {
		text := strings.TrimSpace(r.Error)
		if text == "" {
			text = "agy turn ended with status " + r.Status
		}
		msg := accountErrorMsg("agy", p.instance, text)
		return classifyErr(AgentEvent{Type: Error, ErrorMsg: msg, Raw: trimmed}, text)
	}
	return AgentEvent{Type: Done, Usage: usage, Raw: trimmed}
}

// agyOutputText renders a tool output that may be a JSON string or any
// other JSON value.
func agyOutputText(b json.RawMessage) string {
	if len(b) == 0 || string(b) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(b, &s) == nil {
		return s
	}
	return string(b)
}

func agyErrorText(b json.RawMessage) string {
	if len(b) == 0 {
		return "agy error"
	}
	var s string
	if json.Unmarshal(b, &s) == nil && s != "" {
		return s
	}
	var e struct {
		Message string `json:"message"`
		Type    string `json:"type"`
	}
	if json.Unmarshal(b, &e) == nil {
		if e.Message != "" {
			return e.Message
		}
		if e.Type != "" {
			return e.Type
		}
	}
	return string(b)
}
