package app

import (
	"bytes"
	"context"
	"encoding/json"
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
	wickplugin "github.com/yogasw/wick/pkg/plugin"
	"github.com/yogasw/wick/pkg/safeexec"
)

func installedSetupService(key string) (connplugin.Found, error) {
	found, err := connplugin.ScanKind(connplugin.KindDir(wickplugin.KindService), wickplugin.KindService)
	if err != nil {
		return connplugin.Found{}, errors.New("cannot inspect installed service plugins")
	}
	var selected []connplugin.Found
	for _, f := range found {
		if f.Key == key {
			selected = append(selected, f)
		}
	}
	if len(selected) != 1 {
		return connplugin.Found{}, errors.New("one verified service installation is required")
	}
	f := selected[0]
	if f.Manifest.Service == nil || f.Manifest.Service.Meta.Key != key || filepath.Dir(f.BinaryPath) != f.Dir {
		return connplugin.Found{}, errors.New("invalid service installation")
	}
	if err := withPluginStore(func(store *connplugin.StateStore) error {
		enabled, err := store.EnabledErr(key)
		if err != nil || !enabled {
			return errors.New("service is disabled or its state is unavailable; review Admin → Plugins")
		}
		return nil
	}); err != nil {
		return connplugin.Found{}, err
	}
	return f, nil
}

func setupServiceKey(_ *cobra.Command, args []string) error {
	if len(args) != 1 || wickplugin.ValidateKey(args[0]) != nil {
		return errors.New("supply one service key; enter any setup token only at the hidden prompt")
	}
	return nil
}

func localSetupTerminal() bool {
	return os.Getenv(gate.SessionEnv) == "" &&
		term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stderr.Fd()))
}

func pluginLocalSetupStatusCmd() *cobra.Command {
	return &cobra.Command{
		Use: "setup-status <service-key>", Short: "Check a service's local setup capability",
		Args: setupServiceKey,
		RunE: func(cmd *cobra.Command, args []string) error {
			return serviceSetupStatus(cmd, args[0])
		},
	}
}

func pluginLocalSetupCmd() *cobra.Command {
	var confirm bool
	cmd := &cobra.Command{
		Use: "setup <service-key>", Short: "Run a verified service's fixed local setup command",
		Args: setupServiceKey,
		RunE: func(cmd *cobra.Command, args []string) error {
			return serviceSetup(cmd, args[0], confirm)
		},
	}
	cmd.SetFlagErrorFunc(func(_ *cobra.Command, _ error) error {
		return errors.New("invalid setup option; enter any token only at the hidden prompt")
	})
	cmd.Flags().BoolVar(&confirm, "confirm-exclusions", false, "confirm the service's documented backup/restore exclusions")
	return cmd
}

func selectSetupService(key string) (connplugin.Found, error) {
	if !localSetupPlatformSupported() {
		return connplugin.Found{}, errors.New("native local setup is verified on Linux only, not Termux/Android or macOS")
	}
	f, err := installedSetupService(key)
	if err != nil {
		return connplugin.Found{}, err
	}
	if f.Manifest.Service.LocalSetup == nil {
		return connplugin.Found{}, errors.New("installed service does not declare local setup support")
	}
	if _, err := localSetupConfigKeys(f.Manifest.Service); err != nil {
		return connplugin.Found{}, err
	}
	return f, nil
}

