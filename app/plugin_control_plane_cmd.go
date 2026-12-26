package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"gorm.io/gorm"

	connplugin "github.com/yogasw/wick/internal/connectors/plugin"
	"github.com/yogasw/wick/internal/entity"
)

const controlPlaneKey = "control_plane"
const controlPlanePairingCapability = "wick-control-plane-pair-token-v1"

func localSetupPlatformSupported() bool {
	return runtime.GOOS == "linux" && os.Getenv("TERMUX_VERSION") == "" && !strings.Contains(os.Getenv("PREFIX"), "com.termux")
}

// verifyLegacyControlPlane gates the old pairing protocol for already deployed
// service binaries. New binaries take the generic verified setup path.
func verifyLegacyControlPlane(ctx context.Context, f connplugin.Found) (*os.File, error) {
	if f.Manifest.Service.AdminPage != "/pairing" {
		return nil, errors.New("installed Control Plane plugin is incompatible; update it explicitly")
	}
	bin, err := openSetupService(f)
	if err != nil {
		return nil, err
	}
	if err := probeControlPlaneBinary(ctx, bin); err != nil {
		_ = bin.Close()
		return nil, err
	}
	return bin, nil
}

// Probe the exact installed executable, not just its unchanged VERSION.
// No token, credential, or stdin is ever supplied to a capability probe.
func probeControlPlaneBinary(ctx context.Context, bin *os.File) error {
	probeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	cmd := setupCommand(probeCtx, bin, "node", "pairing-capabilities")
	cmd.Stdin = nil
	var output boundedPairProbe
	cmd.Stdout = &output
	if err := cmd.Run(); err != nil || strings.TrimSpace(output.String()) != controlPlanePairingCapability {
		return errors.New("installed Control Plane plugin lacks one-token terminal pairing support; update the service plugin or use the admin page")
	}
	return nil
}

// A broken/nonmatching plugin must not be able to flood the capability probe.
type boundedPairProbe struct{ buf bytes.Buffer }

func (p *boundedPairProbe) String() string { return p.buf.String() }

func (p *boundedPairProbe) Write(b []byte) (int, error) {
	if p.buf.Len()+len(b) > 256 {
		return 0, errors.New("invalid capability response")
	}
	return p.buf.Write(b)
}

func pluginControlPlaneStatusCmd() *cobra.Command {
	return &cobra.Command{Use: "control-plane-status", Short: "Check installed Wick and one-token Control Plane pairing support", Args: noPairingArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return serviceSetupStatus(cmd, controlPlaneKey, true) }}
}

func legacySetupStatus(cmd *cobra.Command, f connplugin.Found) error {
	bin, err := verifyLegacyControlPlane(cmd.Context(), f)
	if err != nil {
		return err
	}
	defer bin.Close()
	fmt.Fprintf(cmd.OutOrStdout(), "Wick %s; Control Plane %s; one-token pairing supported.\n", BuildAppVersion, f.Manifest.Version)
	fmt.Fprintln(cmd.OutOrStdout(), "Pairing is not database join/sync readiness. Open Admin → Advanced → Wick Control Plane.")
	return nil
}

func noPairingArgs(_ *cobra.Command, args []string) error {
	if len(args) != 0 {
		return errors.New("pairing takes no arguments; enter the Gate token only at the hidden prompt")
	}
	return nil
}

func controlPlanePairingPaths() (state, credential, version string, err error) {
	values := map[string]string{}
	err = withPluginDB(func(db *gorm.DB) error {
		var rows []entity.Config
		if err := db.Where("owner = ? AND key IN ?", "service_plugin:"+controlPlaneKey, []string{"pairing_state_dir", "pairing_credential_file", "pairing_wick_version"}).Find(&rows).Error; err != nil {
			return err
		}
		for _, row := range rows {
			if row.IsSecret {
				return errors.New("unexpected protected pairing configuration")
			}
			values[row.Key] = row.Value
		}
		if len(values) != 3 {
			return errors.New("pairing settings unavailable; start Wick and confirm the Control Plane service is loaded")
		}
		return nil
	})
	if err != nil {
		return "", "", "", errors.New("cannot read current local Control Plane pairing settings; use the admin page")
	}
	state, credential, version = values["pairing_state_dir"], values["pairing_credential_file"], values["pairing_wick_version"]
	if (state == "") != (credential == "") {
		return "", "", "", errors.New("partial pairing path configuration; use the admin page")
	}
	if version == "" {
		version = BuildAppVersion
	}
	return
}

func pluginControlPlanePairCmd() *cobra.Command {
	var confirm bool
	cmd := &cobra.Command{Use: "control-plane-pair", Short: "Pair this local Wick installation using one hidden Gate token", Args: noPairingArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return serviceSetup(cmd, controlPlaneKey, confirm, true) }}
	cmd.SetFlagErrorFunc(func(_ *cobra.Command, _ error) error {
		return errors.New("invalid pairing option; enter the Gate token only at the hidden prompt")
	})
	cmd.Flags().BoolVar(&confirm, "confirm-exclusions", false, "confirm protected device state and credential are excluded from backup and restore")
	return cmd
}

func legacySetupRun(cmd *cobra.Command, f connplugin.Found, confirm bool) error {
	bin, err := verifyLegacyControlPlane(cmd.Context(), f)
	if err != nil {
		return err
	}
	defer bin.Close()
	state, cred, version, err := controlPlanePairingPaths()
	if err != nil {
		return err
	}
	args := []string{"node", "pair-token", "-version", version}
	if state != "" {
		args = append(args, "-state", state, "-credential", cred)
	}
	if confirm {
		args = append(args, "-confirm-exclusions")
	}
	run := setupCommand(cmd.Context(), bin, args...)
	run.Stdin, run.Stdout, run.Stderr = os.Stdin, cmd.OutOrStdout(), cmd.ErrOrStderr()
	if err := run.Run(); err != nil {
		return errors.New("pairing did not finish; check Wick Control Plane before retrying")
	}
	return nil
}
