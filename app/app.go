// Package app is the public entry point for downstream projects that
// want to embed wick as a library. A typical main looks like:
//
//	package main
//
//	import "github.com/yogasw/wick/app"
//
//	func main() {
//	    app.RegisterTool(toolMeta, toolCfg, mytool.Register)
//	    app.RegisterJob(jobMeta, jobCfg, myjob.Run)
//	    app.Run()
//	}
//
// Navbar, admin, auth, rendering, and the cron scheduler are handled
// by wick; downstream only supplies per-instance meta, a typed config
// value, and a RegisterFunc / RunFunc that does the work.
package app

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"syscall"
	"time"

	_ "github.com/joho/godotenv/autoload"
	"github.com/rs/zerolog/log"
	"github.com/spf13/cobra"

	"github.com/yogasw/wick/internal/appname"
	"github.com/yogasw/wick/internal/autostart"
	"github.com/yogasw/wick/internal/connectors"
	"github.com/yogasw/wick/internal/jobs"
	"github.com/yogasw/wick/internal/mcpconfig"
	"github.com/yogasw/wick/internal/pkg/api"
	"github.com/yogasw/wick/internal/pkg/config"
	"github.com/yogasw/wick/internal/pkg/daemon"
	"github.com/yogasw/wick/internal/pkg/env"
	"github.com/yogasw/wick/internal/pkg/envscrub"
	"github.com/yogasw/wick/internal/pkg/logfiles"
	"github.com/yogasw/wick/internal/pkg/upgrade"
	"github.com/yogasw/wick/internal/pkg/worker"
	"github.com/yogasw/wick/internal/pqwrap"
	"github.com/yogasw/wick/internal/systemtray"
	"github.com/yogasw/wick/internal/tools"
	"github.com/yogasw/wick/internal/updater"
	"github.com/yogasw/wick/internal/userconfig"
	"github.com/yogasw/wick/pkg/connector"
	"github.com/yogasw/wick/pkg/entity"
	"github.com/yogasw/wick/pkg/job"
	"github.com/yogasw/wick/pkg/tool"
)

// Build* vars are injected via -ldflags at build time:
//
//	BuildAppName     downstream app's `name:` from wick.yml
//	BuildAppVersion  downstream app's `version:` from wick.yml
//	BuildWickVersion wick framework version (semver of github.com/yogasw/wick)
//	BuildCommit      git short hash of the build
//	BuildTime        build timestamp (RFC3339)
//
// The wick.yml `build` task injects BuildAppName + BuildAppVersion
// from the {{.NAME}} / {{.VERSION}} task vars. init() below auto-fills
// BuildWickVersion / BuildCommit / BuildTime from embedded build info
// when ldflags didn't override them — so binaries built without ldflags
// still report a sensible wick version.
var (
	// BuildAppName is set in init() from appname.Resolve() so this
	// package and `internal/appname` always agree on the active brand.
	// The ldflag injection target lives in `internal/appname` (single
	// source of truth); this var is just the local mirror legacy
	// callers reach for via `app.BuildAppName`.
	BuildAppName     = "app"
	BuildAppVersion  = "dev"
	BuildWickVersion = "dev"
	BuildCommit      = "unknown"
	BuildTime        = "unknown"

	// GitHubPATEnc is the base64-of-XOR-encoded PAT injected by
	// `wick build --release-github-pat ...`. Stored obfuscated so plain
	// `strings <binary>` does not surface the token; init() below decodes
	// it into GitHubPAT at runtime.
	//
	// This is obfuscation, not encryption — a determined attacker can
	// extract patObfKey from the binary and decode. Real defense is
	// scoping PAT to read-only on the releases repo (see release.yml).
	GitHubPATEnc = ""
	GitHubPAT    string

	// GitHubRepo is the releases repo (owner/repo) — public information,
	// not obfuscated.
	GitHubRepo = ""
)

// patObfKey MUST match builder/ldflags.go obfPATKey — the builder XORs
// with this key at compile time, the runtime XORs back with it.
const patObfKey = "wick-self-updater-pat-v1"

