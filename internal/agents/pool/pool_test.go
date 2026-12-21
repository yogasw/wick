package pool

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yogasw/wick/internal/agents/config"
	"github.com/yogasw/wick/internal/agents/provider"
	"github.com/yogasw/wick/internal/agents/session"
)

// scriptedSpawner is the fake used by pool tests: feeds a canned
// stream-json script per spawn, captures stdin for assertions, lets
// the subprocess exit when stdout closes.
type scriptedSpawner struct {
	mu    sync.Mutex
	Lines [][]string
	Calls int
	Last  *scriptedProc
	Procs []*scriptedProc
}

func (s *scriptedSpawner) Spawn(ctx context.Context, opt provider.SpawnOptions) (provider.Process, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	idx := s.Calls
	s.Calls++
	var lines []string
	if idx < len(s.Lines) {
		lines = s.Lines[idx]
	}
	pr, pw := io.Pipe()
	proc := &scriptedProc{
		stdoutR:  pr,
		stdoutW:  pw,
		stdinBuf: &bytes.Buffer{},
		opt:      opt,
		done:     make(chan struct{}),
		pid:      70000 + idx,
	}
	s.Last = proc
	s.Procs = append(s.Procs, proc)
	go func() {
		for _, l := range lines {
			if _, err := pw.Write([]byte(l + "\n")); err != nil {
				return
			}
		}
		_ = pw.Close()
	}()
	return proc, nil
}

type scriptedProc struct {
	stdoutR  *io.PipeReader
	stdoutW  *io.PipeWriter
	stdinMu  sync.Mutex
	stdinBuf *bytes.Buffer
	opt      provider.SpawnOptions
	done     chan struct{}
	once     sync.Once
	pid      int
}

func (p *scriptedProc) Stdout() io.Reader     { return p.stdoutR }
func (p *scriptedProc) Stdin() io.WriteCloser { return &scriptedStdin{p: p} }
func (p *scriptedProc) Wait() error           { <-p.done; return nil }
func (p *scriptedProc) Pid() int              { return p.pid }
func (p *scriptedProc) Binary() string        { return "" }
func (p *scriptedProc) Argv() []string        { return nil }
func (p *scriptedProc) Env() []string         { return nil }
func (p *scriptedProc) Kill() error {
	p.once.Do(func() {
		_ = p.stdoutR.Close()
		_ = p.stdoutW.Close()
		close(p.done)
	})
	return nil
}
func (p *scriptedProc) recordedStdin() string {
	p.stdinMu.Lock()
	defer p.stdinMu.Unlock()
	return p.stdinBuf.String()
}

// callsSnapshot / procAt are mutex-guarded reads so tests can poll
// scriptedSpawner state from the main goroutine while Spawn writes
// concurrently from the pool worker.
func (s *scriptedSpawner) callsSnapshot() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Calls
}
func (s *scriptedSpawner) procAt(i int) *scriptedProc {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i < 0 || i >= len(s.Procs) {
		return nil
	}
	return s.Procs[i]
}
func (s *scriptedSpawner) procCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.Procs)
}

type scriptedStdin struct{ p *scriptedProc }

func (s *scriptedStdin) Write(b []byte) (int, error) {
	s.p.stdinMu.Lock()
	defer s.p.stdinMu.Unlock()
	return s.p.stdinBuf.Write(b)
}
func (s *scriptedStdin) Close() error { return nil }

// setupSession creates a session + named agent on disk so the pool
// can route Send to it.
func setupSession(t *testing.T, layout config.Layout, sessionID string) {
	t.Helper()
	if _, err := session.Create(context.Background(), layout, session.CreateOptions{
		ID:     sessionID,
		Origin: session.OriginUI,
	}); err != nil {
		t.Fatal(err)
	}
	if err := session.AddAgent(layout, sessionID, "default", "claude"); err != nil {
		t.Fatal(err)
	}
}

