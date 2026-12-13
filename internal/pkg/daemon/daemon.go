// Package daemon implements background-process lifecycle for wick:
// Start/Stop/Restart/Status with a PID file. Targets headless
// environments where the system tray is not usable (Termux, SSH
// sessions, Linux servers).
//
// The daemon re-execs the same binary with the existing `all`
// subcommand (server + worker in one process), detached from the
// caller's terminal so the parent shell can exit without killing it.
// Output goes to a log file alongside the PID file so users can tail
// it after start.
package daemon

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/yogasw/wick/internal/userconfig"
	"github.com/yogasw/wick/pkg/safeexec"
)

// Paths bundles the per-app filesystem locations used by the daemon.
type Paths struct {
	Dir     string // ~/.<appname>/
	PIDFile string // run.pid
	LogFile string // logs/daemon-YYYY-MM-DD.log (dated; see ResolvePaths)
	ExePath string // resolved path to the currently running binary
}

// daemonLogDate is the layout for the dated daemon log filename. Kept in
// sync with internal/pkg/logfiles so the daemon log sits beside the
// app/server/worker/mcp dated files under logs/ and is swept by the same
// retention prune.
const daemonLogDate = "2006-01-02"

// ResolvePaths returns the canonical daemon paths for an app. The
// directory is created if missing.
//
// The daemon log is dated (logs/daemon-YYYY-MM-DD.log), resolved to the
// current day at call time. Since ResolvePaths runs on every start /
// restart / systemd-install, each run lands in that day's file instead
// of one ever-growing daemon.log — giving the per-day split the operator
// expects and letting the shared logfiles prune reap old ones. This is a
// pre-Setup safety net for panics that fire before logfiles.Setup takes
// over stdout/stderr inside the `all` process; steady-state logs still
// live in the component-specific dated files.
func ResolvePaths(appName string) (Paths, error) {
	dir, err := userconfig.Dir(appName)
	if err != nil {
		return Paths{}, fmt.Errorf("resolve user dir: %w", err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return Paths{}, fmt.Errorf("mkdir %s: %w", dir, err)
	}
	logsDir := filepath.Join(dir, "logs")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		return Paths{}, fmt.Errorf("mkdir %s: %w", logsDir, err)
	}
	exe, err := os.Executable()
	if err != nil {
		return Paths{}, fmt.Errorf("resolve executable: %w", err)
	}
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	logName := "daemon-" + time.Now().Format(daemonLogDate) + ".log"
	return Paths{
		Dir:     dir,
		PIDFile: filepath.Join(dir, "run.pid"),
		LogFile: filepath.Join(logsDir, logName),
		ExePath: exe,
	}, nil
}

// Status reflects the running state of the daemon.
type Status struct {
	Running bool
	PID     int
	Started time.Time // mtime of PID file as a best-effort start time
	LogFile string
	PIDFile string
}

// Check inspects the PID file and returns the current daemon state.
// Stale PID files (process no longer alive) are reported as not
// running; callers may then proceed with Start without manually
// cleaning up.
func Check(p Paths) (Status, error) {
	s := Status{PIDFile: p.PIDFile, LogFile: p.LogFile}
	pid, mtime, err := servingPID(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return s, nil
		}
		return s, err
	}
	s.PID = pid
	s.Started = mtime
	// Two-step check: (1) process exists, (2) process is ours.
	// queryProcess reads exe+name+uid; Verified() matches against our
	// binary path. If nothing is readable (e.g. Termux, process owned
	// by another user) Verified returns false → treat as not running.
	if processAlive(pid) && matchesDaemonBinary(p, pid) {
		s.Running = true
	}
	return s, nil
}

