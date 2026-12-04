package app

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/spf13/cobra"
	"gorm.io/gorm"

	connplugin "github.com/yogasw/wick/internal/connectors/plugin"
	"github.com/yogasw/wick/internal/pkg/config"
	"github.com/yogasw/wick/internal/pkg/daemon"
	"github.com/yogasw/wick/internal/pkg/postgres"
	"github.com/yogasw/wick/internal/plugins/source"
	"github.com/yogasw/wick/internal/userconfig"
	wickplugin "github.com/yogasw/wick/pkg/plugin"
)

// withPluginStore opens the DB and runs fn against a plugin StateStore.
func withPluginStore(fn func(store *connplugin.StateStore) error) error {
	return withPluginDB(func(db *gorm.DB) error { return fn(connplugin.NewStateStore(db)) })
}

// withPluginDB opens the app database for one CLI step and closes it.
func withPluginDB(fn func(db *gorm.DB) error) error {
	userconfig.ResolveDBPath(BuildAppName, "")
	db := postgres.NewGORM(config.Load().Database)
	defer func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	}()
	return fn(db)
}

// installedPlugin is one plugin found on disk, with the kind folder it sits in.
type installedPlugin struct {
	kind string
	connplugin.Found
}

// scanInstalled lists the installed plugins of every kind, in kind order.
func scanInstalled() ([]installedPlugin, error) {
	var out []installedPlugin
	for _, k := range wickplugin.Kinds {
		found, err := connplugin.ScanKind(connplugin.KindDir(k), k)
		if err != nil {
			return nil, err
		}
		for _, f := range found {
			out = append(out, installedPlugin{kind: k, Found: f})
		}
	}
	return out, nil
}

func pluginCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "plugin", Short: "Manage plugins (connectors, tools, jobs, services)"}
	cmd.AddCommand(pluginSearchCmd(), pluginInstallCmd(), pluginListCmd(), pluginRemoveCmd(), pluginEnableCmd(), pluginDisableCmd(), pluginSourceCmd())
	return cmd
}

func pluginSearchCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "search [query]",
		Short: "List plugins available to install from the marketplace registry",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			query := ""
			if len(args) == 1 {
				query = strings.ToLower(args[0])
			}
			reg := connplugin.DefaultRegistry()
			list, err := reg.List(cmd.Context())
			if err != nil {
				return err
			}
			host := runtime.GOOS + "/" + runtime.GOARCH
			shown := 0
			for _, a := range list {
				if query != "" && !strings.Contains(strings.ToLower(a.Name), query) &&
					!strings.Contains(strings.ToLower(a.Description), query) {
					continue
				}
				arch := "no"
				if a.AssetFor(host) != "" {
					arch = "yes"
				}
				fmt.Printf("%-20s %-10s arch:%s  %s\n", a.Name, a.Version, arch, a.Description)
				shown++
			}
			if shown == 0 {
				fmt.Println("no matching plugins in the registry")
			}
			return nil
		},
	}
}

