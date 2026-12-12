// Command gate is the small binary claude's PreToolUse hook invokes
// before every Bash tool call. It reads a JSON envelope from stdin,
// decides allow/block via the gate matcher, logs the decision to
// the shared commands.jsonl, and signals claude via stdout JSON.
//
// Block contract (per Claude Code docs):
//
//	exit 0, no stdout JSON      → allow
//	exit 0, stdout JSON with
//	  hookSpecificOutput
//	  .permissionDecision="deny" → block (claude cancels the tool call)
//
// Note: exit 2 alone is NOT a block — claude ignores any stdout JSON
// when the exit code is non-zero, so the tool would still run. We
// always exit 0 from this binary.
//
// The binary ships per-app as `<app>-gate[.exe]` (e.g. `myapp-gate`
// for a project initialized with `wick init myapp`).
//
// Configuration is loaded from the shared spec at
// ~/.<app>/agents/gate/spec.json — the gate binary derives `<app>`
// from its own executable filename via gate.AppName() (strip
// `-gate[.exe]` suffix). No env var, no ldflag injection.
//
// Fail-safe: if anything goes wrong (spec missing, parse failure,
// timeout reading stdin), we BLOCK + log. Better to refuse a real
// command than let an unverified one through.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/yogasw/wick/internal/agents/gate"
	"github.com/yogasw/wick/internal/appname"
)

// hookInput is the shape claude's PreToolUse hook sends on stdin.
// We model only the fields we use; unknown fields are ignored. The
// `cwd` field is what the daemon uses to route the approval back to
// the right wick session — gate itself stays session-agnostic.
type hookInput struct {
	HookEventName string        `json:"hook_event_name"`
	SessionID     string        `json:"session_id"` // claude session id (informational)
	CWD           string        `json:"cwd"`
	ToolName      string        `json:"tool_name"`
	ToolInput     hookToolInput `json:"tool_input"`
}

type hookToolInput struct {
	Command  string `json:"command"`   // Bash, PowerShell
	FilePath string `json:"file_path"` // Read, Write, Edit
	Pattern  string `json:"pattern"`   // Glob
	Path     string `json:"path"`      // Glob base / LS

	// Raw is the undecoded tool_input. A tool we don't model explicitly
	// may still carry the shell command under some other key, and gating
	// a command we cannot see is worthless — worse, it produces an empty
	// match key that is identical for every such call. Raw lets
	// commandFromInput recover the text so the user sees, and approves,
	// what actually runs.
	Raw json.RawMessage `json:"-"`
}

// UnmarshalJSON decodes the known fields and keeps the original bytes so
// commandFromInput can look for command-carrying keys we don't model.
func (t *hookToolInput) UnmarshalJSON(data []byte) error {
	type plain hookToolInput // no recursion
	var p plain
	if err := json.Unmarshal(data, &p); err != nil {
		return err
	}
	*t = hookToolInput(p)
	t.Raw = append(json.RawMessage(nil), data...)
	return nil
}

// commandKeys are the tool_input fields that carry executable text,
// ordered by how specific they are. Any tool exposing one of these is
// treated as a shell tool: whitelist-matched, metachar-checked, and
// keyed by the command itself rather than by an empty path.
var commandKeys = []string{"command", "script", "cmd", "code"}

