//go:build !linux || android

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
)

func (c *pairingController) inspect(context.Context) pairingStatus {
	return pairingStatus{Detail: "Native device pairing is currently available only on Linux (not Android)."}
}
func (c *pairingController) prepare(context.Context, pairingStatus, string, string) error {
	return errors.New("unsupported platform")
}
func (c *pairingController) enroll(context.Context, pairingStatus, []byte) error {
	return errors.New("unsupported platform")
}
func (c *pairingController) heartbeat(context.Context, pairingStatus) error {
	return errors.New("unsupported platform")
}

const cfgMappingSetup = "logical_mapping_setup_profile"

func (c *pairingController) mappingSetupTick(ctx context.Context, profile string) (string, error) {
	return "Native mapping setup unsupported on this platform", errors.New("unsupported platform")
}

const cfgLogicalRuntime = "logical_sync_runtime"
const cfgMirrorRuntime = "physical_mirror_runtime"

func runJoinCommand(args []string, out io.Writer) int {
	fmt.Fprintln(os.Stderr, "join: native mirror join is verified on Linux only")
	return 1
}

func runRebaselineCLI(cmd string, args []string, out io.Writer) int {
	fmt.Fprintln(os.Stderr, cmd+": rebaseline provisioning is verified on Linux only")
	return 1
}

func (c *pairingController) mirrorServiceTick(ctx context.Context) (string, error) {
	return "Unavailable", errors.New("unsupported platform")
}

const cfgLogicalMatch = "logical_match_runtime"

func (c *pairingController) logicalServiceTick(ctx context.Context, profile string) (string, error) {
	return "Logical runtime unsupported on this platform", errors.New("unsupported platform")
}

func (c *pairingController) joinBootstrapAvailable() bool { return false }
func (c *pairingController) prepareJoinBootstrap(ctx context.Context, s pairingStatus, t gatePairingToken) error {
	return errors.New("unsupported platform")
}
func (c *pairingController) joinBootstrapTick(ctx context.Context, s pairingStatus) (string, error) {
	return "Join unsupported", errors.New("unsupported platform")
}

const cfgJoinSourcePin = "logical_join_source_public_pin"

func (c *pairingController) sourceJoinTick(ctx context.Context, s pairingStatus, pinPath string) (string, error) {
	return "Source join unsupported", errors.New("unsupported platform")
}

const automaticMappingProfile = "automatic-core-catalog"

func automaticProfile() string { return "" }

func (c *pairingController) sourceJoinAvailable() bool { return false }

const cfgJoinR2Runtime = "join_r2_restore_runtime"
const cfgJoinR2Scratch = "join_r2_plain_scratch"

func (c *pairingController) joinR2ServiceTick(ctx context.Context, s pairingStatus) (string, error) {
	return "R2 Join restore unsupported on this platform", errors.New("unsupported platform")
}

func (c *pairingController) r2ImportReady() bool { return false }

func (c *pairingController) rebaselineValidationFor(pairingStatus) (*nodeclient.RebaselineValidationAssignment, bool) {
	return nil, false
}
func rebaselineValidatorDelay(string, error) time.Duration               { return time.Minute }
func recordRebaselineValidator(string, string, string, error, time.Time) {}

func (c *pairingController) supervisePhysical()             {}
func (c *pairingController) physicalManagesHeartbeat() bool { return false }

func (c *pairingController) successorJoinFence() bool { return false }

func (c *pairingController) successorReplicaSelected(pairingStatus) bool { return false }

func (c *pairingController) mirrorRuntimeEnabled() bool {
	return configSwitch(c.cfg(cfgMirrorRuntime), false)
}

func (c *pairingController) superviseBackupV2() {}

func (c *pairingController) superviseTwoWay()      {}
func (c *pairingController) signalBackupV2Wake()   {}
func (c *pairingController) backupV2Enabled() bool { return false }