func init() {
	_, _ = fmt.Fprintf(os.Stderr, "%s app init entered pid=%d\n", time.Now().Format(time.RFC3339), os.Getpid())
	// Mirror appname.Resolve() into BuildAppName so legacy callers
	// reading `app.BuildAppName` see the same value as agents/gate/
	// Layout etc. that read appname.Resolve() directly.
	BuildAppName = appname.Resolve()
	appname.BuildAppVersion = BuildAppVersion

	// Cobra ships an anti-double-click guard: when a binary is launched
	// from Explorer on Windows, it prints `MousetrapHelpText` and exits
	// before any RunE fires. That's exactly what we DON'T want — wick
	// apps are tray-first, double-click is the primary launch path.
	// Disable by emptying the message so cobra's check skips it.
	cobra.MousetrapHelpText = ""

	// Decode obfuscated PAT into GitHubPAT. Failures fall through to
	// empty string — updater treats that as "not configured".
	if GitHubPATEnc != "" {
		if raw, err := base64.StdEncoding.DecodeString(GitHubPATEnc); err == nil {
			k := []byte(patObfKey)
			for i := range raw {
				raw[i] ^= k[i%len(k)]
			}
			GitHubPAT = string(raw)
		}
	}

	info, ok := debug.ReadBuildInfo()
	if !ok {
		return
	}

	// Fill version from embedded module info when not injected via ldflags.
	if BuildWickVersion == "dev" {
		const modPath = "github.com/yogasw/wick"
		if info.Main.Path == modPath && info.Main.Version != "" && info.Main.Version != "(devel)" {
			BuildWickVersion = info.Main.Version
		} else {
			for _, dep := range info.Deps {
				if dep.Path == modPath && dep.Version != "" {
					BuildWickVersion = dep.Version
					break
				}
			}
		}
	}

	// Fill commit and build time from VCS settings embedded by `go build`.
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			if BuildCommit == "unknown" && len(s.Value) >= 7 {
				BuildCommit = s.Value[:7]
			}
		case "vcs.time":
			if BuildTime == "unknown" {
				BuildTime = s.Value
			}
		}
	}
}

// RegisterTool adds a tool instance to the registry. One call = one
// card on the home grid; call again with a different meta.Key (and, if
// you want, a different cfg) to register a second instance backed by
// the same RegisterFunc.
//
//	app.RegisterTool(
//	    tool.Tool{Key: "convert-text", Name: "Convert Text", Icon: "Aa"},
//	    converttext.Config{InitText: "hello world"},
//	    converttext.Register,
//	)
//
// cfg is a typed struct whose exported fields carry `wick:"..."` tags.
// Wick reflects it once here into `configs` rows scoped to meta.Key —
// handlers read the live values via c.Cfg(...) at request time.
func RegisterTool[C any](meta tool.Tool, cfg C, register tool.RegisterFunc) {
	tools.Register(tool.Module{
		Meta:     meta,
		Configs:  entity.StructToConfigs(cfg),
		Register: register,
	})
}

// RegisterToolNoConfig is the variant for tools that have nothing to
// configure at runtime — e.g. external redirect links. Equivalent to
// RegisterTool with an empty struct{} cfg.
func RegisterToolNoConfig(meta tool.Tool, register tool.RegisterFunc) {
	tools.Register(tool.Module{
		Meta:     meta,
		Register: register,
	})
}

// RegisterJob adds a downstream background job to the registry. One
// call = one row in the jobs table; call again with a different
// meta.Key (and, if you want, a different cfg) to register a second
// scheduled instance backed by the same RunFunc. The job is seeded on
// first boot with meta.DefaultCron; admins override from /manager/jobs.
//
//	app.RegisterJob(
//	    job.Meta{Key: "auto-get-data", Name: "Auto Get Data", Icon: "🌐", DefaultCron: "*/30 * * * *"},
//	    autogetdata.Config{Endpoint: "https://api.example.com"},
//	    autogetdata.Run,
//	)
//
// cfg is a typed struct whose exported fields carry `wick:"..."` tags.
// Wick reflects it once here into `configs` rows scoped to meta.Key —
// Run reads live values via job.FromContext(ctx).Cfg(...). Pass an
// empty struct{}{} when the job has no runtime-editable knobs.
func RegisterJob[C any](meta job.Meta, cfg C, run job.RunFunc) {
	jobs.Register(job.Module{
		Meta:    meta,
		Configs: entity.StructToConfigs(cfg),
		Run:     run,
	})
}

