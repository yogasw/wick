//go:build linux && !android

package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
)

// deviceVersionFile records the last verified heartbeat build report and the
// targets Gate returned, next to the backup status (no keys, no URLs).
const deviceVersionFile = "device-version.json"

type deviceVersion struct {
	CoreVersion  string                   `json:"coreVersion,omitempty"`
	CoreCommit   string                   `json:"coreCommit,omitempty"`
	PluginCommit string                   `json:"pluginCommit,omitempty"`
	Targets      nodeclient.DeviceTargets `json:"targets"`
	At           time.Time                `json:"at,omitzero"`
}

func noteDeviceVersion(dir, coreVersion string, targets *nodeclient.DeviceTargets) {
	if dir == "" || !filepath.IsAbs(dir) {
		return
	}
	b := deviceBuild(coreVersion)
	v := deviceVersion{CoreVersion: b.CoreVersion, CoreCommit: b.CoreCommit, PluginCommit: b.PluginCommit, At: time.Now().UTC()}
	if targets != nil {
		v.Targets = *targets
	}
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return
	}
	tmp := filepath.Join(dir, "."+deviceVersionFile+".tmp")
	if os.WriteFile(tmp, raw, 0o600) == nil {
		_ = os.Rename(tmp, filepath.Join(dir, deviceVersionFile))
	}
}

func readDeviceVersion(dir string) deviceVersion {
	var v deviceVersion
	if raw, err := os.ReadFile(filepath.Join(dir, deviceVersionFile)); err == nil {
		_ = json.Unmarshal(raw, &v)
	}
	return v
}

// versionPlan says which side differs from its target ("" when both match).
func versionPlan(v deviceVersion, plugin string) []string {
	var plan []string
	if !versionMatches(v.Targets.CoreRef, v.CoreVersion, v.CoreCommit) {
		plan = append(plan, "core "+orUnknown(v.CoreVersion)+" -> "+v.Targets.CoreRef)
	}
	if !versionMatches(v.Targets.PluginRef, "", plugin) {
		plan = append(plan, "plugin "+orUnknown(plugin)+" -> "+v.Targets.PluginRef)
	}
	return plan
}

func orUnknown(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}

// repairReport adds the build comparison to a repair request's report. A
// version gap cannot be closed in-process (it needs root): the report says
// so and points at the install command instead of claiming success.
func repairReport(r nodeclient.BackupV2Report, v deviceVersion, plugin string) nodeclient.BackupV2Report {
	plan := versionPlan(v, plugin)
	line := "repair: versions match targets"
	if len(plan) > 0 {
		line = "repair_needs_update: " + strings.Join(plan, "; ") + ". Run the install command from Fix / Update (needs root)."
		if r.State == "verified" {
			r.State = "needs_update"
		}
		if r.Reason == "" {
			r.Reason = "repair_needs_update"
		}
	}
	r.Detail = strings.TrimSpace(line + " " + r.Detail)
	if len(r.Detail) > 2000 {
		r.Detail = r.Detail[:2000]
	}
	return r
}

// Exit codes of doctor / repair / resync.
const (
	deviceExitOK        = 0
	deviceExitProblem   = 1
	deviceExitUsage     = 2
	deviceExitUnpaired  = 3
	deviceBackupMaxAge  = 26 * time.Hour
	deviceDoctorTimeout = 45 * time.Second
)

type deviceOptions struct {
	state, credential, db, exclude string
}

type deviceCheck struct {
	ok           bool
	name, detail string
	fix          string
}

// runDeviceNode runs one protected node command like "control_plane node …".
var runDeviceNode = func(ctx context.Context, args []string, out io.Writer) error {
	return runNodeWithNativeBindingsMode(ctx, args, out, readPairingTerminal, nil, nil, true)
}

// runDeviceCLI implements "control_plane doctor|repair|resync".
func runDeviceCLI(op string, args []string, out io.Writer) int {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, unix.SIGTERM)
	defer cancel()
	f := flag.NewFlagSet(op, flag.ContinueOnError)
	f.SetOutput(io.Discard)
	var o deviceOptions
	f.StringVar(&o.state, "state", "", "device state dir (default: the plugin default path)")
	f.StringVar(&o.credential, "credential", "", "device credential file (default: the plugin default path)")
	f.StringVar(&o.db, "db", "", "absolute path of the Wick SQLite database (default: auto-detect)")
	f.StringVar(&o.exclude, "exclude", "", "backup exclude list (default: built-in)")
	if f.Parse(args) != nil || f.NArg() != 0 || (o.state == "") != (o.credential == "") {
		fmt.Fprintf(out, "usage: control_plane %s [-state DIR -credential FILE] [-db FILE] [-exclude LIST]\n", op)
		return deviceExitUsage
	}
	return runDevice(ctx, op, o, out)
}

