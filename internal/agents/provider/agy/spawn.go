// Package agy implements provider.Spawner for the Antigravity CLI (`agy`).
//
// Headless contract (verified against agy 1.5.29 `--help`):
//
//	agy --input-format stream-json --output-format stream-json
//	    [--dangerously-skip-permissions] [--model <slug>] [--effort <id>]
//	    [--conversation <conversation_id>]
//
// No -p: it takes the next argument as its prompt. With stream-json
// input the process stays alive and reads one user
// message per stdin line ({"event":"user","message":{"content":"..."}}),
// so agy runs in wick's append mode like claude: one process, many turns.
// The conversation_id from the init/result frames is the resume handle.
//
// agy has no system-prompt flag. The preset rides on the FIRST message of
// a fresh conversation (see MessageEncoder); a resumed conversation
// already holds it.
package agy

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"

	"github.com/rs/zerolog/log"

	provider "github.com/yogasw/wick/internal/agents/provider"
	"github.com/yogasw/wick/internal/agents/provider/procgroup"
	"github.com/yogasw/wick/internal/agents/skillsync"
	"github.com/yogasw/wick/internal/pkg/envscrub"
	"github.com/yogasw/wick/pkg/safeexec"
)

// Spawner spawns the real `agy` binary.
type Spawner struct {
	Binary string // empty → "agy"
	// BinaryFn re-resolves a wick-managed binary at every Spawn.
	BinaryFn func() string
	// MCPToken is the per-session credential for wick's MCP server,
	// handed over as WICK_MCP_TOKEN (see mcp_config.go).
	MCPToken string
	// SkipPermissions adds --dangerously-skip-permissions. Set ONLY when no
	// gate is active (same rule as claude's bypass / gemini's --yolo).
	SkipPermissions bool
	ExtraArgs       []string
}

// buildArgs assembles agy's argv for one spawn.
func buildArgs(opt provider.SpawnOptions, skipPerms bool, extra []string) []string {
	args := []string{"--input-format", "stream-json", "--output-format", "stream-json"}
	if skipPerms && !slices.Contains(extra, "--dangerously-skip-permissions") {
		args = append(args, "--dangerously-skip-permissions")
	}
	args = append(args, extra...)
	model, passEffort := spawnModel(opt.Instance, opt.ModelID, opt.Effort)
	opt.ModelID = model
	args = append(args, provider.ModelArgs(opt, args)...)
	if passEffort && opt.Effort != "" && !slices.Contains(args, "--effort") {
		args = append(args, "--effort", opt.Effort)
	}
	if opt.ResumeID != "" {
		args = append(args, "--conversation", opt.ResumeID)
	}
	return args
}

// Spawn starts the subprocess.
func (s Spawner) Spawn(ctx context.Context, opt provider.SpawnOptions) (provider.Process, error) {
	bin := provider.SpawnBinary(s.Binary, s.BinaryFn)
	if bin == "" {
		bin = "agy"
	}
	resolved, err := safeexec.ResolveBin(bin)
	if err != nil {
		return nil, fmt.Errorf("agy binary not found: %w", err)
	}
	bin = resolved

	extra := append(append([]string{}, s.ExtraArgs...), opt.ExtraArgs...)
	args := buildArgs(opt, s.SkipPermissions, extra)

	execBin, execArgs, scopeUnit := opt.MemGuard.Wrap(bin, args, "agy", opt.SpawnSeq)

	cmd := safeexec.CommandContext(ctx, execBin, execArgs...)
	cmd.Dir = opt.Workspace
	cmd.Env = append(envscrub.ScrubOSEnv(), opt.ExtraEnv...)
	if endpoint := mcpEndpointFromEnv(); endpoint != "" && s.MCPToken != "" {
		if err := ensureMCPEntry(homeFor(cmd.Env), endpoint); err != nil {
			log.Warn().Err(err).Msg("agents.spawn: agy wick MCP entry not written; the agent runs without wick tools")
		} else {
			cmd.Env = append(cmd.Env, mcpTokenEnvVar+"="+s.MCPToken)
		}
	}
	hideConsole(cmd)
	procgroup.Apply(cmd)

	addedEnv := provider.MaskSpawnEnv(opt.ExtraEnv)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("stdout pipe: %w", err)
	}
	cmd.Stderr = os.Stderr

	log.Info().
		Str("bin", bin).
		Strs("argv", provider.RedactArgv(args)).
		Str("cwd", opt.Workspace).
		Str("resume", opt.ResumeID).
		Msg("agents.spawn: starting (agy)")
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		log.Error().Err(err).Str("bin", bin).Msg("agents.spawn: agy start failed")
		return nil, fmt.Errorf("start agy: %w", err)
	}
	opt.MemGuard.BiasChild(cmd.Process.Pid)

	log.Info().Int("pid", cmd.Process.Pid).Str("bin", bin).
		Str("scope", scopeUnit).Msg("agents.spawn: started (agy)")
	return &process{
		cmd: cmd, stdin: stdin, stdout: stdout, env: addedEnv,
		scopeUnit: scopeUnit, realBin: bin, realArgv: args,
	}, nil
}

// MessageEncoder returns the stdin encoder for one agy process. The
// preset (plus wick's built-in skill catalog) is prepended to the first
// message of a fresh conversation, because agy has no system-prompt flag;
// a resumed conversation (resumeID set) already carries it.
func MessageEncoder(preset, resumeID string, skipSkills ...string) func(string) string {
	system := ""
	if resumeID == "" {
		system = strings.TrimSpace(skillsync.AppendBuiltinCatalog(preset, skipSkills...))
	}
	var once sync.Once
	return func(text string) string {
		body := text
		once.Do(func() {
			if system != "" {
				body = "<system_instructions>\n" + system + "\n</system_instructions>\n\n" + text
			}
		})
		return EncodeUser(body)
	}
}

// EncodeUser wraps text as one agy stream-json user line (no newline; the
// agent adds it).
func EncodeUser(text string) string {
	return `{"event":"user","message":{"content":` + provider.JSONString(text) + `}}`
}

type process struct {
	cmd       *exec.Cmd
	stdin     io.WriteCloser
	stdout    io.ReadCloser
	env       []string
	scopeUnit string
	realBin   string
	realArgv  []string
}

func (p *process) ScopeUnit() string     { return p.scopeUnit }
func (p *process) Stdout() io.Reader     { return p.stdout }
func (p *process) Stdin() io.WriteCloser { return p.stdin }
func (p *process) Env() []string         { return p.env }
func (p *process) Wait() error           { return p.cmd.Wait() }
func (p *process) Pid() int {
	if p.cmd == nil || p.cmd.Process == nil {
		return 0
	}
	return p.cmd.Process.Pid
}
func (p *process) Binary() string {
	if p.realBin != "" {
		return p.realBin
	}
	if p.cmd == nil {
		return ""
	}
	return p.cmd.Path
}
func (p *process) Argv() []string {
	out := make([]string, len(p.realArgv))
	copy(out, p.realArgv)
	return out
}
func (p *process) Kill() error {
	if p.cmd.Process == nil {
		return nil
	}
	return p.cmd.Process.Kill()
}