func serviceSetupStatus(cmd *cobra.Command, key string) error {
	if os.Getenv(gate.SessionEnv) != "" {
		return errors.New("service setup capability must be checked by the local operator")
	}
	f, err := selectSetupService(key)
	if err != nil {
		return err
	}
	bin, err := openSetupService(f)
	if err != nil {
		return err
	}
	defer bin.Close()
	if err := probeSetupService(cmd.Context(), bin); err != nil {
		return err
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Wick %s; service %s %s; local setup supported. This does not verify setup or sync readiness.\n", BuildAppVersion, key, f.Manifest.Version)
	return nil
}

func serviceSetup(cmd *cobra.Command, key string, confirm bool) error {
	if !localSetupTerminal() {
		return errors.New("setup requires the local operator's terminal; use Wick Admin otherwise")
	}
	f, err := selectSetupService(key)
	if err != nil {
		return err
	}
	bin, err := openSetupService(f)
	if err != nil {
		return err
	}
	defer bin.Close()
	if err := probeSetupService(cmd.Context(), bin); err != nil {
		return err
	}
	cfg, err := setupSettings(f)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(wickplugin.LocalSetupContext{WickVersion: BuildAppVersion, ConfirmExclusions: confirm, Settings: cfg})
	if err != nil || len(raw) > wickplugin.LocalSetupMaxContext {
		return errors.New("service setup settings exceed the supported limit")
	}
	// The context pipe is capped at Linux PIPE_BUF, so it can be written
	// before starting the child, with no blocked writer or plaintext file.
	input, writer, err := os.Pipe()
	if err != nil {
		return errors.New("cannot prepare service setup context")
	}
	defer input.Close()
	_, writeErr := writer.Write(raw)
	closeErr := writer.Close()
	if writeErr != nil || closeErr != nil {
		return errors.New("cannot prepare service setup context")
	}
	run := setupCommand(cmd.Context(), bin, wickplugin.LocalSetupRun)
	run.ExtraFiles = append(run.ExtraFiles, input)
	run.Stdin, run.Stdout, run.Stderr = os.Stdin, cmd.OutOrStdout(), cmd.ErrOrStderr()
	if err := run.Run(); err != nil {
		return errors.New("service setup did not finish; check Wick Admin before retrying")
	}
	return nil
}

func openSetupService(f connplugin.Found) (*os.File, error) {
	before, err := os.Lstat(f.BinaryPath)
	if err != nil || !before.Mode().IsRegular() || before.Mode().Perm()&0111 == 0 {
		return nil, errors.New("service executable is unavailable or unsafe")
	}
	bin, err := os.Open(f.BinaryPath)
	if err != nil {
		return nil, errors.New("cannot open the installed service executable")
	}
	after, err := bin.Stat()
	if err != nil || !os.SameFile(before, after) ||
		wickplugin.VerifyManifest(f.Manifest, fmt.Sprintf("/proc/self/fd/%d", bin.Fd())) != nil {
		_ = bin.Close()
		return nil, errors.New("installed service executable could not be verified")
	}
	return bin, nil
}

func setupCommand(ctx context.Context, bin *os.File, args ...string) *exec.Cmd {
	// Only fixed protocol commands and validated nonsecret legacy settings are passed.
	// Execute the same descriptor verified above, not a replaceable path.
	cmd := safeexec.CommandContext(ctx, "/proc/self/fd/3", args...)
	cmd.ExtraFiles = []*os.File{bin}
	cmd.Env = localSetupEnv()
	return cmd
}

// Pass only the terminal, home, locale and certificate settings needed by a
// local setup process. Never forward infrastructure or session credentials.
func localSetupEnv() []string {
	env := []string{}
	for _, key := range []string{"HOME", "PATH", "TMPDIR", "TERM", "LANG", "LC_ALL", "SSL_CERT_FILE", "SSL_CERT_DIR", "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy"} {
		if value, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+value)
		}
	}
	return env
}

func probeSetupService(ctx context.Context, bin *os.File) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	cmd := setupCommand(ctx, bin, wickplugin.LocalSetupProbe)
	var output boundedPairProbe
	cmd.Stdout = &output
	if err := cmd.Run(); err != nil || strings.TrimSpace(output.String()) != wickplugin.LocalSetupProtocol {
		return errors.New("installed service cannot prove its local setup capability")
	}
	return nil
}

func localSetupConfigKeys(service *wickplugin.ServiceModule) ([]string, error) {
	if service == nil || service.LocalSetup == nil {
		return nil, errors.New("installed service does not declare local setup support")
	}
	keys := *service.LocalSetup
	if len(keys) > 16 {
		return nil, errors.New("too many service local setup settings")
	}
	requested := map[string]bool{}
	for _, key := range keys {
		ok := false
		for _, config := range service.Configs {
			if config.Key == key && !config.IsSecret && !config.Internal {
				ok = true
			}
		}
		if !ok || requested[key] || wickplugin.ValidateKey(key) != nil {
			return nil, errors.New("invalid service local setup setting declaration")
		}
		requested[key] = true
	}
	return keys, nil
}

func setupSettings(f connplugin.Found) (map[string]string, error) {
	keys, err := localSetupConfigKeys(f.Manifest.Service)
	if err != nil {
		return nil, err
	}
	if len(keys) == 0 {
		return map[string]string{}, nil
	}
	var values map[string]string
	err = withPluginDB(func(db *gorm.DB) error {
		values, err = readSetupSettings(db, f.Key, keys)
		return err
	})
	return values, err
}

func readSetupSettings(db *gorm.DB, serviceKey string, keys []string) (map[string]string, error) {
	var rows []entity.Config
	if err := db.Where("owner = ? AND key IN ?", "service_plugin:"+serviceKey, keys).Find(&rows).Error; err != nil {
		return nil, errors.New("cannot read current service setup settings; check Wick's database")
	}
	values := make(map[string]string, len(rows))
	for _, row := range rows {
		if row.IsSecret {
			return nil, errors.New("protected setup setting")
		}
		values[row.Key] = row.Value
	}
	if len(values) != len(keys) {
		return nil, errors.New("required service setup settings are missing; start Wick and check its service settings")
	}
	return values, nil
}

func localSetupPlatformSupported() bool {
	return runtime.GOOS == "linux" && os.Getenv("TERMUX_VERSION") == "" && !strings.Contains(os.Getenv("PREFIX"), "com.termux")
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