// Start spawns the binary with the supplied subcommand detached
// from the caller's terminal, redirecting stdout+stderr to the
// daemon log file. Returns ErrAlreadyRunning if a live daemon is
// already recorded in the PID file.
//
// args is the full argv tail passed to the spawned binary — callers
// choose between "all" (headless server + worker, default daemon
// mode) and "tray" (interactive tray icon on GUI hosts).
func Start(p Paths, args []string) (int, error) {
	st, err := Check(p)
	if err != nil {
		return 0, err
	}
	if st.Running {
		return st.PID, ErrAlreadyRunning
	}
	// Stale PID file — remove before claiming a new slot. Preserve the PID
	// in the daemon log so a later manual recovery can confirm this process
	// was already gone before the new start.
	stalePID := st.PID
	if stalePID != 0 {
		_ = os.Remove(p.PIDFile)
	}
	logF, err := os.OpenFile(p.LogFile, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return 0, fmt.Errorf("open log %s: %w", p.LogFile, err)
	}
	if stalePID != 0 {
		_, _ = fmt.Fprintf(logF, "%s daemon start: removed stale pid=%d\n", time.Now().Format(time.RFC3339), stalePID)
	}
	cmd := safeexec.Command(p.ExePath, args...)
	// Keep the upgrade mode explicit across the detached exec. Some Android
	// launchers sanitize the parent's environment; without this, the child
	// silently falls back to graceful-upgrade off even though the parent was
	// started with the default enabled. Preserve an explicit operator override.
	if strings.TrimSpace(os.Getenv("WICK_GRACEFUL_UPGRADE")) == "" {
		cmd.Env = append(os.Environ(), "WICK_GRACEFUL_UPGRADE=1")
	}
	cmd.Stdout = logF
	cmd.Stderr = logF
	cmd.Stdin = nil
	cmd.SysProcAttr = detachAttr()
	// Set a stable working directory so the daemon doesn't crash if
	// the caller's cwd is later removed.
	if home, err := os.UserHomeDir(); err == nil {
		cmd.Dir = home
	}
	if err := cmd.Start(); err != nil {
		_ = logF.Close()
		return 0, fmt.Errorf("spawn daemon: %w", err)
	}
	pid := cmd.Process.Pid
	_, _ = fmt.Fprintf(logF, "%s daemon child started pid=%d\n", time.Now().Format(time.RFC3339), pid)
	// Release parent ref so the child outlives this process cleanly.
	_ = cmd.Process.Release()
	_ = logF.Close()
	// Do not clobber a PID already registered by a ready successor.
	if current, _, err := servingPID(p); err == nil && current != pid && processAlive(current) && matchesDaemonBinary(p, current) {
		return current, nil
	}
	if err := writePID(p.PIDFile, pid); err != nil {
		return pid, fmt.Errorf("write pid: %w", err)
	}
	return pid, nil
}