// commandFromInput returns the shell text a tool is about to execute, or
// "" if it is not executing one. Falls back to scanning the raw payload
// so a tool the gate does not model by name (PowerShell was exactly
// this) still gets command-level gating instead of being mistaken for a
// pathless, and therefore uniformly hashed, unknown tool.
func commandFromInput(in hookInput) string {
	// Whitespace-only is not a command: MatchKey trims before hashing, so
	// treating it as one would produce the empty key this whole change
	// exists to avoid.
	if strings.TrimSpace(in.ToolInput.Command) != "" {
		return in.ToolInput.Command
	}
	if len(in.ToolInput.Raw) == 0 {
		return ""
	}
	var m map[string]any
	if err := json.Unmarshal(in.ToolInput.Raw, &m); err != nil {
		return ""
	}
	for _, k := range commandKeys {
		if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}

// Version is the gate binary's release version, injected at build
// time via `-X main.Version=...` (see internal/builder/gate.go).
// Falls back to "dev" for go-run / unbranded builds. The installer's
// version probe matches this string against the resolved release tag
// to decide whether to skip a re-install.
var Version = "dev"

// stdinReadTimeout is the upper bound for waiting on hook stdin. If
// claude doesn't deliver the JSON within this window, fail-safe
// kicks in and we block.
const stdinReadTimeout = 3 * time.Second

// emitBlock writes the PreToolUse deny envelope to stdout and the
// human-readable reason to stderr, ending the agent's turn.
//
// Per Claude Code docs: JSON output is processed ONLY on exit 0.
// Exit 2 makes claude ignore the JSON and the tool still runs (we
// hit this on Windows with claude 2.1.138). Callers therefore pair
// this with `return 0`, not `return 2`. The deny is conveyed via
// hookSpecificOutput.permissionDecision="deny".
func emitBlock(reason string) {
	emitDeny(reason, true)
}

// emitDeny writes the deny envelope. halt selects between the two
// meanings of "no" in the PreToolUse contract:
//
//   - halt=true adds `continue: false`, which stops the whole turn.
//     The agent cannot adapt — this is the hard stop.
//   - halt=false sends permissionDecision alone, which refuses just
//     this call. reason is delivered to the model as feedback, so the
//     agent can take a different route and keep working.
//
// The two fields are not additive: when `continue: false` is present
// claude ignores permissionDecision entirely, so a guided refusal must
// omit it rather than set both.
func emitDeny(reason string, halt bool) {
	hookOutput := map[string]any{
		"hookEventName":            "PreToolUse",
		"permissionDecision":       "deny",
		"permissionDecisionReason": reason,
	}
	payload := map[string]any{"hookSpecificOutput": hookOutput}
	if halt {
		payload["continue"] = false
		payload["stopReason"] = reason
	}
	if data, err := json.Marshal(payload); err == nil {
		fmt.Fprintln(os.Stdout, string(data))
	}
	fmt.Fprintf(os.Stderr, "gate: blocked — %s\n", reason)
}

// emitAllow writes the PreToolUse allow envelope, telling claude to
// skip the permission prompt and run the tool directly.
//
// Why this is mandatory: if we exit 0 with no JSON, claude falls
// back to its built-in permission flow. In headless `claude -p`
// runs there's no UI to prompt, so the tool either hangs or gets
// sandbox-blocked even though our gate already approved it. The
// allow envelope short-circuits that path.
//
// Pair with `return 0`. Reason is shown in claude's audit log; "" is
// fine for non-noteworthy approvals (whitelist match, auto-approved).
func emitAllow(reason string) {
	payload := map[string]any{
		"hookSpecificOutput": map[string]any{
			"hookEventName":            "PreToolUse",
			"permissionDecision":       "allow",
			"permissionDecisionReason": reason,
		},
	}
	if data, err := json.Marshal(payload); err == nil {
		fmt.Fprintln(os.Stdout, string(data))
	}
}

// socketDialTimeout caps the time we'll wait for the daemon's socket
// to accept our connection. Short — if the daemon is up at all the
// connect is sub-millisecond; if it's not we'd rather fail-safe
// quickly than stall claude's hook.
const socketDialTimeout = 2 * time.Second

// socketResponseTimeout is the upper bound for waiting on the daemon
// reply. The daemon owns the real approval deadline — it may be a
// configured timeout or, by default, "as long as a browser tab is
// watching" — so this is only a backstop against a daemon that has
// wedged and will never answer at all. Keep it comfortably above any
// deadline an operator would plausibly configure; the daemon always
// replies first in normal operation.
//
// Must stay under the PreToolUse hook timeout claude is given (see
// gate.ClaudeSettings) or claude kills us before we can answer.
const socketResponseTimeout = 55 * time.Minute

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "version", "--version", "-v":
			// Single-line, installer-probe-friendly format matching the
			// main app's `<app> version vX.Y.Z` output.
			fmt.Printf("%s version %s\n", gate.AppName()+"-gate", Version)
			return
		case "--config", "-config", "config":
			printConfig()
			return
		case gate.PathGuardFlag:
			os.Exit(runPathGuard(os.Args[2:], os.Stdin, os.Stderr))
		case "--probe-deny":
			// Always-deny mode for ProbeGateSupport. Drains stdin so
			// the provider's hook write doesn't block, then emits the
			// deny envelope (per provider's contract) + exits 0. If
			// the provider honors the contract the tool is cancelled;
			// if not, the probe sees the side effect and reports
			// unsupported.
			//
			// Optional `--provider=<name>` second arg picks the deny
			// envelope shape. Empty / absent → claude shape (default
			// for backward compat with existing claude-only callers).
			providerName := parseProviderArg(os.Args[2:])
			_, _ = io.Copy(io.Discard, os.Stdin)
			emitBlockForProvider(providerName, "probe: forced deny")
			return
		}
	}
	exitCode := run()
	os.Exit(exitCode)
}

