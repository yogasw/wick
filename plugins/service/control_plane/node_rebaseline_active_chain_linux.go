//go:build linux && !android

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/sqlitepages"
)

// errActiveBaselineBehind: the chain running is the activated rebaseline
// target (its own <state>/rebaseline-<op>/physical-chain journal, rooted at
// the activation receipt), and the live database has moved further from
// that activated baseline image than one signed changed-page budget allows.
// This is not a layout problem and not the prior root: the prior chain is
// retained untouched and never read after activation. A managed rebaseline
// cannot start from here (rebaseline_active_present), so the cause is named
// instead of being reported as "Review baseline layout".
var errActiveBaselineBehind = errors.New("rebaseline_active_base_behind")

const physicalStatusActiveBehind = "Activated baseline behind"

// classifyActivePhysicalError only relabels a verified changed-page budget
// failure raised by the activated target chain. It never turns an error into
// success and never changes which chain or receipts are used.
func classifyActivePhysicalError(cfg loadedPhysical, parentState string, err error) error {
	if err == nil || !errors.Is(err, sqlitepages.ErrDeltaBudget) || cfg.state == "" || cfg.state == parentState {
		return err
	}
	op := strings.TrimPrefix(filepath.Base(cfg.state), "rebaseline-")
	root := cfg.policy.Remote.Chain.RootReceiptSHA256
	return fmt.Errorf("%w: activated baseline root %s (operation %s, journal %s) is behind the live database by more than the %d-byte changed-page budget; no full upload, a new signed physical baseline is required: %w",
		errActiveBaselineBehind, short12(root), short12(op), cfg.policy.JournalDir, cfg.policy.MaxChangedBytes, err)
}

func short12(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

// activeRebaselineChainDir names the journal the activated target uses,
// read from the retained selector for diagnostics only (status output).
// Authorization always goes through loadPhysicalProvision, which verifies
// the signed activation, approval and target provisioning.
func activeRebaselineChainDir(state string) (string, string, error) {
	raw, e := nodeRead(filepath.Join(state, rebaselineActiveFile), rebaselineActiveLimit)
	if e != nil {
		return "", "", e
	}
	defer clear(raw)
	var sel nodeclient.RebaselineSourceActivation
	var receipt struct {
		Body struct {
			OperationID string `json:"operationId"`
		} `json:"body"`
	}
	if json.Unmarshal(raw, &sel) != nil || json.Unmarshal(sel.Activation, &receipt) != nil {
		return "", "", fmt.Errorf("rebaseline_active_unreadable: %w", errRebaselineSource)
	}
	op := receipt.Body.OperationID
	if !recoveryFingerprint.MatchString(op) {
		return "", "", fmt.Errorf("rebaseline_active_operation_invalid: %w", errRebaselineSource)
	}
	dir := filepath.Join(state, "rebaseline-"+op, "physical-chain")
	if _, e = os.Lstat(filepath.Dir(dir)); e != nil {
		return dir, op, fmt.Errorf("rebaseline_active_child_missing: %w", errRebaselineSource)
	}
	return dir, op, nil
}