func pluginInstallCmd() *cobra.Command {
	var owner string
	cmd := &cobra.Command{
		Use:   "install <name|path|url>",
		Short: "Install a plugin by registry name, or from a local path, archive, or URL",
		Long: `Install a plugin. The kind in its plugin.json (connector, tool, job,
service) decides which plugins folder it lands in.

  <name>  resolve the latest matching release from the marketplace registry
          (the arch-matching zip is downloaded, verified, and installed)
  <path>  a local directory containing {binary, plugin.json}
  <url>   a direct http(s) link to a .zip / .tar.gz
  <file>  a local .zip / .tar.gz archive

The marketplace catalog is a plugins.json fetched raw from the wick repo's
default branch; override its URL with WICK_PLUGIN_CATALOG.

--owner <email|user id> makes a new tool personal to that person: it shows
on their home only, until an admin shares it with filter tags.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			src := args[0]
			official := false
			// Bare name (not a URL, not an existing path) → resolve via registry.
			if !strings.HasPrefix(src, "http://") && !strings.HasPrefix(src, "https://") {
				if _, statErr := os.Stat(src); statErr != nil {
					reg := connplugin.DefaultRegistry()
					avail, url, err := reg.Resolve(cmd.Context(), src, "")
					if err != nil {
						return err
					}
					fmt.Printf("resolved %s v%s → %s\n", avail.Name, avail.Version, url)
					src = url
					official = true
				}
			}
			in, err := source.InstallPath(cmd.Context(), src, source.InstallOptions{})
			if err != nil {
				return err
			}
			fmt.Printf("%s plugin %q v%s installed into %s\n", in.Kind, in.Key, in.Version, connplugin.KindDir(in.Kind))
			// A registry install is the official catalog; record it so
			// Admin → Plugins shows the origin. A path / url install stays
			// unrecorded (local). Best effort: the install itself succeeded.
			if official {
				if err := withPluginStore(func(store *connplugin.StateStore) error {
					if err := store.Record(in.Key, in.Kind, in.Version); err != nil {
						return err
					}
					return store.SetOrigin(in.Key, connplugin.OriginOfficial)
				}); err != nil {
					fmt.Fprintf(os.Stderr, "warning: could not record origin: %v\n", err)
				}
			}
			if owner != "" && in.Kind == wickplugin.KindTool {
				if err := withPluginDB(func(db *gorm.DB) error {
					ok, err := source.ClaimTool(db, in.Key, owner)
					if err == nil && ok {
						fmt.Printf("tool %q is personal to %s until an admin shares it with tags\n", in.Key, owner)
					} else if err == nil {
						fmt.Printf("tool %q already has access settings (or %s is not a user); left as is\n", in.Key, owner)
					}
					return err
				}); err != nil {
					fmt.Fprintf(os.Stderr, "warning: could not set the owner: %v\n", err)
				}
			}
			fmt.Println(installLoadHint(in.Kind, daemonRunning()))
			return nil
		},
	}
	cmd.Flags().StringVar(&owner, "owner", "", "make a new tool personal to this user (email or id)")
	return cmd
}

func pluginListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List installed plugins of every kind",
		RunE: func(_ *cobra.Command, _ []string) error {
			found, err := scanInstalled()
			if err != nil {
				return err
			}
			states := map[string]bool{}
			_ = withPluginStore(func(store *connplugin.StateStore) error {
				if m, lerr := store.List(); lerr == nil {
					states = m
				}
				return nil
			})
			host := runtime.GOOS + "/" + runtime.GOARCH
			for _, f := range found {
				signed := "none"
				if f.Manifest.Signature != "" {
					if wickplugin.VerifySHA256(wickplugin.TrustedKeys(), f.Manifest.SHA256, f.Manifest.Signature) {
						signed = "valid"
					} else {
						signed = "INVALID"
					}
				}
				archOK := "no"
				for _, a := range f.Manifest.OSArch {
					if a == host {
						archOK = "yes"
					}
				}
				status := "enabled"
				if v, ok := states[f.Key]; ok && !v {
					status = "disabled"
				}
				fmt.Printf("%-20s %-10s %-12s arch:%s signed:%s %s\n", f.Key, f.kind, f.Manifest.Version, archOK, signed, status)
			}
			return nil
		},
	}
}

func pluginRemoveCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "remove <key>",
		Short: "Remove an installed plugin of any kind",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			found, err := scanInstalled()
			if err != nil {
				return err
			}
			for _, f := range found {
				if f.Key == args[0] {
					dir := filepath.Dir(f.BinaryPath)
					if err := os.RemoveAll(dir); err != nil {
						return err
					}
					fmt.Printf("removed %s plugin %q\n", f.kind, args[0])
					return nil
				}
			}
			return fmt.Errorf("plugin %q not installed", args[0])
		},
	}
}

func pluginEnableCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "enable <key>",
		Short: "Enable a plugin of any kind (running wick picks it up shortly)",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			return withPluginStore(func(store *connplugin.StateStore) error {
				if err := store.SetEnabled(args[0], true); err != nil {
					return err
				}
				fmt.Printf("plugin %q enabled\n", args[0])
				return nil
			})
		},
	}
}

func pluginDisableCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "disable <key>",
		Short: "Disable a plugin of any kind without removing it",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			return withPluginStore(func(store *connplugin.StateStore) error {
				if err := store.SetEnabled(args[0], false); err != nil {
					return err
				}
				fmt.Printf("plugin %q disabled\n", args[0])
				return nil
			})
		},
	}
}

// installLoadHint tells the operator when a freshly installed plugin takes
// effect. A running wick picks connectors and tools up live (its plugin
// folder watcher); when wick is not running they load on its next start.
// Job and service plugins still load at start.
func installLoadHint(kind string, running bool) string {
	switch wickplugin.NormalizeKind(kind) {
	case wickplugin.KindConnector, wickplugin.KindTool:
		if running {
			return "a running wick will pick it up shortly"
		}
		return "wick is not running; it loads on next start"
	default:
		return "restart or reload wick to load it"
	}
}

// daemonRunning reports whether this app's wick daemon is up, the same way
// `daemon status` decides (systemd unit when managed, else the PID file).
func daemonRunning() bool {
	if daemon.ServiceManaged(BuildAppName) {
		return daemon.ServiceActive(BuildAppName)
	}
	p, err := daemon.ResolvePaths(BuildAppName)
	if err != nil {
		return false
	}
	st, err := daemon.Check(p)
	return err == nil && st.Running
}