// parseProviderArg extracts the value of --provider=X (or --provider X)
// from a list of args, returning "" when absent. Tolerates unknown
// flags to keep the parser permissive — we only care about one key.
func parseProviderArg(args []string) string {
	for i, a := range args {
		switch {
		case strings.HasPrefix(a, "--provider="):
			return strings.TrimPrefix(a, "--provider=")
		case a == "--provider" && i+1 < len(args):
			return args[i+1]
		}
	}
	return ""
}

// emitBlockForProvider writes the deny envelope in the format the
// named provider expects. Falls back to claude's shape when name is
// empty or unknown — claude is the canonical reference and was the
// only supported provider before the multi-provider refactor, so
// preserving that shape keeps existing `ProbeGateSupport` callers
// working without changes.
func emitBlockForProvider(name, reason string) {
	switch name {
	case "codex":
		// Codex accepts a flat permissionDecision object with reason.
		// Per OpenAI's hooks doc (codex 0.129) exit-0 + JSON is the
		// safe path; exit 2 + stderr also works but is harder to test.
		payload := map[string]any{
			"permissionDecision": "deny",
			"reason":             reason,
		}
		if data, err := json.Marshal(payload); err == nil {
			fmt.Fprintln(os.Stdout, string(data))
		}
		fmt.Fprintf(os.Stderr, "gate: blocked — %s\n", reason)
	case "gemini":
		// Per public docs gemini reads `decision: deny` with reason.
		// UNVERIFIED — flip the shape once an integrator validates.
		payload := map[string]any{
			"decision": "deny",
			"reason":   reason,
		}
		if data, err := json.Marshal(payload); err == nil {
			fmt.Fprintln(os.Stdout, string(data))
		}
		fmt.Fprintf(os.Stderr, "gate: blocked — %s\n", reason)
	default:
		emitBlock(reason)
	}
}

// printConfig dumps resolved app name and every path the gate writes
// to. Use when the hook fires but data lands in the wrong tree —
// usually means BuildAppName ldflag wasn't injected and gate fell
// back to "wick" instead of e.g. "wick-lab".
func printConfig() {
	app := gate.AppName()
	exe, _ := os.Executable()
	home, _ := os.UserHomeDir()

	// Data dir must be derived from `app` (gate.AppName(), exe-derived for
	// sidecars), NOT appname.DataDir() — that one keys off appname.Resolve()
	// and would report a different tree than the one this binary actually
	// writes to whenever the sidecar name and the ldflag disagree.
	dataDir := filepath.Join(home, "."+app)
	dataDirNote := "(default)"
	// The hook inherits its env from the provider CLI, which inherits from
	// wick. When that chain breaks the override is missing here but present
	// in the daemon, so print which source won — that mismatch is exactly
	// the "hook fires but data lands in the wrong tree" symptom.
	if override := appname.DataDirOverride(); override != "" {
		dataDir = override
		dataDirNote = "($" + appname.DataDirEnv + ")"
	}
	logDir := filepath.Join(dataDir, "logs")

	fmt.Printf("app_name:         %s\n", app)
	fmt.Printf("executable:       %s\n", exe)
	fmt.Printf("home:             %s\n", home)
	fmt.Printf("data_dir:         %s %s\n", dataDir, dataDirNote)
	fmt.Printf("spec:             %s\n", gate.SharedSpecPath(app))
	fmt.Printf("socket:           %s\n", gate.SharedSocketPath(app))
	fmt.Printf("commands_jsonl:   %s\n", gate.SharedCommandsPath(app))
	fmt.Printf("daily_log_dir:    %s\n", logDir)

	if st, err := os.Stat(gate.SharedSpecPath(app)); err == nil {
		fmt.Printf("spec_size:        %d bytes (mtime %s)\n", st.Size(), st.ModTime().UTC().Format(time.RFC3339))
	} else {
		fmt.Printf("spec_size:        MISSING (%v)\n", err)
	}
}

