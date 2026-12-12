package agy

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	provider "github.com/yogasw/wick/internal/agents/provider"
)

func TestBuildArgs(t *testing.T) {
	args := buildArgs(provider.SpawnOptions{ResumeID: "conv-1", Effort: "high", ModelID: "gemini-3.8-flash-high"}, true, nil)
	if slices.Contains(args, "-p") {
		t.Fatalf("-p would swallow the next flag as a prompt: %v", args)
	}
	for _, want := range [][]string{{"--input-format", "stream-json"}, {"--output-format", "stream-json"}, {"--conversation", "conv-1"}, {"--model", "gemini-3.8-flash-high"}} {
		i := slices.Index(args, want[0])
		if i < 0 || i+1 >= len(args) || args[i+1] != want[1] {
			t.Fatalf("missing %v in %v", want, args)
		}
	}
	if !slices.Contains(args, "--dangerously-skip-permissions") || slices.Contains(args, "--effort") {
		t.Fatalf("args %v", args)
	}
	if a := buildArgs(provider.SpawnOptions{}, false, nil); slices.Contains(a, "--dangerously-skip-permissions") || slices.Contains(a, "--conversation") {
		t.Fatalf("args %v", a)
	}
}

func TestMessageEncoder(t *testing.T) {
	enc := MessageEncoder("be brief", "")
	first, second := enc("hi"), enc("again")
	var m struct {
		Event   string `json:"event"`
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	}
	if err := json.Unmarshal([]byte(first), &m); err != nil || m.Event != "user" {
		t.Fatalf("first %q: %v", first, err)
	}
	if !strings.Contains(m.Message.Content, "be brief") || !strings.HasSuffix(m.Message.Content, "hi") {
		t.Fatalf("first content %q", m.Message.Content)
	}
	if err := json.Unmarshal([]byte(second), &m); err != nil || m.Message.Content != "again" {
		t.Fatalf("second %q", second)
	}
	if err := json.Unmarshal([]byte(MessageEncoder("be brief", "conv-1")("x")), &m); err != nil || m.Message.Content != "x" {
		t.Fatalf("resumed content %q", m.Message.Content)
	}
}

func TestEnsureMCPEntryKeepsOtherServers(t *testing.T) {
	home := t.TempDir()
	path := mcpConfigPath(home)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"mcpServers":{"fs":{"command":"x"}},"other":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ensureMCPEntry(home, "http://127.0.0.1:9/mcp"); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	s := string(b)
	for _, want := range []string{`"fs"`, `"other"`, `"wick"`, `${WICK_MCP_TOKEN}`, `127.0.0.1:9`} {
		if !strings.Contains(s, want) {
			t.Fatalf("missing %s in %s", want, s)
		}
	}
	if err := os.WriteFile(path, []byte(`{broken`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ensureMCPEntry(home, "http://127.0.0.1:9/mcp"); err == nil {
		t.Fatal("broken file must not be overwritten")
	}
}

func liveAgy(t *testing.T) *provider.Instance {
	t.Helper()
	ins := &provider.Instance{Type: provider.TypeAgy, Name: "agy-test"}
	t.Cleanup(provider.SetCLIModelSeedsForTest(*ins,
		provider.ModelSeed{ID: "model-a", Variants: []string{"high", "xhigh", "medium", "low"}},
		provider.ModelSeed{ID: "model-plain"},
	))
	return ins
}

func TestSpawnModelJoinsEffortIntoID(t *testing.T) {
	ins := liveAgy(t)
	cases := []struct {
		model, effort, want string
		pass                bool
	}{
		{"model-a", "xhigh", "model-a-xhigh", false},
		{"model-a", "", "model-a-high", false},
		{"model-a", "max", "model-a-high", false},
		{"model-a-medium", "", "model-a-medium", false}, // an older pin keeps its level
		{"model-a-medium", "low", "model-a-low", false},
		{"model-plain", "high", "model-plain", false},
		{"unknown-model", "high", "unknown-model", true},
		{"unknown-model-high", "low", "unknown-model-high", false},
	}
	for _, c := range cases {
		got, pass := spawnModel(ins, c.model, c.effort)
		if got != c.want || pass != c.pass {
			t.Errorf("spawnModel(%q,%q) = %q,%v want %q,%v", c.model, c.effort, got, pass, c.want, c.pass)
		}
	}
}

func TestResolveEffortPerModel(t *testing.T) {
	ins := liveAgy(t)
	caps, _ := resolveEffort(t.Context(), *ins, "model-a")
	if len(caps.Options) != 4 || caps.Default != "high" || caps.Options[0].ID != "low" || caps.Options[3].ID != "xhigh" {
		t.Fatalf("model-a caps %+v", caps)
	}
	if caps, _ := resolveEffort(t.Context(), *ins, "model-plain"); len(caps.Options) != 0 {
		t.Fatalf("a model listed without levels offers none, got %+v", caps)
	}
}
