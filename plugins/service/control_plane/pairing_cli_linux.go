//go:build linux && !android

package main

import (
	"context"
	"crypto/x509"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"
)

// The CLI reuses the same protected storage and proof implementation as the
// admin page. It never accepts a token as a command-line flag or env var.
func runGatePairingCLI(ctx context.Context, args []string, out io.Writer, readToken func() ([]byte, error), roots *x509.CertPool) error {
	f := flag.NewFlagSet("pair-token", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	var state, credential, version string
	var confirm bool
	f.StringVar(&state, "state", "", "configured local protected state path")
	f.StringVar(&credential, "credential", "", "configured local protected credential path")
	f.StringVar(&version, "version", "", "actual installed Wick build")
	f.BoolVar(&confirm, "confirm-exclusions", false, "exclude device state and credential from backup/restore")
	if f.Parse(args) != nil || f.NArg() != 0 || strings.TrimSpace(version) == "" ||
		(state == "") != (credential == "") || readToken == nil {
		return errors.New("invalid pairing options; use the installed Wick plugin pairing command")
	}
	c := newPairingController(func(k string) string {
		switch k {
		case cfgPairState:
			return state
		case cfgPairCredential:
			return credential
		case cfgPairVersion:
			return version
		default:
			return ""
		}
	}, roots)
	status := c.inspect(ctx)
	if status.Enrolled {
		return errors.New("device is already paired; verify heartbeat in Wick instead")
	}
	if !(status.Fresh || status.Prepared && status.Available) || status.Busy {
		return errors.New("protected identity unavailable; inspect Wick Control Plane and never replace local keys")
	}
	if status.Fresh && !confirm {
		return errors.New("new device identity requires explicit backup/restore exclusions confirmation")
	}
	raw, err := readToken()
	defer clear(raw)
	if err != nil {
		return errors.New("pairing token was not read from a local terminal")
	}
	invite, err := parseGatePairingToken(strings.TrimSpace(string(raw)), time.Now())
	if err != nil {
		return err
	}
	if status.Prepared && (status.Origin != invite.Origin || status.Workspace != invite.Workspace) {
		return errors.New("prepared identity belongs to another Gate or workspace; do not replace it")
	}
	if status.Fresh {
		if err = c.prepare(ctx, status, invite.Origin, invite.Workspace); err != nil {
			return errors.New("device preparation failed; verify protected storage")
		}
		status = c.inspect(ctx)
	}
	if !status.Prepared || !status.Available || status.Enrolled || status.Origin != invite.Origin || status.Workspace != invite.Workspace {
		return errors.New("device identity unavailable; inspect protected state before continuing")
	}
	if invite.Join != nil {
		if err = c.prepareJoinBootstrap(ctx, status, invite); err != nil {
			return errors.New("join custody preparation failed; no enrollment was consumed")
		}
	}
	ticket := []byte(invite.Ticket)
	defer clear(ticket)
	if err = c.enroll(ctx, status, ticket); err != nil {
		return errors.New("pairing was not confirmed; verify the Gate registry before any retry")
	}
	status = c.inspect(ctx)
	if !status.Enrolled || !status.HeartbeatReady || c.heartbeat(ctx, status) != nil {
		return errors.New("enrollment stored; heartbeat not confirmed. Use the Wick Control Plane page to check it, do not pair again")
	}
	_, err = fmt.Fprintln(out, "Pairing and heartbeat verified. Database join, backup and sync are separate; no application data was transferred by this command.")
	return err
}