// run is split out so tests can drive the same logic without
// invoking os.Exit. Returns the exit code we'd give claude.
//
// Logging strategy: every stage of the decision flow emits one
// commands.jsonl entry. The terminal entry (status=allowed|blocked)
// is what the UI shows; intermediate "stage=..." entries are the
// audit trail an operator walks when behavior looks wrong. All
// entries share the same RequestID so a grep gives the full story
// of one command.
func run() int {
	requestID := newRequestID()
	app := gate.AppName()

	// Tail-log the invocation entry point before doing anything else
	// so operators can see "gate fired" even when later steps fail
	// (spec missing, stdin parse error, etc.).
	gate.LogDaily(app, "info", "gate invoked", map[string]any{
		"request_id": requestID,
		"pid":        os.Getpid(),
	})

	// A spawn with approvals off loaded a hook another session of the
	// same project wrote: nobody is meant to be asked. A Team agent's own
	// spec (its Bash rules) still applies.
	if os.Getenv(gate.BypassEnv) == "1" && gate.SpecArg(os.Args[1:]) == "" {
		_, _ = io.Copy(io.Discard, os.Stdin)
		gate.LogDaily(app, "info", "allowed: spawn runs in bypass", map[string]any{"request_id": requestID})
		return 0
	}

	spec, err := gate.LoadSpec(app)
	// A Team agent's spawn names its own spec: its Bash rules replace the
	// shared whitelist (see gate.AgentSpec).
	agentSpecPath := gate.SpecArg(os.Args[1:])
	var agentSpec *gate.AgentSpec
	if err == nil && agentSpecPath != "" {
		as, aerr := gate.LoadAgentSpec(agentSpecPath)
		if aerr != nil {
			gate.LogDaily(app, "error", "load agent spec", map[string]any{
				"request_id": requestID,
				"error":      aerr.Error(),
			})
			_, _ = io.Copy(io.Discard, os.Stdin)
			emitBlock("agent gate spec unreadable: " + aerr.Error())
			return 0
		}
		agentSpec = &as
		spec.Rules = as.Rules
		spec.DefaultScope = as.DefaultScope
	}
	if err != nil {
		gate.LogDaily(app, "error", "load spec", map[string]any{
			"request_id": requestID,
			"error":      err.Error(),
		})
		fmt.Fprintf(os.Stderr, "gate: load spec: %v\n", err)
		return 2
	}

	logStage(requestID, "received", "", "", "", "", "")

	in, perr := readHookInput(os.Stdin, stdinReadTimeout)
	if perr != nil {
		gate.LogDaily(app, "warn", "stdin parse blocked", map[string]any{
			"request_id": requestID,
			"error":      perr.Error(),
		})
		logTerminalEntry(requestID, "Bash", "", "", "blocked", "", "stdin parse: "+perr.Error())
		emitBlock("stdin parse: " + perr.Error())
		return 0
	}

	// By role: the person chatting may be barred from some native tools
	// (a guest without Bash or Write).
	if reason := roleDenial(app, in.ToolName); reason != "" {
		logTerminalEntry(requestID, in.ToolName, "", in.CWD, "blocked", "role_tools", reason)
		emitDeny(reason, false)
		return 0
	}

	// Route on what the call DOES, not on the tool's name. Any tool
	// carrying shell text is gated as a command — PowerShell used to fall
	// through to the path gate, where it had no path, so every call
	// collapsed onto one match key and a single "allow this session"
	// silently approved every later PowerShell command in that session.
	cmd := commandFromInput(in)
	if cmd == "" {
		return runPathGate(requestID, spec, in)
	}
	// Tool name rides through so the prompt, the log, and the match key
	// all name the interpreter that will actually run this.
	tool := in.ToolName
	if tool == "" {
		tool = "Bash"
	}
	cwd := in.CWD
	claudeSID := in.SessionID
	if agentSpec != nil && agentSpec.NoBash {
		logTerminalEntry(requestID, tool, cmd, cwd, "blocked", "agent_no_bash", "")
		emitBlock("Bash is switched off for this agent")
		return 0
	}

	// Whitelist match — fastest happy path.
	matcher := gate.NewMatcher(spec.Rules, spec.DefaultScope)
	if allow, _ := matcher.Decide(cmd); allow {
		gate.LogDaily(app, "info", "allowed via whitelist", map[string]any{
			"request_id": requestID,
			"cmd":        cmd,
		})
		logTerminalEntry(requestID, tool, cmd, cwd, "allowed", "whitelist", "")
		emitAllow("whitelist")
		return 0
	}

	// Auto-approved (user clicked "Always allow" earlier). Same
	// zero-latency path as whitelist; daemon doesn't even need to
	// be running.
	key := gate.MatchKey(tool, cmd)
	if gate.IsAutoApproved(spec, key) {
		gate.LogDaily(app, "info", "allowed via auto_approved", map[string]any{
			"request_id": requestID,
			"cmd":        cmd,
			"match_key":  key,
		})
		logTerminalEntry(requestID, tool, cmd, cwd, "allowed", "auto_approved", "")
		emitAllow("auto_approved")
		return 0
	}

	// Interactive approval — dial the shared daemon socket.
	socketPath := gate.SharedSocketPath(app)
	gate.LogDaily(app, "info", "dial daemon", map[string]any{
		"request_id": requestID,
		"cmd":        cmd,
		"socket":     socketPath,
	})
	logStage(requestID, "socket_dial", tool, cmd, cwd, "", socketPath)
	decision, reason, err := requestApprovalWithLog(socketPath, tool, cmd, cwd, claudeSID, key, requestID)
	if err != nil && agentSpec != nil {
		// A Team agent's command never runs unasked: with no daemon to
		// ask, it is blocked instead of the fail-open below.
		logTerminalEntry(requestID, tool, cmd, cwd, "blocked", "no_socket", err.Error())
		emitBlock("approval unavailable: " + err.Error())
		return 0
	}
	if err != nil {
		// Fail-open: when the daemon socket is unavailable the wick
		// server isn't running (or this isn't a wick session).
		// Allow the command rather than blocking the user's shell.
		gate.LogDaily(app, "warn", "approval rpc unavailable (allowed)", map[string]any{
			"request_id": requestID,
			"cmd":        cmd,
			"error":      err.Error(),
		})
		logTerminalEntry(requestID, tool, cmd, cwd, "allowed", "no_socket", err.Error())
		emitAllow("no_socket")
		return 0
	}
	if gate.IsApprove(decision) {
		gate.LogDaily(app, "info", "allowed via "+decision, map[string]any{
			"request_id": requestID,
			"cmd":        cmd,
			"reason":     reason,
		})
		logTerminalEntry(requestID, tool, cmd, cwd, "allowed", decision, reason)
		emitAllow(decision)
		return 0
	}
	gate.LogDaily(app, "warn", "blocked: "+decision, map[string]any{
		"request_id": requestID,
		"cmd":        cmd,
		"reason":     reason,
	})
	logTerminalEntry(requestID, tool, cmd, cwd, "blocked", decision, reason)
	// A guided refusal keeps the turn alive so the agent can act on the
	// reason; a plain block ends it.
	emitDeny(reason, gate.HaltsTurn(decision))
	return 0
}