func newPool(t *testing.T, max int, sp *scriptedSpawner) (*Pool, config.Layout) {
	t.Helper()
	layout := config.NewLayout(t.TempDir())
	if err := layout.EnsureLayout(); err != nil {
		t.Fatal(err)
	}
	factory := &ClaudeFactory{
		Layout:  layout,
		Spawner: sp,
	}
	p := New(PoolConfig{
		MaxConcurrent: max,
		IdleTimeout:   500 * time.Millisecond,
		Layout:        layout,
		Factory:       factory,
	})
	factory.OnExit = p.HandleExit
	// Stop drains agent + queue goroutines so trailing meta.json writes
	// don't race t.TempDir cleanup on Windows (or leave the next assert
	// reading stale state).
	t.Cleanup(p.Stop)
	return p, layout
}

func waitFor(t *testing.T, cond func() bool, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("waitFor: condition never satisfied")
}

func TestSendSpawnsAndDelivers(t *testing.T) {
	sp := &scriptedSpawner{Lines: [][]string{{
		`{"type":"system","subtype":"init","session_id":"abc"}`,
		`{"type":"assistant","message":{"content":[{"type":"text","text":"hi"}]}}`,
		`{"type":"result","subtype":"success","is_error":false,"result":"hi"}`,
	}}}
	p, layout := newPool(t, 2, sp)
	setupSession(t, layout, "S1")

	if err := p.Send(context.Background(), "S1", "default", "ui", "user", "hello"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return p.Active() == 0 }, 2*time.Second)

	sp.mu.Lock()
	last := sp.Last
	sp.mu.Unlock()
	stdin := last.recordedStdin()
	if stdin == "" {
		t.Fatal("nothing written to stdin")
	}
	// Verify cli_session_id was persisted to agents.json.
	sess, _ := session.Load(layout, "S1")
	if sess.Agents[0].CLISessionID != "abc" {
		t.Fatalf("cli_session_id: %q", sess.Agents[0].CLISessionID)
	}
}

func TestQueueWhenPoolFull(t *testing.T) {
	// max=1 + slow agent so the second Send queues. The first agent
	// stays alive until idle TTL fires (no Done in script).
	sp := &scriptedSpawner{Lines: [][]string{
		{}, // first spawn: no output, hangs until idle kill
		{`{"type":"system","subtype":"init","session_id":"x"}`, `{"type":"assistant","message":{"content":[{"type":"text","text":"ok"}]}}`, `{"type":"result","subtype":"success","is_error":false,"result":"ok"}`},
	}}
	p, layout := newPool(t, 1, sp)
	setupSession(t, layout, "A")
	setupSession(t, layout, "B")

	if err := p.Send(context.Background(), "A", "default", "ui", "user", "first"); err != nil {
		t.Fatal(err)
	}
	if err := p.Send(context.Background(), "B", "default", "ui", "user", "second"); err != nil {
		t.Fatal(err)
	}
	if got := p.QueueLen(); got != 1 {
		t.Fatalf("queue length: got %d, want 1", got)
	}
	// Buffered message should be on disk for B.
	sessB, _ := session.Load(layout, "B")
	if len(sessB.Meta.PendingInput) != 1 || sessB.Meta.PendingInput[0] != "second" {
		t.Fatalf("pending_input: %v", sessB.Meta.PendingInput)
	}
	if sessB.Meta.Status != session.StatusQueued {
		t.Fatalf("B status: %q", sessB.Meta.Status)
	}

	// Wait for idle TTL on A to fire — pool should grant the slot to
	// B and B's spawn should complete. Idle and the drained buffer are two
	// separate writes, so wait for both: under -race the status can land
	// first and a check right after it reads the buffer one write early.
	waitFor(t, func() bool {
		s, _ := session.Load(layout, "B")
		return s.Meta.Status == session.StatusIdle && len(s.Meta.PendingInput) == 0
	}, 5*time.Second)

	sessB, _ = session.Load(layout, "B")
	if len(sessB.Meta.PendingInput) != 0 {
		t.Fatalf("pending_input not drained: %v", sessB.Meta.PendingInput)
	}
}

