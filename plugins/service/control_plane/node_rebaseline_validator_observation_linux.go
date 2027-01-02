//go:build linux && !android

package main

import (
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
)

const rebaselineValidatorObservationFile = "rebaseline-validator-observation.json"

// rebaselineValidatorObservation is diagnostic only: the validator records
// every tick it runs for an active assignment, so a stop between the permit
// poll and the report (permit rejected, scratch refused, device lock busy,
// refused read) is visible in rebaseline-status instead of being dropped.
// It is never read back by the validator and authorizes nothing.
type rebaselineValidatorObservation struct {
	CheckedAt     int64  `json:"checkedAt"`
	OperationID   string `json:"operationId"`
	Status        string `json:"status"`
	Reason        string `json:"reason,omitempty"`
	NextAttemptAt int64  `json:"nextAttemptAt,omitempty"`
}

// Validator retry cadence while an assignment is active. A running download
// continues right away; any other stop retries in one minute (Gate
// Retry-After wins), never the 15-minute idle discovery cadence.
const (
	rebaselineValidatorProgressDelay = 5 * time.Second
	rebaselineValidatorRetryDelay    = time.Minute
)

func rebaselineValidatorDelay(status string, err error) time.Duration {
	var limited *nodeclient.GateRateLimit
	if errors.As(err, &limited) && limited.RetryAfter > rebaselineValidatorRetryDelay {
		return limited.RetryAfter
	}
	if err == nil && strings.HasPrefix(status, "Detached validation download ·") {
		return rebaselineValidatorProgressDelay
	}
	return rebaselineValidatorRetryDelay
}

// rebaselineValidatorReason is the named reason recorded for a tick. A nil
// error with a waiting status keeps a fixed code so the record is never blank.
func rebaselineValidatorReason(status string, err error) string {
	if err != nil {
		r := err.Error()
		if len(r) > 600 {
			r = r[:600]
		}
		return r
	}
	if status == "Waiting for exact staged validation permit" {
		return "rebaseline_validator_no_permit: Gate returned no permit for the assigned operation"
	}
	return ""
}

func recordRebaselineValidator(state, operation, status string, err error, next time.Time) {
	obs := rebaselineValidatorObservation{CheckedAt: time.Now().Unix(), OperationID: operation, Status: status,
		Reason: rebaselineValidatorReason(status, err), NextAttemptAt: next.Unix()}
	fmt.Fprintf(os.Stderr, "control_plane rebaseline validator: operation %s status %q reason %q next %s\n",
		operation, status, obs.Reason, next.UTC().Format(time.RFC3339))
	if state == "" {
		return
	}
	raw, e := json.Marshal(obs)
	if e != nil {
		return
	}
	dir, e := openNodeStateDirectory(state)
	if e != nil {
		fmt.Fprintf(os.Stderr, "control_plane rebaseline validator observation not recorded: %v\n", e)
		return
	}
	defer dir.Close()
	if e = replacePhysicalMetadata(dir, rebaselineValidatorObservationFile, raw); e != nil {
		fmt.Fprintf(os.Stderr, "control_plane rebaseline validator observation not recorded: %v\n", e)
	}
}

func readRebaselineValidatorObservation(state string) (rebaselineValidatorObservation, error) {
	var obs rebaselineValidatorObservation
	raw, e := nodeRead(filepath.Join(state, rebaselineValidatorObservationFile), 8192)
	if e != nil {
		return obs, e
	}
	if json.Unmarshal(raw, &obs) != nil || obs.CheckedAt == 0 {
		return obs, errors.New("rebaseline_validator_observation_invalid: not a validator observation record")
	}
	return obs, nil
}

// rebaselinePermitMismatch names the first local pin a polled permit fails,
// so "permit rejected" says which side differs. It grants nothing: the
// caller still runs the full VerifyRebaselineValidationPermit.
func rebaselinePermitMismatch(p nodeclient.SignedRebaselineValidationPermit, pin *ecdsa.PublicKey, t r2JoinTrust, proof string, now time.Time) string {
	b := p.Body
	switch {
	case pin == nil:
		return "permit_signer_pin_missing"
	case b.Workspace != t.Workspace:
		return fmt.Sprintf("permit_workspace_mismatch: permit %s, trust %s", b.Workspace, t.Workspace)
	case b.GraphID != t.Graph:
		return fmt.Sprintf("permit_graph_mismatch: permit %s, trust %s", b.GraphID, t.Graph)
	case b.Validator.NodeID != t.Node:
		return fmt.Sprintf("permit_validator_node_mismatch: permit %s, trust %s", b.Validator.NodeID, t.Node)
	case b.Validator.ProofFingerprint != proof:
		return fmt.Sprintf("permit_proof_fingerprint_mismatch: permit %s, device %s", b.Validator.ProofFingerprint, proof)
	case b.Validator.RecoveryFingerprint != t.RecoveryFingerprint:
		return fmt.Sprintf("permit_recovery_fingerprint_mismatch: permit %s, validation trust %s", b.Validator.RecoveryFingerprint, t.RecoveryFingerprint)
	case !nodeclient.ValidatorModeMatches(b.Validator.Mode, b.SourceNode, t.Node):
		return fmt.Sprintf("permit_validator_mode_mismatch: mode %q source %s validator %s", b.Validator.Mode, b.SourceNode, t.Node)
	case b.ExpiresAt <= now.Unix():
		return "permit_expired"
	}
	return "permit_signature_or_shape_invalid: check that the validation trust join.der pins the rebaseline validation signer"
}