// isAlwaysAllowedTool returns true for tools whose own purpose is to
// prompt the user — gating them would force the user to approve a
// tool that exists to ask the user. Covers Claude's built-in
// AskUserQuestion + any MCP tool whose name ends in "ask_user" (wick's
// own MCP exposes mcp__<server>__ask_user; the suffix match keeps the
// list robust to server-name changes between transports).
//
// AskUserQuestion is bridged into the wick ask_user card by the daemon
// (see internal/agents/pool.askUserBridge) — the daemon parses the
// tool_use, renders the question, and sends a tool_result frame back
// into Claude's stdin. The gate just needs to get out of the way.
func isAlwaysAllowedTool(name string) bool {
	// Plain (non-MCP) Claude Code tools that are pure infrastructure:
	// AskUserQuestion renders its own prompt; ToolSearch only loads
	// deferred MCP tool schemas (no side effects). Gating either is
	// pure noise — and ToolSearch sits in front of every wick MCP call,
	// so prompting on it would double the approvals.
	switch name {
	case "AskUserQuestion", "ToolSearch":
		return true
	}
	if !strings.HasPrefix(name, "mcp__") {
		return false
	}
	// wick's own meta tools the agent runs autonomously: ask_user (its
	// whole purpose is to prompt the user), the read-only discovery /
	// info tools, and session housekeeping (info + title). None of these
	// reach an external service or mutate anything outside wick's own
	// session metadata, so routing them through the per-tool approval
	// prompt is pure noise. wick_execute is deliberately NOT here — that
	// is the one that runs a real connector op and must stay gated.
	for _, suffix := range alwaysAllowedMCPSuffixes {
		if strings.HasSuffix(name, suffix) {
			return true
		}
	}
	return false
}