// RegisterJobNoConfig is the variant for jobs that have nothing to
// configure at runtime. Equivalent to RegisterJob with an empty
// struct{} cfg.
func RegisterJobNoConfig(meta job.Meta, run job.RunFunc) {
	jobs.Register(job.Module{
		Meta: meta,
		Run:  run,
	})
}

// RegisterConnector adds a connector definition to the registry. One
// call = one Go module wired up to wick's MCP layer; per-instance rows
// (credentials, labels, tags) are created later from the admin UI and
// stored in the connector_instances table.
//
//	app.RegisterConnector(
//	    loki.Meta(),
//	    loki.Creds{},          // typed credential struct, reflected for the form
//	    loki.Operations(),     // []connector.Category, ops grouped under titled sections
//	)
//
// creds is a typed struct whose exported fields carry `wick:"..."` tags
// and represent per-instance credential / endpoint values shared across
// every operation of this connector. categories is the connector's
// operations grouped into titled sections (see connector.Cat); each op is
// one named action (one MCP tool per op per instance) with its own input
// schema and ExecuteFunc. Group() flattens them into the Module's flat op
// list + the section metadata the admin UI renders. Pass an empty
// struct{}{} for creds when the connector has no credentials.
func RegisterConnector[C any](meta connector.Meta, creds C, categories []connector.Category) {
	connectors.Register(connector.Module{
		Meta:       meta,
		Configs:    entity.StructToConfigs(creds),
		Operations: categories,
	})
}

// mcpInstallCmd writes this binary's MCP entry into the chosen
// client's config file (Claude Desktop / Cursor / Gemini / Codex /
// Claude Code). Uses os.Executable() so the entry points at the actual
// built binary, not wick itself.
func mcpInstallCmd() *cobra.Command {
	var clientID, name string
	cmd := &cobra.Command{
		Use:   "install",
		Short: "Install this app's MCP entry into a client config",
		Long: `Write {"command": "<this binary>", "args": ["mcp", "serve"]} into
the target MCP client's config file, merging with existing servers.

Clients (--client):
  claude       Claude Desktop
  cursor       Cursor IDE
  gemini       Gemini CLI
  codex        OpenAI Codex CLI
  claude-code  Claude Code (writes ~/.claude.json)
  all          install into every detected client`,
		RunE: func(cmd *cobra.Command, args []string) error {
			cwd, err := os.Getwd()
			if err != nil {
				return err
			}
			if name == "" {
				name = BuildAppName
			}
			fmt.Fprintf(os.Stdout, "%s %s (wick %s)\n", BuildAppName, BuildAppVersion, BuildWickVersion)
			entry, err := mcpconfig.SelfEntry()
			if err != nil {
				return err
			}
			targets, err := mcpconfig.ResolveTargets(cwd, clientID)
			if err != nil {
				return err
			}
			mcpconfig.InstallMany(targets, name, entry, os.Stdout)
			return nil
		},
	}
	cmd.Flags().StringVar(&clientID, "client", "all", "claude | cursor | gemini | codex | claude-code | all")
	cmd.Flags().StringVar(&name, "name", "", "Server name in config (default: directory name)")
	return cmd
}

func mcpUninstallCmd() *cobra.Command {
	var clientID, name string
	cmd := &cobra.Command{
		Use:   "uninstall",
		Short: "Remove this app's MCP entry from a client config",
		RunE: func(cmd *cobra.Command, args []string) error {
			cwd, err := os.Getwd()
			if err != nil {
				return err
			}
			if name == "" {
				name = filepath.Base(cwd)
			}
			targets, err := mcpconfig.ResolveTargets(cwd, clientID)
			if err != nil {
				return err
			}
			mcpconfig.UninstallMany(targets, name, os.Stdout)
			return nil
		},
	}
	cmd.Flags().StringVar(&clientID, "client", "all", "claude | cursor | gemini | codex | claude-code | all")
	cmd.Flags().StringVar(&name, "name", "", "Server name in config (default: directory name)")
	return cmd
}