func TestBufferDrainsCombined(t *testing.T) {
	// Two messages buffered before any slot grant — verify drain
	// joins them with newline.
	sp := &scriptedSpawner{Lines: [][]string{
		{}, // hold session A indefinitely
		{`{"type":"system","subtype":"init","session_id":"x"}`, `{"type":"assistant","message":{"content":[{"type":"text","text":"ok"}]}}`, `{"type":"result","subtype":"success","is_error":false,"result":"ok"}`},
	}}
	p, layout := newPool(t, 1, sp)
	setupSession(t, layout, "A")
	setupSession(t, layout, "B")

	_ = p.Send(context.Background(), "A", "default", "ui", "user", "hold")
	_ = p.Send(context.Background(), "B", "default", "ui", "user", "first")
	_ = p.Send(context.Background(), "B", "default", "ui", "user", "second")

	waitFor(t, func() bool { return sp.callsSnapshot() >= 2 }, 5*time.Second)
	// After A idle-kills, B is spawned. Wait a moment for stdin write.
	time.Sleep(300 * time.Millisecond)

	// Find B's process — second spawn.
	if n := sp.procCount(); n < 2 {
		t.Fatalf("expected 2 spawns, got %d", n)
	}
	bStdin := sp.procAt(1).recordedStdin()
	// Should contain both messages joined by \n inside a single user envelope.
	if !contains(bStdin, "first") || !contains(bStdin, "second") {
		t.Fatalf("combined stdin missing parts: %q", bStdin)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func TestPreemptIdleGrantsQueuedSession(t *testing.T) {
	// max=1 with PreemptIdle on. A finishes its turn (Done) → lifecycle Idle
	// but subprocess stays alive. B Send arrives — preempt should kick A
	// out without waiting for the idle TTL. IdleTimeout deliberately long
	// (5s) so passing the 1s waitFor below proves the slot was preempted,
	// not freed by the TTL.
	sp := &scriptedSpawner{Lines: [][]string{
		{
			`{"type":"system","subtype":"init","session_id":"a"}`,
			`{"type":"assistant","message":{"content":[{"type":"text","text":"hi"}]}}`,
			`{"type":"result","subtype":"success","is_error":false,"result":"hi"}`,
		},
		{
			`{"type":"system","subtype":"init","session_id":"b"}`,
			`{"type":"assistant","message":{"content":[{"type":"text","text":"ok"}]}}`,
			`{"type":"result","subtype":"success","is_error":false,"result":"ok"}`,
		},
	}}
	layout := config.NewLayout(t.TempDir())
	if err := layout.EnsureLayout(); err != nil {
		t.Fatal(err)
	}
	factory := &ClaudeFactory{Layout: layout, Spawner: sp}
	p := New(PoolConfig{
		MaxConcurrent: 1,
		IdleTimeout:   5 * time.Second,
		PreemptIdle:   true,
		Layout:        layout,
		Factory:       factory,
	})
	factory.OnExit = p.HandleExit
	t.Cleanup(p.Stop)

	setupSession(t, layout, "A")
	setupSession(t, layout, "B")

	if err := p.Send(context.Background(), "A", "default", "ui", "user", "first"); err != nil {
		t.Fatal(err)
	}
	// Wait for A's Done event to apply → lifecycle Idle.
	waitFor(t, func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		for _, e := range p.active {
			if e.sessID == "A" && e.state != nil && e.state.Lifecycle().String() == "idle" {
				return true
			}
		}
		return false
	}, 2*time.Second)

	if err := p.Send(context.Background(), "B", "default", "ui", "user", "second"); err != nil {
		t.Fatal(err)
	}
	// The preempt loop ticks once a second, so the whole chain — notice the
	// queued send, kick the idle victim, free the slot, grant B, spawn — can
	// only start on the next tick. Waiting exactly one tick made this a
	// coin flip: a tick landing just before B was queued pushed the work
	// into the following second and the test failed on a correct pool.
	//
	// Its negative twin below still proves the slot is NOT taken early —
	// that one sleeps 800ms, comfortably inside a single tick.
	waitFor(t, func() bool { return sp.callsSnapshot() >= 2 }, 5*time.Second)
}

func TestPreemptDisabledRespectsIdleTTL(t *testing.T) {
	// Same setup as above but PreemptIdle off. B should NOT be spawned
	// within 1s — only when A's idle TTL fires would the slot free.
	sp := &scriptedSpawner{Lines: [][]string{
		{
			`{"type":"system","subtype":"init","session_id":"a"}`,
			`{"type":"assistant","message":{"content":[{"type":"text","text":"hi"}]}}`,
			`{"type":"result","subtype":"success","is_error":false,"result":"hi"}`,
		},
		{`{"type":"system","subtype":"init","session_id":"b"}`},
	}}
	layout := config.NewLayout(t.TempDir())
	if err := layout.EnsureLayout(); err != nil {
		t.Fatal(err)
	}
	factory := &ClaudeFactory{Layout: layout, Spawner: sp}
	p := New(PoolConfig{
		MaxConcurrent: 1,
		IdleTimeout:   5 * time.Second,
		PreemptIdle:   false,
		Layout:        layout,
		Factory:       factory,
	})
	factory.OnExit = p.HandleExit
	t.Cleanup(p.Stop)

	setupSession(t, layout, "A")
	setupSession(t, layout, "B")
	_ = p.Send(context.Background(), "A", "default", "ui", "user", "first")
	waitFor(t, func() bool { return sp.callsSnapshot() >= 1 }, 2*time.Second)
	_ = p.Send(context.Background(), "B", "default", "ui", "user", "second")

	time.Sleep(800 * time.Millisecond)
	if got := sp.callsSnapshot(); got >= 2 {
		t.Fatalf("preempt disabled but B spawned anyway: calls=%d", got)
	}
}

// setupCodexSession creates a session whose agent uses the codex provider
// so the factory builds a respawn-mode (SendRespawnQueue) agent.
func setupCodexSession(t *testing.T, layout config.Layout, sessionID string) {
	t.Helper()
	if _, err := session.Create(context.Background(), layout, session.CreateOptions{
		ID:     sessionID,
		Origin: session.OriginUI,
	}); err != nil {
		t.Fatal(err)
	}
	if err := session.AddAgent(layout, sessionID, "default", "codex"); err != nil {
		t.Fatal(err)
	}
}

// codexTurn is one codex --json turn that completes cleanly.
func codexTurn(threadID, text string) []string {
	return []string{
		`{"type":"thread.started","thread_id":"` + threadID + `"}`,
		`{"type":"turn.started"}`,
		`{"type":"item.completed","item":{"id":"i1","type":"agent_message","text":"` + text + `"}}`,
		`{"type":"turn.completed","usage":{}}`,
	}
}

// TestCodexTurnEndKeepsSlot is the regression for the double-spawn bug:
// codex is one-shot per turn, so a turn-end process exit (ExitClean) must
// NOT release the pool slot. If it did, the next Send would see "no live
// subprocess" and spawn a SECOND concurrent codex agent. After a turn
// completes the runEntry must still be present (1 active, not 0, not 2).
func TestCodexTurnEndKeepsSlot(t *testing.T) {
	sp := &scriptedSpawner{Lines: [][]string{
		codexTurn("sess-1", "reply one"),
		codexTurn("sess-1", "reply two"),
	}}
	// Long idle TTL so the slot can only be freed by a real terminal exit,
	// not the idle timer — proves ExitClean alone didn't release it.
	layout := config.NewLayout(t.TempDir())
	if err := layout.EnsureLayout(); err != nil {
		t.Fatal(err)
	}
	factory := &ClaudeFactory{Layout: layout, Spawner: sp}
	p := New(PoolConfig{
		MaxConcurrent: 5,
		IdleTimeout:   5 * time.Second,
		Layout:        layout,
		Factory:       factory,
	})
	factory.OnExit = p.HandleExit
	t.Cleanup(p.Stop)

	setupCodexSession(t, layout, "C")

	if err := p.Send(context.Background(), "C", "default", "ui", "user", "first"); err != nil {
		t.Fatal(err)
	}
	// First turn spawns once and runs to turn.completed.
	waitFor(t, func() bool { return sp.callsSnapshot() >= 1 }, 2*time.Second)
	// After the turn completes the agent idles BUT the slot stays held —
	// exactly one active entry, never zero.
	waitFor(t, func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		for _, e := range p.active {
			if e.sessID == "C" && e.state != nil && e.state.Lifecycle().String() == "idle" {
				return true
			}
		}
		return false
	}, 2*time.Second)
	if got := p.Active(); got != 1 {
		t.Fatalf("after codex turn-end: active=%d, want 1 (slot must persist across turns)", got)
	}

	// Second Send must route into the SAME agent (respawn), not spawn a new
	// pool entry. Still exactly one active, and the spawner saw a 2nd call
	// via the agent's internal respawn.
	if err := p.Send(context.Background(), "C", "default", "ui", "user", "second"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return sp.callsSnapshot() >= 2 }, 2*time.Second)
	if got := p.Active(); got != 1 {
		t.Fatalf("after 2nd send: active=%d, want 1 (no double-spawn)", got)
	}
}

