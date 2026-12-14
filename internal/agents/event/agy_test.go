package event

import "testing"

func agyAll(t *testing.T, p *AgyParser, lines ...string) []AgentEvent {
	t.Helper()
	var out []AgentEvent
	for _, l := range lines {
		evs, err := p.ParseAll(l)
		if err != nil {
			t.Fatalf("parse %q: %v", l, err)
		}
		for _, e := range evs {
			if e.Type != Unknown {
				out = append(out, e)
			}
		}
	}
	return out
}

func TestAgyParserTurn(t *testing.T) {
	p := NewAgyParser("agy")
	evs := agyAll(t, p,
		`{"event":"init","conversation_id":"c1","init":{"cwd":"/w","model":"m1"}}`,
		`{"event":"step_update","step_update":{"conversation_id":"c1","step_index":1,"state":"ACTIVE","step_type":"tool","tool_info":{"name":"run_command","parameters":{"cmd":"ls"}}}}`,
		`{"event":"step_update","step_update":{"step_index":1,"state":"DONE","step_type":"tool","tool_info":{"name":"run_command","output":"a.txt"}}}`,
		`{"event":"step_update","step_update":{"step_index":2,"state":"ACTIVE","step_type":"agent_response","text_delta":"Hel"}}`,
		`{"event":"step_update","step_update":{"step_index":2,"state":"ACTIVE","step_type":"agent_response","text_delta":"lo"}}`,
		`{"event":"step_update","step_update":{"step_index":2,"state":"DONE","step_type":"agent_response","text_delta":"Hello"}}`,
		`{"event":"result","result":{"conversation_id":"c1","status":"SUCCESS","response":"Hello","usage":{"input_tokens":10,"output_tokens":3,"thinking_tokens":2,"cache_read_tokens":5,"total_tokens":20}}}`,
	)
	want := []EventType{SessionStart, ToolUse, ToolResult, TextDelta, TextDelta, Done}
	if len(evs) != len(want) {
		t.Fatalf("got %d events %+v", len(evs), evs)
	}
	for i, w := range want {
		if evs[i].Type != w {
			t.Fatalf("event %d = %v, want %v", i, evs[i].Type, w)
		}
	}
	if evs[0].SessionID != "c1" {
		t.Fatalf("session = %q", evs[0].SessionID)
	}
	if evs[1].ToolUseID != evs[2].ToolUseID || evs[2].Text != "a.txt" {
		t.Fatalf("tool pair %+v %+v", evs[1], evs[2])
	}
	if evs[3].Text+evs[4].Text != "Hello" {
		t.Fatalf("text = %q", evs[3].Text+evs[4].Text)
	}
	u := evs[5].Usage
	if u == nil || u.Input != 10 || u.Output != 5 || u.CacheRead != 5 || u.Model != "m1" {
		t.Fatalf("usage %+v", u)
	}
}

func TestAgyParserCumulativeUsageAndError(t *testing.T) {
	p := NewAgyParser("agy")
	agyAll(t, p, `{"event":"result","result":{"conversation_id":"c1","status":"SUCCESS","usage":{"input_tokens":10,"output_tokens":3}}}`)
	evs := agyAll(t, p, `{"event":"result","result":{"status":"SUCCESS","usage":{"input_tokens":25,"output_tokens":7}}}`)
	if u := evs[0].Usage; u == nil || u.Input != 15 || u.Output != 4 {
		t.Fatalf("delta usage %+v", evs[0].Usage)
	}
	evs = agyAll(t, p, `{"event":"result","result":{"status":"ERROR","error":"unknown model x"}}`)
	if evs[0].Type != Error || evs[0].ErrorMsg == "" {
		t.Fatalf("error event %+v", evs[0])
	}
}

func TestAgyParserToolDoneOnlyAndToolError(t *testing.T) {
	p := NewAgyParser("agy")
	evs := agyAll(t, p, `{"event":"step_update","step_update":{"conversation_id":"c2","step_index":4,"state":"DONE","step_type":"tool","tool_name":"write_file","tool_info":{"error":{"type":"denied","message":"permission denied"}}}}`)
	if len(evs) != 3 || evs[1].Type != ToolUse || evs[1].ToolName != "write_file" || evs[2].Type != ToolResult || !evs[2].IsError || evs[2].Text != "permission denied" {
		t.Fatalf("events %+v", evs)
	}
}
