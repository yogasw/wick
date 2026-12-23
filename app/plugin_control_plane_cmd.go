package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"
	"gorm.io/gorm"

	"github.com/yogasw/wick/internal/agents/gate"
	connplugin "github.com/yogasw/wick/internal/connectors/plugin"
	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/pkg/envscrub"
	"github.com/yogasw/wick/internal/replication"
	wickplugin "github.com/yogasw/wick/pkg/plugin"
)

const controlPlaneKey = "control_plane"
const controlPlanePairingCapability = "wick-control-plane-pair-token-v1"

func controlPlanePlatformSupported() bool {
	return runtime.GOOS == "linux" && os.Getenv("TERMUX_VERSION") == "" && !strings.Contains(os.Getenv("PREFIX"), "com.termux")
}

func controlPlanePlugin(ctx context.Context) (connplugin.Found, error) {
	if !controlPlanePlatformSupported() {
		return connplugin.Found{}, errors.New("Control Plane native pairing is supported on Linux only; Termux/Android and macOS are not verified")
	}
	found, err := connplugin.ScanKind(connplugin.KindDir(wickplugin.KindService), wickplugin.KindService)
	if err != nil {
		return connplugin.Found{}, errors.New("cannot inspect installed service plugins")
	}
	var selected []connplugin.Found
	for _, f := range found {
		if f.Key == controlPlaneKey {
			selected = append(selected, f)
		}
	}
	if len(selected) != 1 {
		return connplugin.Found{}, errors.New("one verified Control Plane service plugin is required; install it or inspect duplicate installations")
	}
	f := selected[0]
	info, statErr := os.Lstat(f.BinaryPath)
	if statErr != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return connplugin.Found{}, errors.New("installed Control Plane executable is unavailable or unsafe")
	}
	if f.Manifest.Service == nil || f.Manifest.Service.AdminPage != "/pairing" ||
		f.Manifest.Service.Meta.Key != controlPlaneKey || filepath.Dir(f.BinaryPath) != f.Dir ||
		wickplugin.VerifyManifest(f.Manifest, f.BinaryPath) != nil {
		return connplugin.Found{}, errors.New("installed Control Plane plugin is incompatible or unverified; update it explicitly")
	}
	if err := withPluginStore(func(store *connplugin.StateStore) error {
		enabled, err := store.EnabledErr(controlPlaneKey)
		if err != nil || !enabled {
			return errors.New("Control Plane plugin is disabled or its state is unavailable; review Admin → Plugins")
		}
		return nil
	}); err != nil {
		return connplugin.Found{}, err
	}
	if err := probeControlPlaneBinary(ctx, f.BinaryPath); err != nil {
		return connplugin.Found{}, err
	}
	return f, nil
}

// Probe the exact installed executable, not just its unchanged VERSION.
// No token, credential, or stdin is ever supplied to a capability probe.
func probeControlPlaneBinary(ctx context.Context, path string) error {
	probeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(probeCtx, path, "node", "pairing-capabilities")
	cmd.Env = envscrub.ScrubOSEnv()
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
	return &cobra.Command{Use: "control-plane-status", Short: "Check installed Wick and one-token Control Plane pairing support", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			f, err := controlPlanePlugin(cmd.Context())
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Wick %s; Control Plane %s; one-token pairing supported.\n", BuildAppVersion, f.Manifest.Version)
			fmt.Fprintln(cmd.OutOrStdout(), "Pairing is not database join/sync readiness. Open Admin → Advanced → Wick Control Plane.")
			return nil
		}}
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
	cmd := &cobra.Command{Use: "control-plane-pair", Short: "Pair this local Wick installation using one hidden Gate token", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if os.Getenv(gate.SessionEnv) != "" || !term.IsTerminal(int(os.Stdin.Fd())) || !term.IsTerminal(int(os.Stderr.Fd())) {
				return errors.New("pairing requires the local operator's terminal; use Wick Admin otherwise")
			}
			f, err := controlPlanePlugin(cmd.Context())
			if err != nil {
				return err
			}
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
			// The plugin prompts for the one token only on the inherited local
			// terminal. Paths are not secret material. No token in args, env,
			// shell logs or an installation pipe.
			run := exec.CommandContext(cmd.Context(), f.BinaryPath, args...)
			run.Env = envscrub.ScrubOSEnv()
			run.Stdin, run.Stdout, run.Stderr = os.Stdin, cmd.OutOrStdout(), cmd.ErrOrStderr()
			if err = run.Run(); err != nil {
				return errors.New("pairing did not finish; check Wick Control Plane before retrying")
			}
			return nil
		}}
	cmd.SetFlagErrorFunc(func(_ *cobra.Command, _ error) error {
		return errors.New("invalid pairing option; enter the Gate token only at the hidden prompt")
	})
	cmd.Flags().BoolVar(&confirm, "confirm-exclusions", false, "confirm protected device state and credential are excluded from backup and restore")
	return cmd
}

// Internal install hook: initialize only protected, already signed connected
// provisioning. It never mints an approval or changes existing local state.
func pluginControlPlaneProvisionCmd() *cobra.Command {
	var path string
	cmd := &cobra.Command{Use: "control-plane-provision-replica", Short: "Initialize approved local replica authority", Hidden: true, Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, args []string) error {
		if path == "" {
			return errors.New("protected replica trust file required")
		}
		if err := replication.InitializeCoreAuthority(path); err != nil {
			return errors.New("approved replica provisioning failed or already initialized")
		}
		fmt.Fprintln(cmd.OutOrStdout(), "Approved replica authority initialized. Core trust remains opt-in.")
		return nil
	}}
	cmd.Flags().StringVar(&path, "trust-file", "", "protected, signed connected-profile trust manifest")
	return cmd
}

// Internal installer hooks. The proposal contains public commitments only;
// final activation refuses an unsigned or changed policy/identity.
func pluginControlPlaneReplicaSetupCmd(complete bool) *cobra.Command {
	var trust, draft, out string
	name := "control-plane-prepare-replica"
	if complete {
		name = "control-plane-complete-replica"
	}
	cmd := &cobra.Command{Use: name, Hidden: true, Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, args []string) error {
		if trust == "" || draft == "" || out == "" {
			return errors.New("protected replica setup paths required")
		}
		var e error
		if complete {
			e = replication.CompleteCoreProposal(trust, draft, out)
		} else {
			e = replication.PrepareCoreProposal(trust, draft, out)
		}
		if e != nil {
			return errors.New("replica setup unavailable or approval does not match protected policy")
		}
		fmt.Fprintln(cmd.OutOrStdout(), "Replica setup step verified.")
		return nil
	}}
	cmd.Flags().StringVar(&trust, "trust-file", "", "protected pinned trust manifest")
	cmd.Flags().StringVar(&draft, "draft", "", "protected private local mapping draft")
	flag := "proposal"
	if complete {
		flag = "approval"
	}
	cmd.Flags().StringVar(&out, flag, "", "protected public commitment or exact approved result")
	return cmd
}