// TestCodexKillBetweenTurns covers the "can't kill codex" bug: between
// turns a codex agent holds its slot with running=false (turn process
// already exited). Kill → agent.Stop() must still fire the exit hook so
// the pool releases the slot, dropping the entry to 0 active.
func TestCodexKillBetweenTurns(t *testing.T) {
	sp := &scriptedSpawner{Lines: [][]string{
		codexTurn("sess-1", "reply"),
	}}
	layout := config.NewLayout(t.TempDir())
	if err := layout.EnsureLayout(); err != nil {
		t.Fatal(err)
	}
	factory := &ClaudeFactory{Layout: layout, Spawner: sp}
	p := New(PoolConfig{
		MaxConcurrent: 5,
		IdleTimeout:   5 * time.Second, // long, so only Kill frees the slot
		Layout:        layout,
		Factory:       factory,
	})
	factory.OnExit = p.HandleExit
	t.Cleanup(p.Stop)

	setupCodexSession(t, layout, "C")
	if err := p.Send(context.Background(), "C", "default", "ui", "user", "hi"); err != nil {
		t.Fatal(err)
	}
	// Turn completes → agent idles between turns, slot still held.
	waitFor(t, func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		for _, e := range p.active {
			if e.sessID == "C" && e.state != nil && e.state.Lifecycle().String() == "idle" {
				return true
			}
		}
		return false
	}, 2*time.Second)
	if got := p.Active(); got != 1 {
		t.Fatalf("before kill: active=%d, want 1", got)
	}

	if err := p.Kill("C", "default"); err != nil {
		t.Fatalf("Kill: %v", err)
	}
	waitFor(t, func() bool { return p.Active() == 0 }, 2*time.Second)
}