// Stop sends SIGTERM (or the OS equivalent) to the running daemon
// and waits up to timeout for it to exit. Falls back to a force
// kill if the process is still alive at the deadline. ErrNotRunning
// is returned if no live daemon was recorded.
func Stop(p Paths, timeout time.Duration) error {
	st, err := Check(p)
	if err != nil {
		return err
	}
	if !st.Running {
		// Clean up any stale PID file silently.
		_ = os.Remove(p.PIDFile)
		return ErrNotRunning
	}
	if err := signalProcess(st.PID, syscall.SIGTERM); err != nil {
		return fmt.Errorf("send SIGTERM to %d: %w", st.PID, err)
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if !processAlive(st.PID) {
			_ = os.Remove(p.PIDFile)
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	// Hard kill as last resort.
	_ = signalProcess(st.PID, syscall.SIGKILL)
	_ = os.Remove(p.PIDFile)
	return nil
}

// Restart stops the running daemon (if any) then starts a fresh
// instance with the supplied argv tail.
// ReloadPID sends the reload signal to an explicit pid. Used when the service
// manager knows the process but wick has no PID file of its own (a systemd
// unit installed by hand).
func ReloadPID(pid int) error {
	if pid <= 0 {
		return ErrNotRunning
	}
	if !processAlive(pid) {
		return ErrNotRunning
	}
	return reloadSignal(pid)
}

// Reload asks the running daemon to upgrade in place: it starts a successor
// from the binary currently on disk, hands it the listening socket, and only
// then drains and exits. No connection is refused and no in-flight agent turn
// is killed — unlike Restart, which stops first and starts second.
//
// Requires the daemon to have graceful upgrade enabled
// (WICK_GRACEFUL_UPGRADE=1); without it the signal is logged and ignored, and
// the caller should fall back to Restart.
func Reload(p Paths) error {
	pid, _, err := servingPID(p)
	if err != nil {
		return err
	}
	if !processAlive(pid) || !matchesDaemonBinary(p, pid) {
		return ErrNotRunning
	}
	return reloadSignal(pid)
}

func Restart(p Paths, timeout time.Duration, args []string) (int, error) {
	if err := Stop(p, timeout); err != nil && !errors.Is(err, ErrNotRunning) {
		return 0, err
	}
	return Start(p, args)
}

// TailLog copies the last n bytes of the daemon log to w. Convenience
// for `status` output. Returns nil if the log doesn't exist yet.
//
// The log is dated, so a daemon started on a previous day writes to a
// file whose name today's ResolvePaths would not reproduce. Tail the
// NEWEST daemon-*.log in the logs dir (falling back to p.LogFile) so
// `status` shows the running daemon's actual output, not an empty
// today-file.
func TailLog(p Paths, n int64, w io.Writer) error {
	path := latestDaemonLog(filepath.Dir(p.LogFile))
	if path == "" {
		path = p.LogFile
	}
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if info.Size() > n {
		if _, err := f.Seek(info.Size()-n, io.SeekStart); err != nil {
			return err
		}
	}
	_, err = io.Copy(w, f)
	return err
}

// latestDaemonLog returns the path to the newest daemon-YYYY-MM-DD.log
// in logsDir (by filename, which sorts chronologically), or "" if none
// exist. Used by TailLog so `status` finds a daemon started on an
// earlier day.
func latestDaemonLog(logsDir string) string {
	entries, err := os.ReadDir(logsDir)
	if err != nil {
		return ""
	}
	best := ""
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasPrefix(name, "daemon-") || !strings.HasSuffix(name, ".log") {
			continue
		}
		if name > best {
			best = name
		}
	}
	if best == "" {
		return ""
	}
	return filepath.Join(logsDir, best)
}

// ErrAlreadyRunning signals Start was called while a live daemon
// was already recorded in the PID file.
var ErrAlreadyRunning = errors.New("daemon already running")

// ErrNotRunning signals Stop was called with no live daemon recorded.
var ErrNotRunning = errors.New("daemon not running")

// ReadPID returns the PID recorded in p.PIDFile plus the file mtime
// (best-effort start time). Exported for the systemd jalur in `status`,
// where Check() can't be used — the systemd-spawned process self-writes
// run.pid but no `start` parent verified it. os.ErrNotExist is returned
// verbatim when the file is absent.
func ReadPID(p Paths) (int, time.Time, error) {
	return servingPID(p)
}

// servingPID prefers the tableflip PID written after the server becomes ready.
// run.pid is written during bootstrap and may refer to a rejected successor
// or an obsolete launch. Never adopt the fallback unless the executable
// matches this app; a recycled PID must not become a signal target.
func servingPID(p Paths) (int, time.Time, error) {
	pid, at, err := readPID(p.PIDFile)
	if p.Dir != "" {
		readyPID, readyAt, readyErr := readPID(filepath.Join(p.Dir, "agents", "wick.pid"))
		if readyErr == nil && processAlive(readyPID) && matchesDaemonBinary(p, readyPID) {
			return readyPID, readyAt, nil
		}
	}
	return pid, at, err
}

// matchesDaemonBinary also handles an installed CLI and a running binary
// at different paths (for example an external supervisor's persistent dir).
// Compare embedded app identity without executing an unknown binary.
func matchesDaemonBinary(p Paths, pid int) bool {
	if p.ExePath == "" || pid <= 0 {
		return false
	}
	proc := queryProcess(pid)
	if proc.Verified(p.ExePath) {
		return true
	}
	if proc.Exe == "" {
		return false
	}
	expected, err := InspectBinary(p.ExePath)
	if err != nil || !expected.IsWick() || expected.AppName == "" {
		return false
	}
	actual, err := InspectBinary(proc.Exe)
	return err == nil && actual.IsWick() &&
		actual.AppName == expected.AppName && actual.MainModule == expected.MainModule
}

// readPID parses the PID file and returns the stored pid + mtime.
// Whitespace + trailing newline are tolerated.
func readPID(path string) (int, time.Time, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, time.Time{}, err
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		return 0, time.Time{}, fmt.Errorf("parse pid: %w", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		return pid, time.Time{}, err
	}
	return pid, info.ModTime(), nil
}

// writePID writes the daemon's pid to the file atomically (write to
// tmp + rename) so a crash mid-write can't leave a partial number.
func writePID(path string, pid int) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".run-pid-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(0o644); err != nil {
		_ = f.Close()
		return err
	}
	_, err = f.WriteString(strconv.Itoa(pid) + "\n")
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(tmp, path)
}