func runDevice(ctx context.Context, op string, o deviceOptions, out io.Writer) int {
	c := newPairingController(func(k string) string {
		switch k {
		case cfgPairState:
			return o.state
		case cfgPairCredential:
			return o.credential
		}
		return ""
	}, nil)
	ictx, cancel := context.WithTimeout(ctx, deviceDoctorTimeout)
	s := c.inspect(ictx)
	cancel()
	checks := deviceChecks(s, readDeviceVersion(s.State), pluginBuildCommit(), readBackupV2Status(s.State), readTwoWayStatus(s.State), time.Now())
	if op == "doctor" {
		return printDeviceChecks(out, checks, s)
	}
	if !s.Enrolled {
		fmt.Fprintln(out, "FAIL pairing: device is not paired (or was revoked). Open Wick > Control Plane and pair with a new Gate token, then rerun.")
		return deviceExitUnpaired
	}
	db, why := resolveBackupV2DB(o.db)
	if why != "" {
		fmt.Fprintf(out, "FAIL backup: %s. Pass -db with the absolute path of the Wick SQLite database.\n", why)
		return deviceExitProblem
	}
	base := []string{"-state", s.State, "-credential", s.Credential, "-db", db, "-exclude", o.exclude}
	fmt.Fprintln(out, "Step: force backup")
	if err := runDeviceNode(ctx, append([]string{"backup-v2", "-force"}, base...), out); err != nil {
		fmt.Fprintf(out, "FAIL backup: %v\n", err)
		return deviceExitProblem
	}
	if op == "resync" {
		fmt.Fprintln(out, "Step: pull and merge two-way changes")
		if err := runDeviceNode(ctx, append([]string{"changes-sync", "-pull"}, base...), out); err != nil {
			fmt.Fprintf(out, "FAIL two-way: %v\n", err)
			return deviceExitProblem
		}
	}
	checks = deviceChecks(s, readDeviceVersion(s.State), pluginBuildCommit(), readBackupV2Status(s.State), readTwoWayStatus(s.State), time.Now())
	return printDeviceChecks(out, checks, s)
}

func deviceChecks(s pairingStatus, v deviceVersion, plugin string, b backupV2Status, tw twoWayStatus, now time.Time) []deviceCheck {
	var checks []deviceCheck
	add := func(ok bool, name, detail, fix string) {
		checks = append(checks, deviceCheck{ok, name, detail, fix})
	}
	switch {
	case s.Busy:
		add(false, "pairing", "device state is locked by another operation", "retry in a minute")
	case s.Enrolled:
		add(true, "pairing", "paired as "+s.NodeID, "")
	default:
		add(false, "pairing", "not paired or revoked", "open Wick > Control Plane and pair with a new Gate token")
	}
	if s.Credential == "" {
		add(false, "keys", "no credential path", "set pairing_state_dir and pairing_credential_file together, or clear both")
	} else if fi, err := os.Stat(s.Credential); err != nil {
		add(false, "keys", "credential missing", "never recreate keys by hand: pair again from Wick > Control Plane")
	} else if fi.Mode().Perm()&0o077 != 0 {
		add(false, "keys", "credential readable by others", "chmod 600 "+s.Credential)
	} else {
		add(true, "keys", "credential present (owner-only)", "")
	}
	if plan := versionPlan(v, plugin); len(plan) > 0 {
		add(false, "versions", strings.Join(plan, "; "), "run the install command from Gate > device > Fix / Update")
	} else if v.At.IsZero() {
		add(false, "versions", "no verified heartbeat recorded yet (plugin "+orUnknown(plugin)+")", "enable the heartbeat and wait one cycle")
	} else {
		add(true, "versions", "core "+orUnknown(v.CoreVersion)+" · plugin "+orUnknown(plugin)+" match targets", "")
	}
	switch {
	case b.State == "":
		add(false, "backup", "no backup status yet", "control_plane resync")
	case b.State == "failed":
		add(false, "backup", "last backup failed: "+orUnknown(b.Reason), "control_plane resync")
	case b.LastSuccessAt.IsZero() || now.Sub(b.LastSuccessAt) > deviceBackupMaxAge:
		add(false, "backup", "no verified backup in the last 26h (state "+b.State+")", "control_plane resync")
	default:
		add(true, "backup", "verified "+b.LastSuccessAt.UTC().Format(time.RFC3339), "")
	}
	switch {
	case tw.State == "failed":
		add(false, "two-way", "failed: "+orUnknown(tw.Reason), "control_plane resync")
	case tw.Head != "":
		add(true, "two-way", "head "+tw.Head, "")
	default:
		add(true, "two-way", "not started (optional)", "")
	}
	return checks
}

func printDeviceChecks(out io.Writer, checks []deviceCheck, s pairingStatus) int {
	code := deviceExitOK
	for _, c := range checks {
		mark := "OK  "
		if !c.ok {
			mark = "FAIL"
			if code == deviceExitOK {
				code = deviceExitProblem
			}
		}
		line := mark + " " + c.name + ": " + c.detail
		if !c.ok && c.fix != "" {
			line += " -> fix: " + c.fix
		}
		fmt.Fprintln(out, line)
	}
	if !s.Enrolled && !s.Busy {
		code = deviceExitUnpaired
	}
	return code
}
