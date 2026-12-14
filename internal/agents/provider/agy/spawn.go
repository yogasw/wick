// Package agy implements provider.Spawner for the Antigravity CLI (`agy`).
//
// agy runs as an ACP server (verified against agy 1.5.30):
//
//	agy acp [--dangerously-skip-permissions]
//
// ACP (JSON-RPC over stdio) is the only agy mode that takes MCP servers per
// session with their headers, which wick needs: its MCP bearer is unique
// per wick session. acp.go adapts the ACP stream to the stream-json lines
// the rest of wick already reads (event.AgyParser), so the process keeps
// wick's append mode: one process, many turns, one user line per turn.
// The ACP sessionId is the resume handle (session/resume).
//
// agy has no system-prompt flag in this path either; the preset rides on
// the FIRST message of a fresh conversation (see MessageEncoder).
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

// buildArgs assembles agy's argv and the session plan for one spawn.
func buildArgs(opt provider.SpawnOptions, skipPerms bool, extra []string) ([]string, acpPlan) {
	args := []string{"acp"}
	if skipPerms && !slices.Contains(extra, "--dangerously-skip-permissions") {
		args = append(args, "--dangerously-skip-permissions")
	}
	args = append(args, extra...)
	plan := acpPlan{ResumeID: opt.ResumeID, Cwd: opt.Workspace, MCPName: sessionMCPName(opt.SessionID), AllowTools: skipPerms || slices.Contains(extra, "--dangerously-skip-permissions")}
	model, passEffort := spawnModel(opt.Instance, opt.ModelID, opt.Effort)
	opt.ModelID = model
	if m := provider.ModelArgs(opt, nil); len(m) == 2 && m[0] == "--model" {
		plan.Model = m[1]
	}
	if passEffort && opt.Effort != "" {
		plan.Effort = opt.Effort
	}
	return args, plan
}

// Spawn starts `agy acp` and the adapter between it and wick.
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
	args, plan := buildArgs(opt, s.SkipPermissions, extra)
	// One agy folder per provider instance (login, conversations, memory),
	// like opencode/omp; brain is shared by every instance and a sharer's
	// login links to its owner's. Sessions differ by cwd only.
	agyHome := ""
	if opt.Instance != nil {
		h, herr := provider.EnsureAgyHome(*opt.Instance)
		if herr != nil {
			log.Warn().Err(herr).Str("instance", opt.Instance.Name).Msg("agents.spawn: agy instance home not prepared")
		}
		agyHome = h
		if lerr := provider.EnsureAgyAuthLink(*opt.Instance); lerr != nil {
			log.Warn().Err(lerr).Str("instance", opt.Instance.Name).Msg("agents.spawn: agy shared login not linked")
		}
	}
	if agyHome != "" && !slices.Contains(args, "--gemini-dir") {
		args = append(args, "--gemini-dir", provider.AgyGeminiDir(agyHome))
	}

	execBin, execArgs, scopeUnit := opt.MemGuard.Wrap(bin, args, "agy", opt.SpawnSeq)

	cmd := safeexec.CommandContext(ctx, execBin, execArgs...)
	cmd.Dir = opt.Workspace
	cmd.Env = withAgyHome(append(envscrub.ScrubOSEnv(), opt.ExtraEnv...), agyHome)
	if endpoint := mcpEndpointFromEnv(); endpoint != "" && s.MCPToken != "" {
		plan.MCPURL, plan.MCPToken = endpoint, s.MCPToken
		// The old user-level entry sent a literal "${WICK_MCP_TOKEN}" and
		// only ever got 401: drop it so agy stops dialing it.
		if err := removeLegacyMCPEntry(homeFor(cmd.Env)); err != nil {
			log.Warn().Err(err).Msg("agents.spawn: agy legacy wick MCP entry not removed")
		}
	}
	hideConsole(cmd)
	procgroup.Apply(cmd)

	addedEnv := provider.MaskSpawnEnv(opt.ExtraEnv)

	agyIn, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("stdin pipe: %w", err)
	}
	agyOut, err := cmd.StdoutPipe()
	if err != nil {
		_ = agyIn.Close()
		return nil, fmt.Errorf("stdout pipe: %w", err)
	}
	cmd.Stderr = os.Stderr

	log.Info().
		Str("bin", bin).
		Strs("argv", provider.RedactArgv(args)).
		Str("cwd", opt.Workspace).
		Str("resume", opt.ResumeID).
		Str("model", plan.Model).
		Bool("wick_mcp", plan.MCPToken != "").
		Msg("agents.spawn: starting (agy acp)")
	if err := cmd.Start(); err != nil {
		_ = agyIn.Close()
		log.Error().Err(err).Str("bin", bin).Msg("agents.spawn: agy start failed")
		return nil, fmt.Errorf("start agy: %w", err)
	}
	opt.MemGuard.BiasChild(cmd.Process.Pid)

	wickInR, wickInW := io.Pipe()
	wickOutR, wickOutW := io.Pipe()
	p := &process{
		cmd: cmd, stdin: wickInW, stdout: wickOutR, env: addedEnv,
		scopeUnit: scopeUnit, realBin: bin, realArgv: args,
		adapterDone: make(chan struct{}),
	}
	ad := newACPAdapter(plan, agyIn, wickOutW)
	userLines := queueWick(wickInR)
	readDone := make(chan struct{})
	cacheDir := ""
	if plan.MCPToken != "" && plan.MCPName != mcpServerName {
		h := agyHome
		if h == "" {
			h = homeFor(cmd.Env)
		}
		cacheDir = mcpCacheDir(h, plan.MCPName)
	}
	go func() {
		ad.readAgy(agyOut)
		close(readDone)
		// The session's schema cache is rebuilt on the next connect; left
		// behind, one folder per session would pile up.
		if cacheDir != "" {
			_ = os.RemoveAll(cacheDir)
		}
		// agy is gone (exit, kill): unblock the wait for wick's next line.
		_ = wickInR.CloseWithError(io.EOF)
	}()
	go func() {
		defer close(p.adapterDone)
		defer func() { _ = wickOutW.Close() }()
		if err := ad.open(ctx); err != nil {
			log.Error().Err(err).Int("pid", cmd.Process.Pid).Msg("agents.spawn: agy acp session not opened")
			ad.emitError(err.Error())
			_ = agyIn.Close()
			_ = wickInR.Close()
			<-readDone
			return
		}
		ad.serveWick(ctx, userLines)
		// wick closed its side: let agy finish and exit.
		_ = agyIn.Close()
		<-readDone
	}()

	log.Info().Int("pid", cmd.Process.Pid).Str("bin", bin).
		Str("scope", scopeUnit).Msg("agents.spawn: started (agy acp)")
	return p, nil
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
	// adapterDone closes once the ACP adapter has written its last line.
	adapterDone chan struct{}
}

func (p *process) ScopeUnit() string     { return p.scopeUnit }
func (p *process) Stdout() io.Reader     { return p.stdout }
func (p *process) Stdin() io.WriteCloser { return p.stdin }
func (p *process) Env() []string         { return p.env }
func (p *process) Wait() error {
	err := p.cmd.Wait()
	if p.adapterDone != nil {
		<-p.adapterDone
	}
	return err
}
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

// withAgyHome points agy's HOME at the instance home: agy reads its login
// through HOME (with only --gemini-dir, session/new answers
// "Authentication required"). exec takes the last HOME, so it is appended.
func withAgyHome(env []string, home string) []string {
	if home == "" {
		return env
	}
	return append(env, "HOME="+home)
}
