package upgrade

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// drainforce.go carries a Force click from the process serving the page to a
// PREVIOUS generation that is still draining.
//
// Force only set a flag in the process that received the click. When the
// thing blocking the swap is an older generation that has not exited yet, that
// flag never reached it: the click logged "parent hasn't exited" and the page
// kept waiting on the old process, which answers no requests and so could not
// be told directly. The old process already polls the drain directory to
// publish its state; it now also reads this file, addressed to its pid, and
// stops waiting the same way a click in its own process would have.
const drainForceFile = "drain-force"

func drainForcePath(dir string) string { return filepath.Join(dir, drainForceFile) }

// RequestDrainForce asks the draining process pid to stop waiting for its
// remaining work.
func RequestDrainForce(dir string, pid int) error {
	if dir == "" || pid <= 0 {
		return os.ErrInvalid
	}
	return os.WriteFile(drainForcePath(dir), []byte(strconv.Itoa(pid)), 0o644)
}

// DrainForceRequested reports whether a force request is addressed to pid.
// A request for another pid (a generation that already left) is ignored.
func DrainForceRequested(dir string, pid int) bool {
	if dir == "" || pid <= 0 {
		return false
	}
	b, err := os.ReadFile(drainForcePath(dir))
	if err != nil {
		return false
	}
	got, err := strconv.Atoi(strings.TrimSpace(string(b)))
	return err == nil && got == pid
}

// ClearDrainForce removes the request, so it cannot outlive the drain it was
// meant for.
func ClearDrainForce(dir string) {
	if dir == "" {
		return
	}
	//nolint:errcheck
	_ = os.Remove(drainForcePath(dir))
}