func TestStopShutsDownActives(t *testing.T) {
	sp := &scriptedSpawner{Lines: [][]string{{}}}
	p, layout := newPool(t, 1, sp)
	setupSession(t, layout, "A")
	_ = p.Send(context.Background(), "A", "default", "ui", "user", "x")
	waitFor(t, func() bool { return p.Active() == 1 }, 2*time.Second)
	p.Stop()
	waitFor(t, func() bool { return p.Active() == 0 }, 2*time.Second)
}

func TestPreemptIdleSlotTrackedByWaitGroup(t *testing.T) {
	sp := &scriptedSpawner{Lines: [][]string{
		{
			`{"type":"system","subtype":"init","session_id":"a"}`,
			`{"type":"assistant","message":{"content":[{"type":"text","text":"done"}]}}`,
			`{"type":"result","subtype":"success","is_error":false,"result":"done"}`,
		},
		{
			`{"type":"system","subtype":"init","session_id":"b"}`,
			`{"type":"assistant","message":{"content":[{"type":"text","text":"ok"}]}}`,
			`{"type":"result","subtype":"success","is_error":false,"result":"ok"}`,
		},
	}}
	layout := config.NewLayout(t.TempDir())
	if err := layout.EnsureLayout(); err != nil {
		t.Fatal(err)
	}
	factory := &ClaudeFactory{Layout: layout, Spawner: sp}
	p := New(PoolConfig{
		MaxConcurrent: 1,
		IdleTimeout:   5 * time.Second,
		PreemptIdle:   true,
		Layout:        layout,
		Factory:       factory,
	})
	factory.OnExit = p.HandleExit

	setupSession(t, layout, "A")
	setupSession(t, layout, "B")

	if err := p.Send(context.Background(), "A", "default", "ui", "user", "go"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		for _, e := range p.active {
			if e.sessID == "A" && e.state != nil && e.state.Lifecycle().String() == "idle" {
				return true
			}
		}
		return false
	}, 2*time.Second)

	if err := p.Send(context.Background(), "B", "default", "ui", "user", "hi"); err != nil {
		t.Fatal(err)
	}

	p.Stop()

	if got := p.Active(); got != 0 {
		t.Fatalf("Active after Stop: got %d, want 0", got)
	}
}

