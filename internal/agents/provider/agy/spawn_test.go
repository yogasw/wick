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
	args, plan := buildArgs(provider.SpawnOptions{ResumeID: "conv-1", Effort: "high", ModelID: "model-x-high", Workspace: "/w"}, true, nil)
	if args[0] != "acp" || !slices.Contains(args, "--dangerously-skip-permissions") {
		t.Fatalf("args %v", args)
	}
	for _, flag := range []string{"-p", "--model", "--effort", "--conversation", "--output-format"} {
		if slices.Contains(args, flag) {
			t.Fatalf("%s belongs to the ACP session, not argv: %v", flag, args)
		}
	}
	if plan.ResumeID != "conv-1" || plan.Model != "model-x-high" || plan.Effort != "" || plan.Cwd != "/w" || !plan.AllowTools {
		t.Fatalf("plan %+v", plan)
	}
	a, p := buildArgs(provider.SpawnOptions{}, false, nil)
	if slices.Contains(a, "--dangerously-skip-permissions") || p.AllowTools || p.ResumeID != "" || p.Model != "" {
		t.Fatalf("args %v plan %+v", a, p)
	}
	if _, p := buildArgs(provider.SpawnOptions{ModelID: "unknown-model", Effort: "low"}, false, nil); p.Effort != "low" {
		t.Fatalf("a model without levels in its id takes the effort apart: %+v", p)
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

func TestRemoveLegacyMCPEntry(t *testing.T) {
	home := t.TempDir()
	path := mcpConfigPath(home)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	legacy := `{"mcpServers":{"fs":{"command":"x"},"wick":{"serverUrl":"http://127.0.0.1:9/mcp","headers":{"Authorization":"Bearer ${WICK_MCP_TOKEN}"}}},"other":1}`
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := removeLegacyMCPEntry(home); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	s := string(b)
	if strings.Contains(s, `"wick"`) || !strings.Contains(s, `"fs"`) || !strings.Contains(s, `"other"`) {
		t.Fatalf("after cleanup: %s", s)
	}
	own := `{"mcpServers":{"wick":{"command":"my-own"}}}`
	if err := os.WriteFile(path, []byte(own), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := removeLegacyMCPEntry(home); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(path); string(b) != own {
		t.Fatalf("a hand-written wick entry must stay: %s", b)
	}
	if err := os.WriteFile(path, []byte(`{broken`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := removeLegacyMCPEntry(home); err == nil {
		t.Fatal("broken file must not be rewritten")
	}
	if err := removeLegacyMCPEntry(t.TempDir()); err != nil {
		t.Fatalf("no file is fine: %v", err)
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

func TestWithAgyHome(t *testing.T) {
	env := withAgyHome([]string{"HOME=/home/someone", "A=1"}, "/data/agy/a")
	if env[len(env)-1] != "HOME=/data/agy/a" {
		t.Fatalf("instance HOME must come last: %v", env)
	}
	if got := withAgyHome([]string{"A=1"}, ""); len(got) != 1 {
		t.Fatalf("no home must leave env alone: %v", got)
	}
}