func uninstallCmd() *cobra.Command {
	var removeMCP bool
	cmd := &cobra.Command{
		Use:   "uninstall",
		Short: "Clean up per-user OS integrations before removing the app",
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := autostart.Disable(BuildAppName); err != nil {
				return err
			}
			fmt.Printf("Removed startup entry: %s\n", autostart.Path(BuildAppName))

			if removeMCP {
				cwd, err := os.Getwd()
				if err != nil {
					return err
				}
				targets, err := mcpconfig.ResolveTargets(cwd, "all")
				if err != nil {
					return err
				}
				mcpconfig.UninstallMany(targets, BuildAppName, os.Stdout)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&removeMCP, "mcp", true, "also remove this app from detected MCP client configs")
	return cmd
}

// Run parses the command-line flags and starts either the HTTP server
// or the background worker. Subcommands:
//
//	server   — run the HTTP server (default)
//	worker   — run the background job worker
//	mcp serve — run MCP server over stdio
//
// bootSelfUpdate runs the headless-service self-update boot sequence:
// inspect any sentinel from a prior apply (log success/stale), apply a
// staged update if one is waiting (re-execs on Linux/macOS — this call
// then never returns), and kick a background download when auto-update
// is enabled. No-op when the build has no release source configured.
//
// ctx is the server context; a download triggered here rides it so a
// shutdown cancels the transfer cleanly.
func bootSelfUpdate(ctx context.Context) {
	if GitHubRepo == "" {
		return // no release source baked in — nothing to do
	}
	appName := appname.Resolve()
	cfg, err := userconfig.Load(appName)
	if err != nil {
		log.Warn().Err(err).Msg("self-update: load userconfig")
		return
	}
	save := func() error { return userconfig.Save(appName, cfg) }
	upd, err := updater.New(&cfg, save, appName, BuildAppVersion, GitHubRepo, GitHubPAT)
	if err != nil {
		log.Warn().Err(err).Msg("self-update: init updater")
		return
	}
	if !upd.Configured() {
		return
	}

	if outcome, oerr := upd.CheckUpdateOutcome(BuildAppVersion); oerr != nil {
		log.Warn().Err(oerr).Msg("self-update: read sentinel")
	} else if outcome != nil {
		switch {
		case outcome.Success:
			log.Info().Str("from", outcome.From).Str("to", outcome.To).Msg("self-update: applied successfully")
			upd.ClearOutcome()
		case outcome.Stale:
			log.Error().Str("from", outcome.From).Str("to", outcome.To).
				Str("installer_log", outcome.InstallerLog).Str("helper_log", outcome.HelperLog).
				Msg("self-update: previous update did not apply — see logs")
			upd.ClearOutcome()
		case outcome.Pending:
			log.Info().Msg("self-update: still in progress, leaving sentinel for next launch")
		default:
			log.Info().Str("reason", outcome.Reason).Msg("self-update: outcome")
			upd.ClearOutcome()
		}
	}

	// Apply a staged update from a prior check/auto-download. On Linux/
	// macOS this re-execs in place and never returns; the new image picks
	// up here again with HasStaged()==false and proceeds to serve.
	if upd.HasStaged() {
		log.Info().Str("version", upd.StagedVersion()).Msg("self-update: applying staged update")
		if err := upd.ApplyStagedAndRestart(); err != nil {
			log.Error().Err(err).Msg("self-update: apply failed — continuing on current binary")
		}
	}

	// Auto-update: download a newer release in the background so it's
	// staged for the next restart. Applying still requires a deliberate
	// restart (boot apply above or the System page button).
	if cfg.AutoUpdate {
		go func() {
			if res, err := upd.CheckNow(ctx); err != nil {
				log.Warn().Err(err).Msg("self-update: background check failed")
			} else if res.Downloaded {
				log.Info().Str("version", res.LatestVersion).Msg("self-update: new version downloaded — restart to apply")
			}
		}()
	}
}

// Blocks until shutdown.
func Run() {
	// Before anything spawns: a Termux glibc loader override in our own env
	// would reach a detached daemon, a graceful-upgrade successor and every
	// provider child (see envscrub/termux.go).
	envscrub.ScrubProcessLoaderEnv()
	defaultPort := config.Load().App.Port
	var port int

	// Wire the release source into the API package so the admin System
	// page can self-update + restart in service mode (`all`). Set once
	// here before any api.NewServer() runs. Empty values (no
	// --release-github-repo at build) leave the web updater unconfigured.
	api.SetReleaseInfo(BuildAppVersion, GitHubRepo, GitHubPAT)
	// Static build metadata for the System page (same trio as wick_info).
	api.SetBuildInfo(BuildWickVersion, BuildCommit, BuildTime)
	root := &cobra.Command{
		Use:   BuildAppName,
		Short: BuildAppName + " " + BuildAppVersion + " (wick " + BuildWickVersion + ")",
		// Setting Version enables `<app> --version` and `<app> -v` for free
		// via cobra. The matching `version` subcommand is registered below
		// so `wick-agent version` works too — the installer's version probe
		// relies on at least one of these returning the embedded version.
		Version: BuildAppVersion,
		Long: BuildAppName + " " + BuildAppVersion + " (wick " + BuildWickVersion + ")" +
			"\n\nRun with no args to launch the system tray on desktops with a GUI." +
			"\nOn headless environments (Termux / SSH / no DISPLAY) use `" + BuildAppName + " start`" +
			"\nfor a background daemon, or one of the foreground subcommands.",
		RunE: func(cmd *cobra.Command, args []string) error {
			if !env.HasGUI() {
				fmt.Fprintf(os.Stderr,
					"Headless environment detected — tray needs a desktop session.\n"+
						"Use `%s start` for background daemon mode, or `%s all` to run in foreground.\n",
					BuildAppName, BuildAppName)
				return nil
			}
			cwd, err := os.Getwd()
			if err != nil {
				return err
			}
			systemtray.Run(cwd, BuildAppName, BuildAppVersion, BuildWickVersion, BuildCommit, BuildTime, GitHubRepo, GitHubPAT)
			return nil
		},
	}
	root.AddGroup(
		&cobra.Group{ID: "daemon", Title: "Daemon (background):"},
		&cobra.Group{ID: "run", Title: "Run (foreground):"},
		&cobra.Group{ID: "tools", Title: "Tools:"},
	)
	// Override the default cobra version template (just "{{.Version}}\n")
	// so `<app> --version` produces "<app> version vX.Y.Z (wick vA.B.C)"
	// — a single line the installer's probe_version can grep against the
	// resolved release tag.
	root.SetVersionTemplate("{{.Name}} version " + BuildAppVersion + " (wick " + BuildWickVersion + ")\n")

	versionCmd := &cobra.Command{
		Use:   "version",
		Short: "Print " + BuildAppName + " version",
		Run: func(cmd *cobra.Command, args []string) {
			fmt.Println(BuildAppName + " version " + BuildAppVersion + " (wick " + BuildWickVersion + ")")
		},
	}

	var serverHost string
	var serverLocalhost bool
	serverCmd := &cobra.Command{
		Use:   "server",
		Short: "Run web server",
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := applyHostFlags(serverHost, serverLocalhost); err != nil {
				return err
			}
			userconfig.ResolveDBPath(BuildAppName, "")
			userconfig.ResolvePort(0)
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			ctx = log.With().Str("component", "server").Logger().WithContext(ctx)
			return api.NewServer().Run(ctx, port)
		},
	}
	serverCmd.Flags().IntVar(&port, "port", defaultPort, "Listen on given port (env: PORT)")
	serverCmd.Flags().StringVar(&serverHost, "host", "", "Bind interface (e.g. 127.0.0.1, 192.168.1.42) — default empty binds all (env: WICK_HOST)")
	serverCmd.Flags().BoolVar(&serverLocalhost, "localhost", false, "Shortcut for --host 127.0.0.1 — not reachable from LAN")

	workerCmd := &cobra.Command{
		Use:   "worker",
		Short: "Run background job worker",
		RunE: func(cmd *cobra.Command, args []string) error {
			userconfig.ResolveDBPath(BuildAppName, "")
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			ctx = log.With().Str("component", "worker").Logger().WithContext(ctx)
			return worker.NewServer().Run(ctx)
		},
	}

	var allHost string
	var allLocalhost bool
	allCmd := &cobra.Command{
		Use:   "all",
		Short: "Run web server and cron scheduler in one process (single-node)",
		RunE: func(cmd *cobra.Command, args []string) error {
			// This reaches the inherited daemon log before logfiles.Setup.
			// It distinguishes a tableflip child that died during command
			// bootstrap from one that reached the normal server lifecycle logs.
			_, _ = fmt.Fprintf(os.Stderr, "%s daemon bootstrap entered pid=%d\n", time.Now().Format(time.RFC3339), os.Getpid())
			if err := applyHostFlags(allHost, allLocalhost); err != nil {
				return err
			}
			userconfig.ResolveDBPath(BuildAppName, "")
			userconfig.ResolvePort(0)
			// Self-register the running PID + spawn source so `status` /
			// `stop` report accurately no matter who launched us — systemd
			// (INVOCATION_ID set), the `start` daemon parent, or a direct
			// foreground run. Without this, a systemd-spawned `all` left no
			// PID file and `status` wrongly said "not running".
			if dp, err := daemon.ResolvePaths(BuildAppName); err == nil {
				_ = daemon.SelfRegister(dp, daemon.DetectSource())
			}
			// Split component logs into app/server/worker/mcp dated files
			// under ~/.<appName>/logs/, matching tray mode. Daemon parent
			// still redirects child stdout/stderr to the dated
			// logs/daemon-YYYY-MM-DD.log as a safety net for panics that
			// fire before this point.
			serverLogger := log.With().Str("component", "server").Logger()
			workerLogger := log.With().Str("component", "worker").Logger()
			if ls, cleanup, err := logfiles.Setup(BuildAppName, 0); err == nil {
				defer cleanup()
				serverLogger = ls.Server
				workerLogger = ls.Worker
				// A graceful upgrade forks a successor; it must inherit the
				// real stdio, not the log pipes we just installed.
				upgrade.SpawnWrapper = logfiles.WithOriginalStdio
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			signals := make(chan os.Signal, 1)
			signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
			defer signal.Stop(signals)
			ctx = serverLogger.WithContext(ctx)
			go func() {
				select {
				case sig := <-signals:
					serverLogger.Info().Str("signal", sig.String()).Int("pid", os.Getpid()).Msg("daemon received shutdown signal")
					cancel()
				case <-ctx.Done():
				}
			}()
			serverLogger.Info().Int("pid", os.Getpid()).Str("source", string(daemon.DetectSource())).Msg("daemon process started")

			// Self-update boot, headless service edition (mirrors the tray
			// boot path in internal/systemtray). On Linux/macOS the swap
			// re-execs in place via syscall.Exec, so the daemon PID is
			// preserved and `status`/`stop` keep working after an apply.
			bootSelfUpdate(ctx)

			srv := api.NewServer()

			schedCtx := workerLogger.WithContext(ctx)
			// Auto-respawn loop. RunScheduler should only return when
			// schedCtx is cancelled; any other return is treated as a
			// crash and restarted with backoff so a transient DB blip
			// doesn't silently disable cron until the next deploy.
			go func() {
				const (
					backoffStart = 2 * time.Second
					backoffMax   = 30 * time.Second
				)
				backoff := backoffStart
				for {
					if err := worker.RunScheduler(schedCtx, srv.JobsSvc()); err != nil {
						log.Error().Err(err).Msg("worker scheduler exited with error — respawning")
					} else if schedCtx.Err() != nil {
						return
					} else {
						log.Warn().Msg("worker scheduler exited without error — respawning")
					}
					select {
					case <-schedCtx.Done():
						return
					case <-time.After(backoff):
					}
					backoff *= 2
					if backoff > backoffMax {
						backoff = backoffMax
					}
				}
			}()

			return srv.Run(ctx, port)
		},
	}
	allCmd.Flags().IntVar(&port, "port", defaultPort, "Listen on given port (env: PORT)")
	allCmd.Flags().StringVar(&allHost, "host", "", "Bind interface (e.g. 127.0.0.1, 192.168.1.42) — default empty binds all (env: WICK_HOST)")
	allCmd.Flags().BoolVar(&allLocalhost, "localhost", false, "Shortcut for --host 127.0.0.1 — not reachable from LAN")

	mcpCmd := &cobra.Command{
		Use:   "mcp",
		Short: "MCP server commands",
	}
	mcpServeCmd := &cobra.Command{
		Use:   "serve",
		Short: "Run MCP server over stdio (for Claude Desktop, Cursor, etc.)",
		Run: func(cmd *cobra.Command, args []string) {
			api.RunMCPStdio(BuildAppVersion, BuildCommit, BuildTime)
		},
	}
	mcpCmd.AddCommand(mcpServeCmd, mcpInstallCmd(), mcpUninstallCmd())

	trayCmd := &cobra.Command{
		Use:   "tray",
		Short: "Run system tray UI: start/stop server, install MCP",
		RunE: func(cmd *cobra.Command, args []string) error {
			cwd, err := os.Getwd()
			if err != nil {
				return err
			}
			systemtray.Run(cwd, BuildAppName, BuildAppVersion, BuildWickVersion, BuildCommit, BuildTime, GitHubRepo, GitHubPAT)
			return nil
		},
	}

	// Group foreground run commands.
	serverCmd.GroupID = "run"
	workerCmd.GroupID = "run"
	allCmd.GroupID = "run"

	// Group tools.
	mcpCmd.GroupID = "tools"
	trayCmd.GroupID = "tools"

	// Daemon (background) commands — start/stop/restart/status using a
	// PID file under userconfig.Dir. Lets headless boxes (Termux, SSH
	// servers, Linux without DISPLAY) run wick without a system tray
	// or manual `nohup &` shell tricks.
	startCmd := daemonStartCmd()
	stopCmd := daemonStopCmd()
	restartCmd := daemonRestartCmd()
	reloadCmd := daemonReloadCmd()
	statusCmd := daemonStatusCmd()
	svcCmd := serviceCmd()
	startCmd.GroupID = "daemon"
	stopCmd.GroupID = "daemon"
	restartCmd.GroupID = "daemon"
	reloadCmd.GroupID = "daemon"
	statusCmd.GroupID = "daemon"
	svcCmd.GroupID = "daemon"

	root.AddCommand(
		serverCmd, workerCmd, allCmd,
		startCmd, stopCmd, restartCmd, reloadCmd, statusCmd, svcCmd,
		mcpCmd, trayCmd,
		configCmd(), pqwrap.Command(), pluginCmd(), uninstallCmd(),
		versionCmd,
		agentExecCmd(),
		agentChannelCmd(),
		codemodeCmd(),
	)

	if err := root.Execute(); err != nil {
		// A command may name the exit code it wants. Scripts branch on
		// those — "the token expired" and "wick is unreachable" are
		// different problems and a single exit 1 makes a build script guess
		// between them — and they print plainly rather than as a log line
		// nobody pipes anywhere.
		var coded interface{ ExitCode() int }
		if errors.As(err, &coded) {
			fmt.Fprintln(os.Stderr, "error: "+err.Error())
			os.Exit(coded.ExitCode())
		}
		log.Fatal().Msgf("failed run app: %s", err.Error())
	}
}

// applyHostFlags resolves the --host / --localhost pair to a single
// WICK_HOST env value the server reads at bind time. --host wins when
// both are set (explicit IP beats the shortcut); --localhost alone is
// 127.0.0.1; nothing set leaves WICK_HOST untouched so the default
// bind-all behavior survives.
func applyHostFlags(host string, localhost bool) error {
	switch {
	case host != "":
		_ = os.Setenv("WICK_HOST", host)
	case localhost:
		_ = os.Setenv("WICK_HOST", "127.0.0.1")
	}
	return nil
}