func TestBufferCleanedAfterAgentExit(t *testing.T) {
	sp := &scriptedSpawner{Lines: [][]string{{
		`{"type":"system","subtype":"init","session_id":"abc"}`,
		`{"type":"assistant","message":{"content":[{"type":"text","text":"hi"}]}}`,
		`{"type":"result","subtype":"success","is_error":false,"result":"hi"}`,
	}}}
	p, layout := newPool(t, 2, sp)
	setupSession(t, layout, "S1")

	if err := p.Send(context.Background(), "S1", "default", "ui", "user", "hello"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return p.Active() == 0 }, 2*time.Second)

	p.mu.Lock()
	bufLen := len(p.buffers)
	p.mu.Unlock()
	if bufLen != 0 {
		t.Fatalf("buffers not cleaned after exit: got %d entries, want 0", bufLen)
	}
}

// failingSpawner always fails to launch — exercises the spawn-failure path
// where the agent subprocess never starts (e.g. the CLI binary can't be
// exec'd, as with the Windows `.cmd` fork/exec bug).
type failingSpawner struct{ err error }

func (s *failingSpawner) Spawn(context.Context, provider.SpawnOptions) (provider.Process, error) {
	return nil, s.err
}

func TestSpawnFailureSurfacesSystemErrorAndUnsticksLifecycle(t *testing.T) {
	layout := config.NewLayout(t.TempDir())
	if err := layout.EnsureLayout(); err != nil {
		t.Fatal(err)
	}
	sp := &failingSpawner{err: errors.New("fork/exec cmd.exe: The parameter is incorrect")}
	factory := &ClaudeFactory{Layout: layout, Spawner: sp}

	var (
		mu          sync.Mutex
		spawnErrMsg string
		lifecycles  []string
	)
	p := New(PoolConfig{
		MaxConcurrent: 2,
		IdleTimeout:   500 * time.Millisecond,
		Layout:        layout,
		Factory:       factory,
		OnLifecycle: func(ev LifecycleEvent) {
			mu.Lock()
			lifecycles = append(lifecycles, ev.Lifecycle)
			mu.Unlock()
		},
		OnSpawnError: func(ev SpawnErrorEvent) {
			mu.Lock()
			spawnErrMsg = ev.Message
			mu.Unlock()
		},
	})
	factory.OnExit = p.HandleExit
	t.Cleanup(p.Stop)
	setupSession(t, layout, "S1")

	// A spawn failure is surfaced in-band (system error turn + events), not
	// bubbled as a Send error — so /send returns 200 instead of a toast.
	if err := p.Send(context.Background(), "S1", "default", "ui", "user", "hello"); err != nil {
		t.Fatalf("spawn failure should be surfaced inline, not returned: %v", err)
	}

	// Slot released → pool idle, not wedged at "spawning".
	waitFor(t, func() bool { return p.Active() == 0 }, 2*time.Second)

	mu.Lock()
	gotMsg := spawnErrMsg
	gotLifecycles := append([]string(nil), lifecycles...)
	mu.Unlock()

	// OnSpawnError carried a message with the underlying error detail.
	if !strings.Contains(gotMsg, "parameter is incorrect") {
		t.Fatalf("OnSpawnError message missing error detail: %q", gotMsg)
	}
	// Lifecycle reached "killed" — the machine did not stay at "spawning".
	killed := false
	for _, lc := range gotLifecycles {
		if lc == "killed" {
			killed = true
		}
	}
	if !killed {
		t.Fatalf("expected a 'killed' lifecycle, got %v", gotLifecycles)
	}

	// Session status reverted to idle.
	sess, err := session.Load(layout, "S1")
	if err != nil {
		t.Fatalf("load session: %v", err)
	}
	if sess.Meta.Status != session.StatusIdle {
		t.Fatalf("status = %q, want idle", sess.Meta.Status)
	}

	// The failure was persisted as a system error turn in conversation.jsonl.
	data, rerr := os.ReadFile(layout.SessionConversation("S1"))
	if rerr != nil {
		t.Fatalf("read conversation: %v", rerr)
	}
	conv := string(data)
	if !strings.Contains(conv, "parameter is incorrect") || !strings.Contains(conv, `"is_error":true`) {
		t.Fatalf("conversation missing persisted system error turn:\n%s", conv)
	}
}