// alwaysAllowedMCPSuffixes lists the wick MCP tool name suffixes that
// bypass interactive gate approval. Matched against the full
// "mcp__<server>__<tool>" name via HasSuffix so the server segment is
// irrelevant. Keep wick_execute OFF this list.
var alwaysAllowedMCPSuffixes = []string{
	"__ask_user",
	"__wick_list",
	"__wick_search",
	"__wick_get",
	"__wick_info",
	"__wick_list_providers",
	"__wick_skill_list",
	"__wick_session_info",
	"__wick_set_title",
	"__wick_session_workspace",
}

// runPathGate handles non-Bash tool calls (Read, Write, Edit, Glob, MCP, etc.).
// File tools enforce scope restriction; unknown/MCP tools always go to
// interactive approval so the user sees every tool call.
func runPathGate(requestID string, spec gate.Spec, in hookInput) int {
	path := pathFromInput(in)
	tool := in.ToolName

	// Always-allow list: AskUserQuestion / ask_user (whose entire purpose
	// is to prompt the user — gating them is circular) plus wick's
	// read-only and session-housekeeping meta tools (see
	// isAlwaysAllowedTool). None mutate anything outside wick's own
	// session metadata, so the per-tool approval prompt is pure noise.
	if isAlwaysAllowedTool(tool) {
		logTerminalEntry(requestID, tool, path, in.CWD, "allowed", "always_allow", "")
		emitAllow("always_allow")
		return 0
	}

	// Unknown tool (MCP or future tool) — no path to scope-check.
	// Always ask the user rather than silently allowing.
	//
	// With no path, MatchKey returns "" and neither the auto-approved
	// list nor the session set can match it, so every such call reaches
	// the user. That is deliberate: a remembered decision describes one
	// specific command, and we have not been able to read this one.
	knownFileTool := tool == "Read" || tool == "Write" || tool == "Edit" || tool == "Glob" || tool == "LS"
	if !knownFileTool {
		key := gate.MatchKey(tool, path)
		if gate.IsAutoApproved(spec, key) {
			logTerminalEntry(requestID, tool, path, in.CWD, "allowed", "auto_approved", "")
			emitAllow("auto_approved")
			return 0
		}
		socketPath := gate.SharedSocketPath(gate.AppName())
		decision, reason, err := requestApprovalWithLog(socketPath, tool, path, in.CWD, in.SessionID, key, requestID)
		if err != nil {
			logTerminalEntry(requestID, tool, path, in.CWD, "allowed", "no_socket", err.Error())
			emitAllow("no_socket")
			return 0
		}
		if gate.IsApprove(decision) {
			logTerminalEntry(requestID, tool, path, in.CWD, "allowed", decision, reason)
			emitAllow(decision)
			return 0
		}
		logTerminalEntry(requestID, tool, path, in.CWD, "blocked", decision, reason)
		emitDeny(fmt.Sprintf("%s — %s", tool, reason), gate.HaltsTurn(decision))
		return 0
	}

	// Known file tool: no path extracted — nothing to scope-check, allow.
	if path == "" {
		logTerminalEntry(requestID, tool, "", in.CWD, "allowed", "no_path", "")
		emitAllow("no_path")
		return 0
	}
	// Relative path: resolve against CWD before scope check so traversal
	// sequences like "../../etc/passwd" are caught by PathWithinScope.
	// Use filepath.IsAbs for cross-platform: Windows paths (C:\...) are
	// absolute but don't start with "/", so HasPrefix alone misses them.
	if !strings.HasPrefix(path, "/") && !filepath.IsAbs(path) {
		if in.CWD != "" {
			path = filepath.Clean(filepath.Join(in.CWD, path))
		}
		// If CWD is empty the path stays relative; scope check below
		// treats it as within-scope (safe default when workspace unknown).
	}

	// Within default scope → allow immediately.
	if spec.DefaultScope != "" && gate.PathWithinScope(path, spec.DefaultScope) {
		logTerminalEntry(requestID, tool, path, in.CWD, "allowed", "scope", "")
		emitAllow("scope")
		return 0
	}

	// Auto-approved.
	key := gate.MatchKey(tool, path)
	if gate.IsAutoApproved(spec, key) {
		logTerminalEntry(requestID, tool, path, in.CWD, "allowed", "auto_approved", "")
		emitAllow("auto_approved")
		return 0
	}

	// Interactive approval via shared socket.
	socketPath := gate.SharedSocketPath(gate.AppName())
	decision, reason, err := requestApprovalWithLog(socketPath, tool, path, in.CWD, in.SessionID, key, requestID)
	if err != nil {
		// Fail-open: socket unavailable means wick not running.
		logTerminalEntry(requestID, tool, path, in.CWD, "allowed", "no_socket", err.Error())
		emitAllow("no_socket")
		return 0
	}
	if gate.IsApprove(decision) {
		logTerminalEntry(requestID, tool, path, in.CWD, "allowed", decision, reason)
		emitAllow(decision)
		return 0
	}
	logTerminalEntry(requestID, tool, path, in.CWD, "blocked", decision, reason)
	emitDeny(fmt.Sprintf("%s(%q) — %s", tool, path, reason), gate.HaltsTurn(decision))
	return 0
}

