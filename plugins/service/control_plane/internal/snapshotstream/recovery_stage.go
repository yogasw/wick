package snapshotstream

import "errors"

// Recovery stages are fixed nonsecret labels shared by the physical recovery
// layers. They describe the failed check, never the underlying data or error.
var recoveryStages = map[string]bool{
	"local-policy": true, "scratch": true, "chain-initialize": true,
	"retained-envelope": true, "recovery-key": true, "delta-key": true,
	"source-lease": true, "bootstrap-scope": true, "authorization": true,
	"historical-receipt": true, "snapshot-envelope": true, "snapshot-codec": true,
	"retained-spool": true, "spool-decode": true, "spool-integrity": true,
	"detached-schema": true, "page-index": true, "journal-initialize": true,
	"chain-check": true, "provider-recovery": true, "recovery-marker": true,
}

type recoveryStageError struct {
	stage string
	cause error
}

func (e *recoveryStageError) Error() string { return "physical recovery paused: " + e.stage }
func (e *recoveryStageError) Unwrap() error { return e.cause }

// AtRecoveryStage annotates an existing failure without changing its error
// identity or exposing its message. An inner recognized stage takes priority.
func AtRecoveryStage(stage string, err error) error {
	if err == nil {
		return nil
	}
	if inner := RecoveryStage(err); inner != "" {
		stage = inner
	}
	if !recoveryStages[stage] {
		stage = "unknown"
	}
	return &recoveryStageError{stage: stage, cause: err}
}

// RecoveryStage returns only an allowlisted stage; callers must not display
// the raw underlying error. Unknown errors have no recognized stage.
func RecoveryStage(err error) string {
	var e *recoveryStageError
	if errors.As(err, &e) && e != nil && recoveryStages[e.stage] {
		return e.stage
	}
	return ""
}