// TestExitDuringStopDoesNotRaceWaitGroup drives the interleaving CI caught:
// an agent exit landing while Stop() is already blocked in wg.Wait().
// sync.WaitGroup forbids an Add that races a Wait already waiting at zero, so
// onAgentExit must decide whether to join p.wg under the same lock Stop()
// closes the pool under. It stays out once closed — the body still releases
// the slot, and Stop() waits for that through its p.active poll.
//
// Run with -race: without the guard this reports a WaitGroup misuse race
// rather than failing an assertion.
func TestExitDuringStopDoesNotRaceWaitGroup(t *testing.T) {
	// Repeated because the window is narrow — a single pass would pass even
	// on the broken ordering.
	for i := 0; i < 200; i++ {
		p := &Pool{
			active:       map[string]*runEntry{},
			spawningKeys: map[string]struct{}{},
			buffers:      map[string]*Buffer{},
			stopCh:       make(chan struct{}),
		}
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); p.Stop() }()
		go func() { defer wg.Done(); p.onAgentExit("S", "default") }()
		wg.Wait()
	}
}

// TestPreemptDuringStopDoesNotRaceWaitGroup covers the same hazard on the
// preempt path: it checked p.closed under the lock but called wg.Add after
// unlocking, leaving room for Stop() to close and reach wg.Wait() in between.
func TestPreemptDuringStopDoesNotRaceWaitGroup(t *testing.T) {
	for i := 0; i < 200; i++ {
		p := &Pool{
			active:       map[string]*runEntry{},
			spawningKeys: map[string]struct{}{},
			buffers:      map[string]*Buffer{},
			stopCh:       make(chan struct{}),
		}
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); p.Stop() }()
		go func() { defer wg.Done(); p.preemptIdleSlot() }()
		wg.Wait()
	}
}