// logStage writes one intermediate audit-trail entry. Used to track
// progress through the decision flow before a terminal status is
// known. reason can hold extra metadata (e.g. socket path on dial).
//
// tool names the interpreter the call belongs to; "" is logged as Bash
// for the pre-parse stages, where the tool is not known yet.
func logStage(requestID, stage, tool, cmd, cwd, decision, reason string) {
	if tool == "" {
		tool = "Bash"
	}
	entry := gate.Entry{
		Timestamp: time.Now().UTC(),
		Stage:     stage,
		Tool:      tool,
		Cmd:       cmd,
		WorkDir:   cwd,
		Decision:  decision,
		Reason:    reason,
		RequestID: requestID,
	}
	_ = gate.Append(gate.AppName(), entry)
}

// logTerminalEntry writes the final allowed/blocked entry for any tool.
// This is the row the UI Commands tab displays as the user-visible decision.
func logTerminalEntry(requestID, tool, cmd, cwd, status, decision, reason string) {
	key := ""
	if cmd != "" {
		key = gate.MatchKey(tool, cmd)
	}
	entry := gate.Entry{
		Timestamp: time.Now().UTC(),
		Tool:      tool,
		Cmd:       cmd,
		WorkDir:   cwd,
		Status:    status,
		Decision:  decision,
		Reason:    reason,
		RequestID: requestID,
		MatchKey:  key,
	}
	_ = gate.Append(gate.AppName(), entry)
}

// requestApprovalWithLog dials the shared daemon socket, sends one
// ApprovalRequest, and blocks for the reply. Each step (dial, send,
// recv) emits a `stage=...` entry so the operator can pinpoint
// exactly where a stuck approval got stuck. requestID ties all
// stages together; pass "" to skip the per-stage audit logging
// (used by tests). On any IO error the caller fail-safes to block.
// toolName is the Claude tool name (e.g. "Bash", "Read", "Glob").
func requestApprovalWithLog(socketPath, toolName, cmd, cwd, claudeSID, matchKey, requestID string) (decision, reason string, err error) {
	conn, err := net.DialTimeout("unix", socketPath, socketDialTimeout)
	if err != nil {
		if requestID != "" {
			logStage(requestID, "socket_error", toolName, cmd, cwd, "", "dial: "+err.Error())
		}
		return "", "", fmt.Errorf("dial %q: %w", socketPath, err)
	}
	defer conn.Close()

	socketReqID := newRequestID()
	req := gate.ApprovalRequest{
		ID:        socketReqID,
		SessionID: claudeSID,
		Tool:      toolName,
		Cmd:       cmd,
		WorkDir:   cwd,
		MatchKey:  matchKey,
		Timestamp: time.Now().UnixMilli(),
	}

	_ = conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		if requestID != "" {
			logStage(requestID, "socket_error", toolName, cmd, cwd, "", "send: "+err.Error())
		}
		return "", "", fmt.Errorf("send request: %w", err)
	}
	if requestID != "" {
		logStage(requestID, "socket_sent", toolName, cmd, cwd, "", "request_id="+socketReqID)
	}

	_ = conn.SetReadDeadline(time.Now().Add(socketResponseTimeout))
	var resp gate.ApprovalResponse
	if err := json.NewDecoder(conn).Decode(&resp); err != nil {
		if requestID != "" {
			logStage(requestID, "socket_error", toolName, cmd, cwd, "", "recv: "+err.Error())
		}
		return "", "", fmt.Errorf("read response: %w", err)
	}
	if requestID != "" {
		logStage(requestID, "socket_recv", toolName, cmd, cwd, resp.Decision, resp.Reason)
	}
	return resp.Decision, resp.Reason, nil
}

