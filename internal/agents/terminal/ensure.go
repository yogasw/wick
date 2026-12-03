package terminal

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/yogasw/wick/internal/agents/provider/managedbin"
	"github.com/yogasw/wick/pkg/safeexec"
)

// ensure.go gives every web terminal in wick ONE gotty: the managed
// binary under the data dir (provider Terminal section → Binary panel is
// where it is updated). When it is missing it is downloaded on first use
// through the same verified managedbin flow, instead of failing with
// "gotty not found on PATH". A gotty on PATH is only the last resort for
// hosts that cannot reach GitHub.

// gottyBins is the managedbin surface EnsureGotty uses (a var for tests).
type gottyBins interface {
	CurrentPath(typ string) (path, version string, ok bool)
	StartInstall(typ, tag string, activate bool) (*managedbin.JobInfo, error)
	Status(typ string) (managedbin.Status, error)
}

var (
	ensureBins   gottyBins = managedbin.Default
	ensurePoll             = 300 * time.Millisecond
	lookPathBin            = safeexec.ResolveBin
	errNoGotty             = errors.New("gotty is not installed")
	errGottyWait           = errors.New("gotty download still running, try again in a moment")
)

// GottyPath is the managed gotty when one is current.
func GottyPath() (string, bool) {
	p, _, ok := ensureBins.CurrentPath(GottyType)
	return p, ok
}

// EnsureGotty returns the gotty to run, downloading the managed one first
// when none is installed yet. It waits for the download until ctx ends.
func EnsureGotty(ctx context.Context) (string, error) {
	if p, ok := GottyPath(); ok {
		return p, nil
	}
	log.Info().Msg("terminal: gotty missing, downloading the managed binary")
	job, err := ensureBins.StartInstall(GottyType, "", true)
	if err != nil && !errors.Is(err, managedbin.ErrJobRunning) {
		return fallbackGotty(fmt.Errorf("download gotty: %w", err))
	}
	jobID := ""
	if job != nil {
		jobID = job.ID
	}
	t := time.NewTicker(ensurePoll)
	defer t.Stop()
	for {
		if p, ok := GottyPath(); ok {
			return p, nil
		}
		if st, serr := ensureBins.Status(GottyType); serr == nil {
			j := st.Job
			if j != nil && (jobID == "" || j.ID == jobID) && j.Phase == managedbin.PhaseError {
				return fallbackGotty(fmt.Errorf("download gotty: %s", j.Error))
			}
		}
		select {
		case <-ctx.Done():
			return "", errGottyWait
		case <-t.C:
		}
	}
}

// fallbackGotty uses a gotty on PATH when the managed download failed.
func fallbackGotty(cause error) (string, error) {
	if p, err := lookPathBin("gotty"); err == nil {
		log.Warn().Err(cause).Str("bin", p).Msg("terminal: managed gotty unavailable, using gotty from PATH")
		return p, nil
	}
	return "", fmt.Errorf("%w: %v", errNoGotty, cause)
}