// newRequestID mints a 128-bit hex token. crypto/rand because the
// daemon uses the id as a map key and we want zero collisions per
// session.
func newRequestID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("ts-%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}

// readHookInput reads the entire stdin payload (claude writes one
// JSON object then EOF), parses it, and returns the full hookInput.
// Caps wall-time via timeout.
func readHookInput(r io.Reader, timeout time.Duration) (hookInput, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	type result struct {
		data []byte
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		data, err := io.ReadAll(r)
		ch <- result{data, err}
	}()

	var data []byte
	select {
	case <-ctx.Done():
		return hookInput{}, fmt.Errorf("stdin read timeout after %v", timeout)
	case res := <-ch:
		if res.err != nil {
			return hookInput{}, fmt.Errorf("stdin read: %w", res.err)
		}
		data = res.data
	}

	if len(data) == 0 {
		return hookInput{}, fmt.Errorf("empty stdin")
	}
	var in hookInput
	if err := json.Unmarshal(data, &in); err != nil {
		return hookInput{}, fmt.Errorf("hook input parse: %w", err)
	}
	return in, nil
}

// pathFromInput extracts the primary filesystem path from a non-Bash tool's
// input. Returns "" when no path can be determined (relative pattern, etc.).
func pathFromInput(in hookInput) string {
	switch in.ToolName {
	case "Read", "Write", "Edit":
		return in.ToolInput.FilePath
	case "Glob":
		// Prefer explicit path (search root). Fall back to extracting the
		// non-wildcard prefix from the pattern.
		if in.ToolInput.Path != "" {
			return in.ToolInput.Path
		}
		p := in.ToolInput.Pattern
		if i := strings.IndexAny(p, "*?["); i >= 0 {
			p = p[:i]
		}
		return strings.TrimRight(p, "/")
	case "LS":
		return in.ToolInput.Path
	}
	return ""
}

// roleDenial says why the person chatting in this spawn's wick session may
// not use tool (By role), "" when they may. wick names the session in the
// env and rewrites that session's limits on every message; an unreadable
// limits file refuses rather than lifting the limit.
func roleDenial(app, tool string) string {
	sid := os.Getenv(gate.SessionEnv)
	if sid == "" || tool == "" {
		return ""
	}
	sr, ok, err := gate.LoadSessionRole(app, sid)
	if err != nil {
		return "role limits unreadable, refusing: " + err.Error()
	}
	if ok && sr.Denies(tool) {
		return fmt.Sprintf("the person chatting has role %q on this agent, which may not use %s. Do the task without it, or say it needs someone with more access.", sr.Role, tool)
	}
	return ""
}

// runPathGuard is the path guard hook: exit 2 (claude blocks the call and
// shows stderr to the agent) when the tool call reaches into another
// agent's project or session, 0 otherwise. A spec it cannot read blocks
// too: a guard that fails open is no guard.
func runPathGuard(args []string, stdin io.Reader, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "path guard: no spec given")
		return 2
	}
	spec, err := gate.LoadPathGuardSpec(args[0])
	if err != nil {
		fmt.Fprintf(stderr, "path guard: cannot read its spec (%v); blocking\n", err)
		return 2
	}
	var in struct {
		CWD       string         `json:"cwd"`
		ToolName  string         `json:"tool_name"`
		ToolInput map[string]any `json:"tool_input"`
	}
	if err := json.NewDecoder(stdin).Decode(&in); err != nil {
		fmt.Fprintf(stderr, "path guard: unreadable hook input (%v); blocking\n", err)
		return 2
	}
	// The path guard is installed on every claude spawn, approvals on or
	// off, so the per-person tool limits (By role) hold here too.
	if reason := roleDenial(gate.AppName(), in.ToolName); reason != "" {
		fmt.Fprintln(stderr, reason)
		return 2
	}
	if p := gate.CheckPathGuard(spec, gate.PathGuardInput{CWD: in.CWD, ToolInput: in.ToolInput}); p != "" {
		fmt.Fprintln(stderr, gate.PathGuardMessage(p))
		return 2
	}
	return 0
}
