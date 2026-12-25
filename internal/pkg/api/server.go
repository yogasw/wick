package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	_ "net/http/pprof" // opt-in profiling endpoints, served on loopback only (see WICK_PPROF in Run)
	neturl "net/url"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/yogasw/wick/internal/accesstoken"
	"github.com/yogasw/wick/internal/admin"
	adminview "github.com/yogasw/wick/internal/admin/view"
	"github.com/yogasw/wick/internal/agents/a2aserver"
	"github.com/yogasw/wick/internal/agents/agentctl"
	"github.com/yogasw/wick/internal/agents/airouter"
	"github.com/yogasw/wick/internal/agents/askuser"
	agentchannels "github.com/yogasw/wick/internal/agents/channels"
	agentrest "github.com/yogasw/wick/internal/agents/channels/rest"
	channelsetup "github.com/yogasw/wick/internal/agents/channels/setup"
	slackch "github.com/yogasw/wick/internal/agents/channels/slack"
	telegramch "github.com/yogasw/wick/internal/agents/channels/telegram"
	agentconfig "github.com/yogasw/wick/internal/agents/config"
	"github.com/yogasw/wick/internal/agents/delegation"
	agentevent "github.com/yogasw/wick/internal/agents/event"
	"github.com/yogasw/wick/internal/agents/gate"
	agentgate "github.com/yogasw/wick/internal/agents/gate"
	agentnotes "github.com/yogasw/wick/internal/agents/notes"
	agentpool "github.com/yogasw/wick/internal/agents/pool"
	agentproject "github.com/yogasw/wick/internal/agents/project"
	"github.com/yogasw/wick/internal/agents/promptguard"
	"github.com/yogasw/wick/internal/agents/provider"
	"github.com/yogasw/wick/internal/agents/provider/managedbin"
	ompprovider "github.com/yogasw/wick/internal/agents/provider/omp"
	"github.com/yogasw/wick/internal/agents/provider/oomscore"
	opencodeprovider "github.com/yogasw/wick/internal/agents/provider/opencode"
	wickprovider "github.com/yogasw/wick/internal/agents/provider/wick"
	"github.com/yogasw/wick/internal/agents/providersync"
	agentregistry "github.com/yogasw/wick/internal/agents/registry"
	"github.com/yogasw/wick/internal/agents/resourceguard"
	"github.com/yogasw/wick/internal/agents/schedule"
	agentsession "github.com/yogasw/wick/internal/agents/session"
	"github.com/yogasw/wick/internal/agents/sessionlink"
	"github.com/yogasw/wick/internal/agents/sessionworkspace"
	agentskills "github.com/yogasw/wick/internal/agents/skills"
	"github.com/yogasw/wick/internal/agents/skillsync"
	"github.com/yogasw/wick/internal/agents/storage"
	"github.com/yogasw/wick/internal/agents/store"
	"github.com/yogasw/wick/internal/agents/team"
	"github.com/yogasw/wick/internal/agents/terminal"
	"github.com/yogasw/wick/internal/agents/ticket"
	"github.com/yogasw/wick/internal/agents/ticketprompt"
	"github.com/yogasw/wick/internal/agents/todoprompt"
	"github.com/yogasw/wick/internal/credentialpause"
	// systemprompt "github.com/yogasw/wick/internal/agents/system-prompt" // disabled: ConnectorCatalog injection (see ConnectorCatalogLoader below)
	"github.com/yogasw/wick/internal/agents/aigen"
	"github.com/yogasw/wick/internal/agents/clitoken"
	"github.com/yogasw/wick/internal/agents/teamlink"
	"github.com/yogasw/wick/internal/agents/usagereport"
	wf "github.com/yogasw/wick/internal/agents/workflow"
	wfguard "github.com/yogasw/wick/internal/agents/workflow/guard"
	wfnodes "github.com/yogasw/wick/internal/agents/workflow/nodes"
	wfprovider "github.com/yogasw/wick/internal/agents/workflow/provider"
	wfsetup "github.com/yogasw/wick/internal/agents/workflow/setup"
	wfstate "github.com/yogasw/wick/internal/agents/workflow/state"
	wftrigger "github.com/yogasw/wick/internal/agents/workflow/trigger"
	"github.com/yogasw/wick/internal/agents/workflow/wftest"
	"github.com/yogasw/wick/internal/appname"
	"github.com/yogasw/wick/internal/bookmark"
	"github.com/yogasw/wick/internal/buildsource"
	"github.com/yogasw/wick/internal/channelidentity"
	"github.com/yogasw/wick/internal/codemode"
	"github.com/yogasw/wick/internal/configs"
	"github.com/yogasw/wick/internal/connectors"
	customconn "github.com/yogasw/wick/internal/connectors/custom"
	customconnector "github.com/yogasw/wick/internal/connectors/customconnector"
	dtconn "github.com/yogasw/wick/internal/connectors/datatables"
	notesconn "github.com/yogasw/wick/internal/connectors/notes"
	"github.com/yogasw/wick/internal/connectors/notifications"
	connplugin "github.com/yogasw/wick/internal/connectors/plugin"
	sourceconn "github.com/yogasw/wick/internal/connectors/source"
	subagents "github.com/yogasw/wick/internal/connectors/sub-agents"
	teamagentsconn "github.com/yogasw/wick/internal/connectors/team-agents"
	teamlinkconn "github.com/yogasw/wick/internal/connectors/team-link"
	ticketconn "github.com/yogasw/wick/internal/connectors/tickets"
	"github.com/yogasw/wick/internal/connectors/wickmanager"
	wfconn "github.com/yogasw/wick/internal/connectors/workflow"
	"github.com/yogasw/wick/internal/credreq"
	"github.com/yogasw/wick/internal/enc"
	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/health"
	"github.com/yogasw/wick/internal/home"
	"github.com/yogasw/wick/internal/initcreds"
	"github.com/yogasw/wick/internal/jobrunner"
	"github.com/yogasw/wick/internal/jobs"
	connectorrunspurge "github.com/yogasw/wick/internal/jobs/connector-runs-purge"
	connectorrunsreaper "github.com/yogasw/wick/internal/jobs/connector-runs-reaper"
	jobplugin "github.com/yogasw/wick/internal/jobs/plugin"
	providerstorageretention "github.com/yogasw/wick/internal/jobs/provider-storage-retention"
	providerstoragesync "github.com/yogasw/wick/internal/jobs/provider-storage-sync"
	sessionconnectorsexpiry "github.com/yogasw/wick/internal/jobs/session-connectors-expiry"
	"github.com/yogasw/wick/internal/login"
	"github.com/yogasw/wick/internal/manager"
	"github.com/yogasw/wick/internal/mcp"
	mcphandlers "github.com/yogasw/wick/internal/mcp/handlers"
	"github.com/yogasw/wick/internal/metrics"
	"github.com/yogasw/wick/internal/oauth"
	"github.com/yogasw/wick/internal/pkg/config"
	"github.com/yogasw/wick/internal/pkg/daemon"
	"github.com/yogasw/wick/internal/pkg/memreport"
	"github.com/yogasw/wick/internal/pkg/postgres"
	"github.com/yogasw/wick/internal/pkg/pwa"
	"github.com/yogasw/wick/internal/pkg/skins"
	"github.com/yogasw/wick/internal/pkg/spa"
	"github.com/yogasw/wick/internal/pkg/sysmem"
	"github.com/yogasw/wick/internal/pkg/ui"
	"github.com/yogasw/wick/internal/pkg/upgrade"
	pluginreplace "github.com/yogasw/wick/internal/plugins/replace"
	pluginsource "github.com/yogasw/wick/internal/plugins/source"
	"github.com/yogasw/wick/internal/pqwrap"
	"github.com/yogasw/wick/internal/processctl"
	serviceplugin "github.com/yogasw/wick/internal/services/plugin"
	"github.com/yogasw/wick/internal/skinstate"
	"github.com/yogasw/wick/internal/skinsweb"
	"github.com/yogasw/wick/internal/sso"
	"github.com/yogasw/wick/internal/startupscript"
	"github.com/yogasw/wick/internal/tags"
	"github.com/yogasw/wick/internal/tools"
	agentstool "github.com/yogasw/wick/internal/tools/agents"
	encfieldstool "github.com/yogasw/wick/internal/tools/encfields"
	toolplugin "github.com/yogasw/wick/internal/tools/plugin"
	providerstoragetool "github.com/yogasw/wick/internal/tools/provider-storage"
	"github.com/yogasw/wick/internal/updater"
	"github.com/yogasw/wick/internal/userconfig"
	pkgentity "github.com/yogasw/wick/pkg/entity"
	"github.com/yogasw/wick/pkg/job"
	wickplugin "github.com/yogasw/wick/pkg/plugin"
	"github.com/yogasw/wick/pkg/tool"
	"github.com/yogasw/wick/web"

	"github.com/google/uuid"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"gorm.io/gorm"
)

// Release-info package vars hold the GitHub release source for the web
// self-updater. They are set once from app.main (which owns the ldflag-
// injected app.GitHubRepo / app.GitHubPAT / app.BuildAppVersion) before
// NewServer runs. Empty values leave the updater unconfigured, so the
// admin System page renders a "not configured" state and never offers
// check/apply. Kept here (not in a struct param) so NewServer's zero-arg
// signature — relied on by every caller and test — stays unchanged.
var (
	releaseAppVersion string
	releaseRepo       string
	releasePAT        string

	// Build metadata shown on the System page (same fields as wick_info).
	// Set alongside the release info from app.main.
	buildWickVersion string
	buildCommit      string
	buildTime        string
)

// SetReleaseInfo wires the release source for the web self-updater.
// Call before NewServer. currentVersion is the running binary's version
// string (e.g. app.BuildAppVersion); repo is "owner/repo"; pat is the
// read-only download token (may be empty for public repos).
func SetReleaseInfo(currentVersion, repo, pat string) {
	releaseAppVersion = currentVersion
	releaseRepo = repo
	releasePAT = pat
}

// SetBuildInfo wires the static build metadata shown on the System page
// (wick version, commit, build time) — the same trio wick_info reports.
// Call before NewServer.
func SetBuildInfo(wickVersion, commit, builtAt string) {
	buildWickVersion = wickVersion
	buildCommit = commit
	buildTime = builtAt
}

// genMCPInternalToken returns a random per-boot secret (in-memory only)
// authenticating agent spawns to the loopback MCP server.
func genMCPInternalToken() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return ""
	}
	return hex.EncodeToString(b)
}

// wfListerAdapter wraps a workflow service.Service to satisfy admin.WorkflowLister.
type wfListerAdapter struct {
	svc interface {
		List() ([]string, error)
		Load(id string) (wf.Workflow, error)
	}
}

func (a wfListerAdapter) List() ([]string, error) { return a.svc.List() }
func (a wfListerAdapter) LoadInfo(id string) (admin.WorkflowInfo, error) {
	w, err := a.svc.Load(id)
	if err != nil {
		return admin.WorkflowInfo{}, err
	}
	return admin.WorkflowInfo{Name: w.Name, CreatedBy: w.CreatedBy}, nil
}

func NewServer() *Server {
	cfg := config.Load()

	// Log the runtime mode so first-boot debugging is straightforward —
	// "stdout banner missing the password? logs going to the wrong file?"
	// usually traces back to whether WICK_TRAY=1 was set by the spawning
	// process. App / Server names are part of the line so per-app data
	// dir mismatches (APP_NAME unset, name typo) are obvious too.
	log.Info().
		Bool("tray", os.Getenv("WICK_TRAY") == "1").
		Str("app_name", appname.Resolve()).
		Msg("server: runtime mode")

	if pqwrap.RemoteRequired() {
		if _, err := pqwrap.Load(); err != nil {
			log.Fatal().Err(err).Msg("workspace RKMS boot locked")
		}
	}
	db := postgres.NewGORM(cfg.Database)
	postgres.Migrate(db)

	syncMgr := providersync.New(db)

	// Startup restore is deferred to after configsSvc.Bootstrap so the
	// verbose_logs config row exists when we read it (see below).

	// Built-in maintenance jobs whose RunFunc captures *gorm.DB are
	// registered here, after DB init, before validation + the jobs.All()
	// loops below. Mirrors the call in internal/pkg/worker.NewServer
	// so both processes share the same registry view.
	connectorrunspurge.Register(db)
	connectorrunsreaper.Register(db)
	sessionconnectorsexpiry.Register()
	providerstoragesync.Register(syncMgr)
	providerstorageretention.Register(syncMgr)

	// Static built-in modules every wick app gets by default — agents
	// tool plus the github / httprest connectors. cmd/lab additionally
	// registers Lab samples (convert-text, crudcrud, sample-post) from
	// its own main; downstream user apps see only Builtins here.
	// All three are idempotent on Meta.Key: a downstream main.go can
	// re-register the same key without producing duplicates.
	tools.RegisterBuiltins()
	jobs.RegisterBuiltins()

	// Job plugins (plugins/jobs/<key>) register like built-in jobs, before
	// validation and the configs bootstrap so their config rows get seeded.
	jobPluginStore := connplugin.NewStateStore(db)
	if n := jobplugin.Load(connplugin.KindDir(wickplugin.KindJob), jobPluginStore.Enabled, jobPluginStore.Record); n > 0 {
		log.Info().Int("plugins", n).Msg("job plugins: loaded")
	}
	// Tool plugins (plugins/tools/<key>) register like built-in tools whose
	// routes reverse-proxy to the plugin process (spawned on first use).
	toolPlugins := toolplugin.NewPool()
	// validatePluginModule is the live path's check: a plugin it refuses
	// (key of a built-in, bad meta, bad routes) shows Error and is skipped,
	// it never stops the boot.
	if n := toolPlugins.Load(connplugin.KindDir(wickplugin.KindTool), jobPluginStore.EnabledErr, jobPluginStore.Record, tools.Register, validatePluginModule); n > 0 {
		log.Info().Int("plugins", n).Msg("tool plugins: loaded")
	}
	// toolPlugins.Start (keep_warm spawns) waits for startHostAPI below so
	// those processes are born with the Host API env and broker.
	home.PluginVersions = toolPlugins.Version

	// A job/tool that declares Replaces (a plugin extracted from a built-in)
	// takes over the old key: the old module is unregistered and its config,
	// schedule and access are migrated once — before the bootstraps below
	// seed rows, so the new key starts with the old data.
	// toolsBeforeReplace keeps the replaced tools so disabling the plugin
	// that replaced one brings it back live (liveToolSink).
	toolsBeforeReplace := tools.All()
	replacePairs := pluginreplace.Prepare(jobs.All(), tools.All(), jobs.Unregister, tools.Unregister)
	pluginreplace.New(db).ApplyAll(context.Background(), replacePairs)

	// ── Tool modules (discover first so their Specs feed into the
	// config bootstrap below) ──────────────────────────────────────
	modules := tools.All()
	if err := tool.ValidateModules(modules); err != nil {
		log.Fatal().Msgf("%s", err.Error())
	}
	if err := job.ValidateJobs(jobs.All()); err != nil {
		log.Fatal().Msgf("%s", err.Error())
	}

	// ── Runtime config (cached) ─────────────────────────────────
	// Bootstrap reconciles the app-level defaults with the `configs`
	// table, auto-generating session_secret on first boot. Each tool
	// module carries its pre-reflected Configs (Owner = meta.Key is
	// stamped here) so per-module rows are seeded in the same pass.
	configsSvc := configs.NewService(db)
	// Operator prompts and Team instructions keep a version history: every
	// write of a managed row, whichever door it came through, is recorded
	// with the writer the context carries.
	promptGuard := promptguard.New(db, configsSvc)
	configsSvc.SetChangeHook(func(ctx context.Context, owner, key, before, after string) {
		actor := promptguard.Actor{}
		if u := login.GetUser(ctx); u != nil {
			actor.UserID, actor.Name = u.ID, u.Name
			if actor.Name == "" {
				actor.Name = u.Email
			}
		}
		promptGuard.OnConfigChange(ctx, owner, key, before, after, actor)
	})
	team.SetPromptHook(promptGuard.OnTeamPrompt)
	toolPlugins.PublicBase = func() string { return strings.TrimRight(configsSvc.AppURL(), "/") }
	var extraConfigs []entity.Config
	for _, m := range modules {
		for _, row := range m.Configs {
			row.Owner = m.Meta.Key
			extraConfigs = append(extraConfigs, row)
		}
	}
	for _, jm := range jobs.All() {
		for _, row := range jm.Configs {
			row.Owner = jm.Meta.Key
			extraConfigs = append(extraConfigs, row)
		}
	}
	if err := configsSvc.Bootstrap(context.Background(), extraConfigs...); err != nil {
		log.Fatal().Msgf("configs bootstrap: %s", err.Error())
	}

	connectors.RegisterProfile(configsSvc.Profile())
	// file_io.* admin settings, read per write so edits apply live.
	connectors.SetFileSettingLoader(configsSvc.Get)

	pluginStore := connplugin.NewStateStore(db)
	var pluginMgr *connplugin.Manager
	if mgr, n, err := connplugin.Load(connplugin.DefaultDir(), 5*time.Minute, pluginStore.Enabled); err != nil {
		log.Warn().Err(err).Msg("connector plugins: load failed")
	} else if mgr != nil {
		mgr.PublicBase = configsSvc.AppURL
		mgr.SetDNSServersLoader(func() string { return configsSvc.Get(configs.KeyDNSServers) })
		log.Info().Int("plugins", n).Msg("connector plugins: loaded")
		pluginMgr = mgr
		// WarmUp waits for startHostAPI below (Host API env + broker).
	}

	// Seed connector_oauth:slack rows for the generic connector OAuth framework.
	// The manager reads/writes these at owner="connector_oauth:slack" so they
	// are namespaced per-connector and don't collide with other connectors.
	if err := configsSvc.EnsureOwned(context.Background(), "connector_oauth:slack",
		entity.Config{Key: "client_id", Description: "Slack OAuth app Client ID"},
		entity.Config{Key: "client_secret", IsSecret: true, Description: "Slack OAuth app Client Secret"},
	); err != nil {
		log.Warn().Err(err).Msg("configs: seed connector_oauth:slack rows failed")
	}
	// Seed from env on first boot only — once the row exists in the DB
	// the admin UI is the only way to change it. When APP_NAME is unset,
	// fall back to the resolved app brand (appname.Resolve(): ldflag →
	// wick.yml → exe name) so each build (wick-agent, wick-lab, …) gets a
	// distinct display name + PWA identity out of the box instead of every
	// instance sharing the generic "Wick Mini Tools" default — which made
	// two local instances collide on PWA install + cookie scope.
	if configsSvc.AppName() == configs.DefaultAppName {
		seedName := cfg.App.Name
		if seedName == "" {
			seedName = appname.Resolve()
		}
		if seedName != "" && seedName != configs.DefaultAppName {
			if err := configsSvc.Set(context.Background(), configs.KeyAppName, seedName); err != nil {
				log.Warn().Msgf("seed app_name: %s", err.Error())
			}
		}
	}
	if configsSvc.AppURL() == "" && cfg.App.URL != "" {
		if err := configsSvc.Set(context.Background(), configs.KeyAppURL, cfg.App.URL); err != nil {
			log.Warn().Msgf("seed app_url: %s", err.Error())
		}
	}

	// ── SSO providers (cached, hot-reloadable) ─────────────────
	ssoSvc := sso.NewService(db)
	if err := ssoSvc.Bootstrap(context.Background()); err != nil {
		log.Fatal().Msgf("sso bootstrap: %s", err.Error())
	}

	// ── Auth ────────────────────────────────────────────────────
	authSvc := login.NewService(db, cfg.App.AdminEmails)
	authMidd := login.NewMiddleware(authSvc, configsSvc)
	authHandler := login.NewHandler(authSvc, authMidd, ssoSvc, configsSvc)

	// ── Health Check ───────────────────────────────────────────────
	healthRepo := health.NewRepository(db)
	healthSvc := health.NewService(healthRepo)
	healthHandler := health.NewHttpHandler(healthSvc)

	// One-shot: create the default admin only when no admin user exists yet.
	// When APP_ADMIN_PASSWORD is empty, the service auto-generates a 5-word
	// passphrase and returns it so we can persist it to INITIAL_CREDENTIALS
	// for the operator to recover. Empty return = no seeding happened
	// (admins already exist) or env-supplied password (operator already
	// knows it).
	envPassword := cfg.App.AdminPassword
	if envPassword == "admin" {
		// Treat the historical default as "no explicit password" so
		// installer-style runs get a real auto-generated secret instead
		// of the well-known "admin".
		envPassword = ""
	}
	if generated := authSvc.BootstrapAdmin(context.Background(), envPassword, configsSvc.AdminPasswordChanged()); generated != "" {
		appName := appname.Resolve()
		seedEmail := strings.SplitN(cfg.App.AdminEmails, ",", 2)[0]
		seedEmail = strings.TrimSpace(seedEmail)
		path, werr := initcreds.Write(appName, seedEmail, generated, configsSvc.AppURL())
		if werr != nil {
			log.Warn().Err(werr).Msg("write initial credentials")
		}
		// Print the credentials inline only on headless / CLI runs —
		// useful for Linux servers / docker logs / systemd journal
		// where the operator can't see a tray menu. Tray builds set
		// WICK_TRAY=1 and pipe stdout to the app log, so printing the
		// password there would leak it to disk; the tray surface (file
		// path + menu item) is enough.
		if os.Getenv("WICK_TRAY") != "1" {
			fmt.Printf("\n  ⚠ Default admin created — credentials saved to %s\n", path)
			fmt.Printf("  → Email:            %s\n", seedEmail)
			fmt.Printf("  → Default password: %s\n", generated)
		} else {
			fmt.Printf("\n  ⚠ Default admin created — credentials saved to %s\n", path)
		}
	}

	// ── Jobs (background workers) ────────────────────────────────
	jobsSvc := manager.NewServiceFromDB(db)
	jobsSvc.SetConfigReader(configsSvc)
	jobsSvc.SetHidden(pluginreplace.IsReplaced)
	if err := jobsSvc.Bootstrap(context.Background(), jobs.All()); err != nil {
		log.Fatal().Msgf("jobs bootstrap: %s", err.Error())
	}

	// Boot force-restore: DB is source of truth on first start after a
	// container restart (no-volume env). Skipped when the
	// provider-storage-sync job is disabled — multi-server setups run
	// only one syncing instance; the others must not restore over a
	// file system they don't own.
	//
	// Runs in a goroutine so a large source set (thousands of files)
	// doesn't block server startup. The HTTP layer comes up immediately;
	// restore progress is visible in logs (percentage ticks) and the
	// realtime watcher is armed only after restore completes so it
	// doesn't race the restore writes back into the DB.
	// bootReady gates the HTTP surface behind a "Booting…" page until the
	// async restore + registry reload have finished (see bootGateHandler).
	// Initialised false; the restore goroutine — spawned below, after the
	// agents registry exists so it can reload it — flips it true. When the
	// restore is skipped (env kill switch / disabled job) we flip it true
	// immediately, since there is nothing to wait for.
	// bootGate holds the HTTP surface behind a "Booting…" page until every
	// registered async step finishes. Starts in the "starting" phase; the
	// restore goroutine registers itself and advances the phase to
	// "restoring" before the long file copy.
	bootGate := NewBootGate("starting")

	// ── Encrypted-fields layer (encrypted-fields.md) ───────────────
	// Master key is bootstrapped by the configs service (auto-
	// generated on first boot, vault-overridable via WICK_ENC_KEY).
	// Disable globally with WICK_ENC_DISABLE=true. We initialise this
	// before the connectors service so Bootstrap can wire the cipher
	// in once and Execute is never called without it.
	encSvc, err := enc.NewForDB(configsSvc.EncryptionKey(), db)
	if err != nil {
		log.Fatal().Msgf("enc init: %s", err.Error())
	}
	// Wire the cipher into configs so every IsSecret row is
	// encrypted at rest from this point on. Also migrates any
	// pre-existing plaintext secret rows to ciphertext on next boot.
	if err := encSvc.MigrateStored(db); err != nil {
		log.Fatal().Err(err).Msg("migrate encrypted records")
	}
	if err := encSvc.MigrateFiles(appname.DataDir()); err != nil {
		log.Fatal().Err(err).Msg("migrate encrypted files")
	}
	configsSvc.SetEncryptor(encSvc)
	if err := pwa.EnsurePushConfig(context.Background(), configsSvc); err != nil {
		log.Warn().Err(err).Msg("notification config bootstrap failed")
	}
	pushSvc := pwa.NewPushService(db, configsSvc)
	// New-browser approval pings the person's other devices.
	authMidd.SetNotifier(func(ctx context.Context, userID, title, body, url string) {
		if _, err := pushSvc.SendToUser(ctx, userID, title, body, url); err != nil {
			log.Debug().Err(err).Msg("login: approval push not sent")
		}
	})

	// Channel identities: which chat account belongs to which wick user, so an
	// account notice can be delivered where that person actually is. The
	// notifier fans out over browser push AND every un-paused chat connection;
	// Channels is attached below, once the registry exists.
	channelIdentities := channelidentity.NewStore(db)
	if err := configsSvc.EnsureOwned(context.Background(), channelidentity.AlertConfigOwner, channelidentity.AlertConfigRows()...); err != nil {
		log.Warn().Err(err).Msg("user alert config bootstrap failed")
	}
	channelNotifier := &channelidentity.Notifier{
		Store:  channelIdentities,
		Push:   pushSvc,
		Admins: authSvc,
		AppURL: configsSvc.AppURL,
		AlertTargets: func() string {
			return configsSvc.GetOwned(channelidentity.AlertConfigOwner, channelidentity.AlertConfigTargets)
		},
	}
	// The encfields tool resolves its cipher through a package
	// singleton — built-in tools register from cmd/lab before the DB
	// or enc service exist, so a static Register signature is the
	// cost of doing business. Set once here, before any tool route
	// is mountable.
	encfieldstool.SetService(encSvc)

	// ── Agents (AI agent sessions / pool) ────────────────────────────
	// Bootstrap reads or creates the on-disk layout (~/.wick/agents/) and
	// loads the in-memory registry. Pool is wired with the production
	// ClaudeFactory and the SSE event broadcaster.
	agentsStorageCfg := agentconfig.StorageConfig{
		BaseDir: configsSvc.GetOwned("agents", "base_dir"),
	}
	agentsLayout := agentconfig.NewLayout(agentconfig.ResolveBaseDir(agentsStorageCfg))
	agentsMgr, agentsBootErr := agentregistry.Bootstrap(agentsLayout)
	if agentsBootErr != nil {
		log.Fatal().Msgf("agents bootstrap: %s", agentsBootErr.Error())
	}
	agentsBcast := agentstool.NewBroadcaster()
	// syncSessionMeta reloads one session into the in-memory registry and
	// broadcasts its current title + status over SSE so open tabs update
	// live. Used by wick_set_title (HTTP, in-process) and — relayed via
	// the agentctl refresh_session op — by stdio MCP processes that
	// mutated session meta on disk. Without the broadcast the sidebar
	// would only catch up on the next page load.
	syncSessionMeta := func(sessionID string) {
		if err := agentsMgr.RefreshSession(sessionID); err != nil {
			return
		}
		if sess, ok := agentsMgr.Registry().Session(sessionID); ok {
			agentsBcast.PublishSessionMeta(sessionID, sess.Meta.Label, sess.Meta.TitleCustom, string(sess.Meta.Status))
		}
	}
	agentsSpawnLogger := provider.NewSpawnLogger(agentsLayout.BaseDir)
	// Trim any backlog of spawn logs from before pruning existed so the
	// dir is bounded immediately, not only after the next spawn.
	_ = agentsSpawnLogger.Prune(provider.MaxSpawnLogs)
	// Close out spawns the PREVIOUS wick was watching when it died. Their
	// exit is written by the hook that reaps the subprocess, so a binary
	// swap or a kill leaves the log ending on `start` and every reader
	// believing the spawn is still running. This is the only moment that
	// can be fixed: the process is gone and no one else will ever say so.
	_, _ = agentsSpawnLogger.ReconcileOrphans(nil)

	// Boot restore. Deferred to here (rather than the jobs-bootstrap block
	// above) so the goroutine can capture agentsMgr and reload the registry
	// from disk once files land — otherwise the registry, loaded synchronously
	// at agentregistry.Bootstrap above, scans before restore has written the
	// session/project folders and the sidebar comes up empty. We always log
	// WHY a restore did or didn't run so a "files not restored" report can be
	// diagnosed from logs alone (env kill switch, missing job row, disabled job).
	{
		syncJob, jobErr := jobsSvc.GetJob(context.Background(), providerstoragesync.Key)
		switch {
		case cfg.App.ProviderSyncDisable:
			log.Info().Bool("env_disable", true).
				Msg("providersync: boot restore skipped — WICK_PROVIDERSYNC_DISABLE=true on this instance")
			bootGate.MarkReady("restore skipped: env disable")
		case jobErr != nil:
			log.Warn().Err(jobErr).Str("job", providerstoragesync.Key).
				Msg("providersync: boot restore skipped — could not read sync job row")
			bootGate.MarkReady("restore skipped: job row read error")
		case !syncJob.Enabled:
			log.Info().Str("job", providerstoragesync.Key).Bool("job_enabled", false).
				Msg("providersync: boot restore skipped — sync job is disabled (enable it in Jobs UI to restore on boot)")
			bootGate.MarkReady("restore skipped: job disabled")
		default:
			verboseRestore := configsSvc.GetOwned("provider-storage", "verbose_logs") == "true"
			watcherOn := configsSvc.GetOwned(providerstoragesync.Key, providerstoragesync.CfgWatcherStatus) == "true"
			debounce, _ := strconv.Atoi(configsSvc.GetOwned(providerstoragesync.Key, providerstoragesync.CfgWatcherDebounceMs))
			bootGate.Register("provider-restore")
			go func() {
				// Done on every exit path — a restore failure must not strand
				// the server behind the gate forever.
				defer bootGate.Done("provider-restore")

				// Advance the gate label to the long-running phase.
				bootGate.SetPhase("restoring")

				log.Info().Bool("job_enabled", true).Bool("watcher", watcherOn).
					Msg("providersync: starting boot restore in background — gate page is up, restore continues")

				// Re-parent orphan rows: rewires parent_id from rel_path so that
				// listChildren works even when an ancestor row was previously deleted
				// (drive-letter row rotation, etc.). Idempotent.
				if n, err := postgres.RepairProviderStorageTree(db); err != nil {
					log.Warn().Err(err).Msg("providersync: repair provider_storage tree failed")
				} else if n > 0 {
					log.Info().Int("rows", n).Msg("providersync: repaired orphan provider_storage parent_id")
				}

				if err := syncMgr.RestoreAllForce(context.Background(), verboseRestore); err != nil {
					log.Warn().Err(err).Msg("providersync: startup restore failed")
				}

				if err := encSvc.MigrateFiles(appname.DataDir()); err != nil {
					log.Error().Err(err).Msg("PQ migration of restored files failed, retry on next boot")
				}
				// Restore wrote session/project files straight to disk, bypassing
				// the registry mutators — rescan so the sidebar reflects them.
				if err := agentsMgr.Registry().Reload(); err != nil {
					log.Warn().Err(err).Msg("providersync: registry reload after boot restore failed")
				} else {
					log.Info().Msg("providersync: boot restore complete, registry reloaded")
				}

				if watcherOn {
					if err := syncMgr.EnsureWatcher(context.Background(), debounce); err != nil {
						log.Warn().Err(err).Msg("providersync: watcher start failed")
					}
				}
			}()
		}
	}

	// One-shot migration: the deprecated agents.bypass_permissions checkbox
	// folded into the new GateConfig.PermissionMode dropdown. When the
	// legacy row exists, map its boolean into the new key and drop the
	// old one so the UI only shows the current control.
	if legacy := configsSvc.GetOwned("agents", "bypass_permissions"); legacy != "" {
		mode := "on"
		if legacy == "true" {
			mode = "bypass"
		}
		if cur := configsSvc.GetOwned("agents", "permission_mode"); cur == "" {
			if err := configsSvc.SetOwned(context.Background(), "agents", "permission_mode", mode); err != nil {
				log.Warn().Err(err).Msg("agents: migrate bypass_permissions → permission_mode")
			}
		}
		if err := configsSvc.DeleteOwnedKey(context.Background(), "agents", "bypass_permissions"); err != nil {
			log.Warn().Err(err).Msg("agents: drop legacy bypass_permissions row")
		}
	}

	// One-shot migration: the operator-wide agents.default_project_id
	// dropdown was retired — session cwd now resolves from the session's
	// own project (or a per-session temp dir), and per-user personal
	// projects cover the "landing" case. Reconcile never prunes, so drop
	// the stale row explicitly. Idempotent: no-op once gone.
	if err := configsSvc.DeleteOwnedKey(context.Background(), "agents", "default_project_id"); err != nil {
		log.Warn().Err(err).Msg("agents: drop retired default_project_id row")
	}

	// Resolve the gate binary up front: sibling-of-executable first, embedded
	// extract as backup, PATH lookup as last resort. Failure is non-fatal —
	// gate stays disabled and pool falls back to whitelist-only mode.
	gateConfigEnabled := true
	if v := configsSvc.GetOwned("agents", "gate_enabled"); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			gateConfigEnabled = b
		}
	}
	resolvedGateBin, gateSource, gateBinErr := agentgate.ResolveGateBinaryWithSource(filepath.Join(agentsLayout.BaseDir, "_gate-bin"))
	gateStatus := agentstool.GateStatus{
		Enabled: gateBinErr == nil && gateConfigEnabled,
		Binary:  resolvedGateBin,
		Source:  gateSource,
	}
	switch {
	case !gateConfigEnabled:
		gateStatus.Reason = "disabled via agents.gate_enabled"
		log.Info().Msg("agents gate disabled via config")
	case gateBinErr != nil:
		gateStatus.Reason = gateBinErr.Error()
		log.Warn().Msgf("agents gate disabled: %s", gateBinErr.Error())
	}
	var agentsPool *agentpool.Pool
	channelReg := agentchannels.NewRegistry()
	// Assembles each agent turn and hands it to the mention router. The
	// service is wired in later (delegationSvc does not exist yet), so the
	// observer reads it through a pointer that is nil until then — a turn
	// finishing before the service exists simply is not routed, which is
	// the correct behaviour during boot.
	var delegationSvc *delegation.Service
	// bgSets is the background set channels see (sub-agents + teammates
	// waiting on), built once delegationSvc and the Team hub exist.
	var bgSets *backgroundSets
	turnObserver := delegation.NewTurnObserver(func(sid, agentName, text string) {
		if delegationSvc == nil {
			return
		}
		// Detached: routing must never delay the event fan-out that the
		// UI and the channels are waiting on.
		go delegationSvc.RouteAgentTurn(context.Background(), sid, agentName, text)
	})
	// Per-boot secret: agent spawns use it to reach the live MCP server
	// over loopback instead of cold-starting `wick mcp serve` per run.
	mcpInternalToken := genMCPInternalToken()
	agentsFactory := &agentpool.ClaudeFactory{
		Layout:      agentsLayout,
		RecordRaw:   false,
		MCPToken:    mcpInternalToken,
		SpawnLogger: agentsSpawnLogger,
		OnEvent: func(sid, name string, ev agentevent.AgentEvent) {
			agentsBcast.Publish(sid, name, ev)
			// Output from a restarted agent ends its "Restarting" state.
			if agentsPool != nil && ev.Type != agentevent.Done && ev.Type != agentevent.Error {
				agentsPool.NoteOutput(sid)
			}
			// Name passed through so a sub-agent's relayed progress is labelled
			// with the agent that produced it rather than its session seed.
			channelReg.DispatchAgentEventFrom(sid, name, ev)
			turnObserver.OnEvent(sid, name, ev)
		},
		OnExit: func(sid, name string, reason provider.ExitReason, reasonDetail string) {
			// OnExit fires from the agent reader goroutine — no HTTP ctx
			// in scope here, so request_id is not available. Pool's
			// onAgentExit (called via HandleExit) will use the spawn-time
			// logger it stashed in runEntry, which DOES carry request_id.
			log.Debug().
				Str("component", "lifecycle").
				Str("session", sid).
				Str("agent", name).
				Int("reason", int(reason)).
				Msg("OnExit: publishing synthetic Done + handing to pool")
			// A failover stopping the old process is not the turn's end:
			// the turn carries on (and ends) on the next provider, so no
			// synthetic Done may close a delegation or a channel reply.
			turnEnds, restarting := agentsPool.HandleExitOutcome(sid, name, reason, reasonDetail)
			if !turnEnds {
				return
			}
			doneEv := agentevent.AgentEvent{Type: agentevent.Done}
			// A crash ends the process, not necessarily the turn: the
			// marker lets a waiting delegation keep waiting for a
			// restarted agent, or fail as unfinished, instead of taking
			// the narration so far as the answer.
			bcastDone := doneEv
			if reason == provider.ExitError || reason == provider.ExitOOM {
				bcastDone.Raw = delegation.ExitDoneRaw(restarting)
			}
			// An idle kill the pool is retrying (its messages go to the
			// restarted process) is the same: the turn's answer is still
			// coming. The channel copy carries the marker too, so an A2A
			// task (a Team task) stays working instead of completing empty.
			chanDone := doneEv
			if reason == provider.ExitIdle && restarting {
				bcastDone.Raw = delegation.ExitDoneRaw(true)
				chanDone.Raw = bcastDone.Raw
			}
			// An idle kill whose retries are spent ends the turn with a
			// plain reason, so the waiting side fails saying why instead
			// of closing on an empty answer.
			if reason == provider.ExitIdle && !restarting {
				if why := agentsPool.TakeGiveUp(sid); why != "" {
					bcastDone.Raw = delegation.ExitDoneRawGaveUp(why)
					chanDone.Raw = bcastDone.Raw
				}
			}
			agentsBcast.Publish(sid, name, bcastDone)
			channelReg.DispatchAgentEvent(sid, chanDone)
			// Catches a turn whose real Done never arrived because the
			// agent exited first. Already-flushed turns are a no-op here:
			// the observer drops a Done with an empty buffer.
			turnObserver.OnEvent(sid, name, doneEv)
		},
	}
	maxConc := 2
	// n >= 0 so an explicit 0 (unlimited) is honoured; only a parse error
	// or absent key falls back to the default of 2.
	if n, err := strconv.Atoi(configsSvc.GetOwned("agents", "max_concurrent")); err == nil && n >= 0 {
		maxConc = n
	}
	idleSec := 120
	if n, err := strconv.Atoi(configsSvc.GetOwned("agents", "idle_timeout_sec")); err == nil && n > 0 {
		idleSec = n
	}
	killAfterIdleSec := 0
	if n, err := strconv.Atoi(configsSvc.GetOwned("agents", "kill_after_idle_sec")); err == nil && n >= 0 {
		killAfterIdleSec = n
	}

	agentsFactory.PermissionModeLoader = func() string {
		// Gate master switch off → every sub-policy snaps to its
		// unguarded default; for permission that means "bypass".
		if configsSvc.GetOwned("agents", "gate_enabled") != "true" {
			return "bypass"
		}
		mode := configsSvc.GetOwned("agents", "permission_mode")
		if mode == "" {
			mode = "on"
		}
		return mode
	}
	agentsFactory.SystemPromptLoader = func() string {
		return configsSvc.GetOwned("agents", "system_prompt")
	}
	// Admin-managed security rules: every spawn, right after the
	// immutable rules (see ClaudeFactory.composePrompt).
	agentsFactory.PathGuardBinary = resolvedGateBin
	agentsFactory.PathGuardLoader = func() (string, string) {
		return configsSvc.GetOwned("agents", "path_guard"), configsSvc.GetOwned("agents", "path_guard_allow")
	}
	agentsFactory.AdminContactLoader = func() string {
		return configsSvc.GetOwned("agents", "admin_contact")
	}
	agentsFactory.SecurityPromptLoader = func() string {
		return configsSvc.GetOwned("agents", promptguard.KeySecurity)
	}
	// Team agents add their own row right after system_prompt (see
	// ClaudeFactory.composePrompt).
	agentsFactory.TeamSystemPromptLoader = func() string {
		return configsSvc.GetOwned("agents", "system_prompt_team")
	}
	// How much of a message sender's identity reaches the model. Read per
	// Build so the setting takes effect on the next spawn without a restart.
	// The wick provider is the one that needs it: it rebuilds prompts from
	// conversation.jsonl, where the sender lives in its own field rather than
	// in the message text.
	agentsFactory.SenderVisibilityLoader = func() string {
		return configsSvc.GetOwned("agents", "sender_visibility")
	}
	// Ticket / notes pointer: names the session's ticket and COUNTS its
	// notes so the agent knows to read them through the notes connector.
	// Read per Build, so a ticket attached (or a note added) mid-session
	// shows up on the next spawn without a restart.
	// The unfinished todo list rides along on the same hook: a fresh
	// subprocess otherwise starts blind to the checklist it wrote itself,
	// and either abandons it or replaces it with an unrelated one while the
	// person watching the panel sees the work stop.
	agentsFactory.TicketPointerLoader = func(sessionID string) string {
		parts := make([]string, 0, 2)
		if p := ticketprompt.Pointer(agentsLayout, sessionID); p != "" {
			parts = append(parts, p)
		}
		if p := todoprompt.Pointer(agentsLayout, sessionID); p != "" {
			parts = append(parts, p)
		}
		return strings.Join(parts, "\n\n")
	}
	// Memory guard. Read per Build so mode and limits can change in the UI
	// without a restart. An unset or "off" mode returns nil, which is the
	// pre-guard behaviour: no scope, no oom_score_adj, no argv change.
	agentsFactory.MemGuardLoader = func() *provider.MemGuard {
		mode := configsSvc.GetOwned("agents", "memory_guard_mode")
		if mode == "" || mode == agentconfig.MemGuardOff {
			return nil
		}
		// Where the limit lands. Falls back to the pre-2026-08 single
		// choice when neither switch is set, so an existing install keeps
		// behaving exactly as it did — see config.ResolveGuardScopes.
		scopes := agentconfig.ResolveGuardScopes(
			configsSvc.GetOwned("agents", "guard_on_spawn") == "true",
			configsSvc.GetOwned("agents", "guard_on_path") == "true",
			configsSvc.GetOwned("agents", "memory_guard_method"),
		)
		atoi := func(key string) int {
			n, _ := strconv.Atoi(configsSvc.GetOwned("agents", key))
			return n
		}
		return &provider.MemGuard{
			Mode:         mode,
			Scopes:       scopes,
			AgentLimitMB: atoi("agent_memory_max_mb"),
			AggregateMB:  atoi("agents_total_memory_mb"),
			// Defaults on: an operator who enabled enforcement wants wick
			// to survive it. Only an explicit "false" turns it off.
			ProtectWick: configsSvc.GetOwned("agents", "protect_wick_from_oom") != "false",
			// Contention controls; 0 = kernel default. Enforce-mode only —
			// sliceLimits() drops them in measure.
			CPUWeight:   atoi("agents_cpu_weight"),
			CPUQuotaPct: agentconfig.CPUQuotaCorePct(agentconfig.CPUQuotaMachinePct(configsSvc.GetOwned("agents", "agents_cpu_quota_pct"), runtime.NumCPU()), runtime.NumCPU()),
			TasksMax:    atoi("agents_tasks_max"),
			IOWeight:    atoi("agents_io_weight"),
		}
	}
	// Managed provider binaries: the sandboxed `--version` of a fresh
	// download runs inside the same memory scope an agent spawn would get,
	// and a reload waits for an in-flight install instead of cutting it.
	managedbin.Default.Wrap = func(bin string, args []string) (string, []string, func()) {
		g := agentsFactory.MemGuardLoader()
		if g == nil {
			return bin, args, func() {}
		}
		wb, wa, unit := g.Wrap(bin, args, "managed-verify", int(time.Now().UnixNano()%1_000_000))
		return wb, wa, func() { g.ReleaseScope(unit) }
	}
	upgrade.Register("provider binary installs", managedbin.Default.InflightCount)
	// Provider helper processes (omp/opencode model listings, export/
	// import, usage and auth-broker probes, version probes) run under the
	// same policy as agent spawns, each with its instance's own limit —
	// see provider.HelperCommand.
	provider.HelperGuard = agentsFactory.MemGuardLoader
	// Every helper is recorded; the reaper kills any still running past
	// its deadline, and helper scopes a previous wick left are stopped.
	provider.StartHelperReaper(context.Background())
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		provider.CleanupStaleHelperScopes(ctx)
	}()
	// Web terminals (gotty) run their command in the same memory scope an
	// agent spawn gets; gotty and everything under it share one scope.
	terminal.Default.Wrap = func(bin string, args []string) (string, []string, func()) {
		g := agentsFactory.MemGuardLoader()
		if g == nil {
			return bin, args, func() {}
		}
		wb, wa, unit := g.Wrap(bin, args, "terminal", int(time.Now().UnixNano()%1_000_000))
		return wb, wa, func() { g.ReleaseScope(unit) }
	}
	agentsFactory.ToolMemoryLoader = func() int {
		v, _ := strconv.Atoi(configsSvc.GetOwned("agents", "tool_memory_max_mb"))
		return v
	}
	// Resource usage history: a bounded in-memory series behind the
	// Resources page. Independent of the guard mode — measuring is how an
	// operator learns what to set, so it runs while the guard is off.
	// Bounded by BOTH a retention window and a hard point ceiling, and
	// purged on every sample, so it cannot grow without limit on the small
	// machines this whole feature exists to protect.
	var resourceSampler *memreport.Sampler
	{
		cfgInt := func(key string, def int) int {
			if n, err := strconv.Atoi(configsSvc.GetOwned("agents", key)); err == nil && n > 0 {
				return n
			}
			return def
		}
		retention := time.Duration(cfgInt("resource_retention_minutes", 360)) * time.Minute
		hist := memreport.NewHistory(retention, cfgInt("resource_history_max_points", 4096))
		agentstool.SetResourceHistory(hist)

		sampler := &memreport.Sampler{
			History:  hist,
			Interval: time.Duration(cfgInt("resource_sample_interval_sec", 15)) * time.Second,
			Names:    []string{"claude", "codex", "gemini", "omp", "opencode", "agy"},
			TotalAvail: func() (uint64, uint64) {
				total, _ := sysmem.Total()
				avail, _ := sysmem.Available()
				return total, avail
			},
			// Read live, so switching history off in the UI stops the /proc
			// walk without a restart. An empty row means "never configured",
			// which the default (on) covers.
			Enabled: func() bool {
				return configsSvc.GetOwned("agents", "resource_history_enabled") != "false"
			},
		}
		// Started in Run, not here: this goroutine must live exactly as long
		// as the server, and only Run holds a context that is cancelled on
		// shutdown. Starting it on context.Background() would leak it past
		// every stop — a leak in the feature whose job is bounding resource
		// use is not a defensible trade.
		resourceSampler = sampler
	}

	agentsFactory.TraceInlineKBLoader = func() int {
		v, _ := strconv.Atoi(configsSvc.GetOwned("agents", "trace_event_inline_kb"))
		return v
	}
	agentsFactory.TraceEventMaxKBLoader = func() int {
		v, _ := strconv.Atoi(configsSvc.GetOwned("agents", "trace_event_max_kb"))
		return v
	}
	agentsFactory.TraceBlobMaxMBLoader = func() int {
		v, _ := strconv.Atoi(configsSvc.GetOwned("agents", "trace_blob_max_mb"))
		return v
	}

	// syncSharedSpec rewrites the shared spec.json on every spawn so
	// allowed_cmds edits take effect without a server restart.
	// AutoApproved entries are preserved from disk.
	syncSharedSpec := func() error {
		rules := parseGateRules(configsSvc.GetOwned("agents", "allowed_cmds"))
		spec, _ := agentgate.LoadSpec(appname.Resolve())
		spec.Rules = rules
		return agentgate.WriteSharedSpec(appname.Resolve(), spec)
	}
	// gateSocketOK is set to true only after approvalMgr.Start() succeeds.
	// GateLoader checks this so a failed socket bind doesn't let spawns
	// write hooks that would later fail-open on every tool call.
	var gateSocketOK bool
	agentsFactory.GateLoader = func() *agentpool.GateConfig {
		if configsSvc.GetOwned("agents", "gate_enabled") != "true" {
			return nil
		}
		if resolvedGateBin == "" {
			return nil
		}
		if !gateSocketOK {
			return nil
		}
		_ = syncSharedSpec()
		log.Debug().Int("rules", 0).Msg("agents: gate active for spawn")
		return &agentpool.GateConfig{
			GateBinary:   resolvedGateBin,
			AppName:      appname.Resolve(),
			DefaultScope: agentsLayout.ProjectsDir(),
		}
	}
	// Scoped MCP tokens: per-session credentials for top-level spawns and
	// per-child credentials for sub-agents. Declared here because the pool
	// (which revokes them on exit) is built before the delegation service
	// (which issues the sub-agent ones) — one issuer, shared by both.
	mcpScopedTokens := mcp.NewScopedTokens()
	// omp revokes its own per-session tokens (they live as long as the
	// session's RPC process, not one turn).
	ompprovider.SetMCPTokenRevoker(func(token string) { mcpScopedTokens.Revoke(token) })

	preemptIdle := configsSvc.GetOwned("agents", "preempt_idle") != "false"
	// Resource Guard: the fast watchdog over the agent tree. Config is
	// read per tick so mode, action and knobs apply without a restart;
	// it acts in enforce mode, only records in measure, and runs only on Linux
	// (NewHost is nil elsewhere and Run returns at once).
	resourceGuard := resourceguard.New(resourceguard.NewHost(), func() resourceguard.Config {
		atoiOr := func(key string, def int) int {
			if n, err := strconv.Atoi(configsSvc.GetOwned("agents", key)); err == nil && n > 0 {
				return n
			}
			return def
		}
		atoi := func(key string) int {
			n, _ := strconv.Atoi(configsSvc.GetOwned("agents", key))
			return n
		}
		action := configsSvc.GetOwned("agents", "resource_guard_action")
		if action == "" {
			action = resourceguard.ActionKill
		}
		// enforce acts; measure only records what it would stop; off is off.
		mode := configsSvc.GetOwned("agents", "memory_guard_mode")
		return resourceguard.Config{
			Enabled:     mode == agentconfig.MemGuardEnforce || mode == agentconfig.MemGuardMeasure,
			Measure:     mode == agentconfig.MemGuardMeasure,
			Action:      action,
			Interval:    time.Duration(atoiOr("resource_guard_interval_ms", 1000)) * time.Millisecond,
			SafePct:     atoiOr("resource_guard_safe_pct", 80),
			HorizonSec:  atoiOr("resource_guard_exhaust_horizon_sec", 20),
			MinFreeMB:   atoi("min_free_memory_mb"),
			CPUPSIMax:   float64(atoiOr("resource_guard_cpu_psi_max", 90)),
			CPUQuotaPct: agentconfig.CPUQuotaCorePct(agentconfig.CPUQuotaMachinePct(configsSvc.GetOwned("agents", "agents_cpu_quota_pct"), runtime.NumCPU()), runtime.NumCPU()),
			CPUWeight:   atoi("agents_cpu_weight"),
			TasksMax:    atoi("agents_tasks_max"),
		}
	})
	// Agents app (Team) service: declared ahead of the pool because both
	// the pool's respawn rule and the MCP minter consult it.
	var teamSvc *team.Service
	agentsPool = agentpool.New(agentpool.PoolConfig{
		MaxConcurrent: maxConc,
		// An automatic provider failover (and its return) shows in the web
		// UI as a system turn. A channel thread gets no notice: the turn
		// just goes on there, on the next provider.
		OnFailoverNotify: func(sid, name, chip string, steps []string) {
			agentsBcast.PublishSystemTurn(sid, name, chip, steps)
		},
		// A turn a failover could not carry on ends like an unswitched
		// one: its Error (when there is one) and the Done its stopped
		// process's exit did not publish.
		OnFailoverAbort: func(sid, name string, evs []agentevent.AgentEvent) {
			for _, ev := range evs {
				agentsBcast.Publish(sid, name, ev)
				channelReg.DispatchAgentEventFrom(sid, name, ev)
				turnObserver.OnEvent(sid, name, ev)
			}
		},
		IdleTimeout:   time.Duration(idleSec) * time.Second,
		KillAfterIdle: time.Duration(killAfterIdleSec) * time.Second,
		// An open turn (model thinking, slow API call, background job) is
		// not killed on the short idle window, only after this much silence.
		TurnIdleTimeout: agentpool.DefaultTurnIdleTimeout,
		PreemptIdle:     preemptIdle,
		// Read live, so the switch applies without a restart.
		StopAfterMachineTurn: func() bool {
			return configsSvc.GetOwned("agents", "stop_after_machine_turn") != "false"
		},
		// Per-user identity plumbing. A subprocess carries the MCP credential
		// of whoever spawned it (baked into its argv), so the pool needs to
		// know who each message is from to decide whether that process can be
		// reused, and needs to invalidate the credential once it dies.
		CallerUserID: func(ctx context.Context) string {
			if u := login.GetUser(ctx); u != nil {
				return u.ID
			}
			// Channel dispatches carry no login session — they are built from
			// context.Background() — so the originating channel stamps the
			// resolved wick user itself. Without this branch every Slack
			// message looks callerless, which reads as "nothing to compare"
			// and reuses whatever process is already running, even one holding
			// another principal's credential.
			return agentchannels.CallerUserID(ctx)
		},
		// Which credential is behind this dispatch, when the caller used one.
		// Only the REST channel has an answer — a browser or a Slack message
		// carries a person, not a token — and it is recorded on the session so
		// "which script has been calling" is answerable after the fact.
		CallerToken: func(ctx context.Context) (string, string) {
			t := agentchannels.CallerTokenFrom(ctx)
			return t.ID, t.Name
		},
		// Who the agent is talking to, for the `[wick-sender ...]` line and
		// the UI's sender chip. Channels stamp this themselves from their
		// own transport envelope; a composer send falls back to the logged-in
		// user, so a message typed in the dashboard is attributed the same
		// way a Slack one is.
		SenderFrom: func(ctx context.Context) *store.Sender {
			if s := agentchannels.SenderFrom(ctx); s != nil {
				return s
			}
			if u := login.GetUser(ctx); u != nil {
				name := u.Name
				if name == "" {
					name = u.Email
				}
				return &store.Sender{
					ID:         u.ID,
					Name:       name,
					Channel:    "ui",
					WickUserID: u.ID,
				}
			}
			return nil
		},
		// By role: the native tools the sender's role may not use, written
		// where the gate hook reads them, before the message is delivered.
		TurnRole: agentstool.SessionTurnRole,
		// Read live so the operator can dial sender detail up or down without
		// a restart, matching how the other agents settings behave.
		SenderVisibilityLoader: func() string {
			return configsSvc.GetOwned("agents", "sender_visibility")
		},
		RevokeMCPToken: func(token string) { mcpScopedTokens.Revoke(token) },
		// Read live so the switch takes effect without a restart, matching
		// how the other agents settings behave.
		RespawnOnCallerChange: configsSvc.GetOwned("agents", "respawn_on_caller_change") == "true",
		// A Team agent running as its owner keeps one identity whoever
		// talks to it; teamSvc is assigned below, before any send.
		IdentityFixed: func(ctx context.Context, sessionID string) bool {
			return teamSvc.IdentityFixed(ctx, sessionID)
		},
		// During a handover the channels move first: a message for a session
		// whose turn the draining build still runs waits for that turn.
		PredecessorHolds: func(sessionID string) bool {
			return upgrade.PredecessorHolds(agentsLayout.BaseDir, sessionID)
		},
		Layout:          agentsLayout,
		Factory:         agentsFactory,
		DefaultProvider: configsSvc.GetOwned("agents", "default_provider"),
		// Queue a spawn instead of starting it while the machine is
		// already short of memory. Read live so the floor can be changed
		// in the UI without a restart; 0 (the default) disables it.
		MinFreeMemoryLoader: func() int {
			v, _ := strconv.Atoi(configsSvc.GetOwned("agents", "min_free_memory_mb"))
			return v
		},
		// Trend gate: hold a spawn while free memory is falling toward the
		// floor, not only once it is under it.
		SpawnHold:       resourceGuard.HoldSpawns,
		SpawnHoldReason: func() string { return resourceGuard.Status().Reason },
		OnSessionCreated: func(s agentsession.Session) {
			agentsMgr.Register(s)
			// Also fires when the pool binds an unscoped session to a
			// project; an open Source stream must follow it there.
			agentstool.RebindGitWatch(s)
		},
		OnAgentAdded: func(sessionID string) {
			_ = agentsMgr.RefreshSession(sessionID)
		},
		OnSessionMeta: syncSessionMeta,
		// Sessions linked to this one that are working right now, in front
		// of each user turn (sessionlink).
		// The session's own access requests too, so the agent replaces a
		// step instead of filing a second card after a compaction.
		TurnNote: func(sessionID string) string {
			return joinNotes(sessionlink.Note(agentsLayout, sessionID, time.Now()), accessRequestsNote(sessionID))
		},
		// Ticket auto-join, then auto-create: both can key off the opening
		// text, which is only knowable here — not when the session was
		// created. A project with no rules costs one meta read.
		OnFirstUserMessage: func(sessionID, text string) {
			sess, err := agentsession.Load(agentsLayout, sessionID)
			if err != nil || sess.Meta.ProjectID == "" {
				return
			}
			writeBackPointer := func(sid, ticketID string) {
				s, lerr := agentsession.Load(agentsLayout, sid)
				if lerr != nil {
					return
				}
				s.Meta.TicketID = ticketID
				if serr := agentsession.SaveMeta(agentsLayout, sid, s.Meta); serr == nil {
					syncSessionMeta(sid)
				}
			}
			// Auto-join first: a session born in a thread a ticket already
			// lists belongs on that ticket, not on a new one. This runs
			// before the pool spawns the agent, so the ticket pointer is in
			// the prompt of the session's first turn.
			joinIn := ticket.AutoJoinInput{
				ParentSessionID: sess.Meta.ParentSessionID,
				Room:            sess.Meta.TicketRoom != nil || sess.Meta.GroupSessionID != "",
				FirstMessage:    text,
			}
			if ref := sess.Meta.ChannelRef; ref != nil {
				joinIn.ChatID, joinIn.ThreadID = ref.ChatID, ref.ThreadID
			}
			joined := ticket.EvaluateAutoJoin(ticket.AutoJoinDeps{
				Layout: agentsLayout,
				LoadConfig: func(projectID string) (agentproject.TicketConfig, error) {
					p, lerr := agentproject.Load(agentsLayout, projectID)
					if lerr != nil {
						return agentproject.TicketConfig{}, lerr
					}
					return p.Meta.Ticket, nil
				},
				WriteBackPointer: writeBackPointer,
			}, sess.Meta.ProjectID, sessionID, joinIn)
			if joined.Joined {
				log.Info().Str("session", sessionID).Str("ticket", joined.Ticket.ID).
					Str("rule", joined.Rule).Msg("session auto-joined its thread's ticket")
				// The ticket's owner session and this one now work the same
				// matter: link them so each knows the other is there.
				if owner := strings.TrimSpace(joined.Ticket.Fields[ticket.OwnerSessionField]); owner != "" && owner != sessionID {
					if lerr := sessionlink.Link(agentsLayout, sessionID, owner, "same ticket "+joined.Ticket.ID); lerr == nil {
						syncSessionMeta(sessionID)
						syncSessionMeta(owner)
					}
				}
				return
			}
			if len(joined.Ambiguous) > 0 {
				// The thread is already a ticket's; a new one would only
				// add a third card to the mix-up.
				log.Warn().Str("session", sessionID).Strs("tickets", joined.Ambiguous).
					Msg("ticket auto-join skipped: more than one ticket matches")
				return
			}
			tk, made := ticket.EvaluateAutoCreate(ticket.AutoCreateDeps{
				Layout: agentsLayout,
				LoadRules: func(projectID string) ([]agentproject.AutoCreateRule, error) {
					p, lerr := agentproject.Load(agentsLayout, projectID)
					if lerr != nil {
						return nil, lerr
					}
					if !p.Meta.Ticket.Enabled {
						return nil, nil // ticket mode off: nothing to do
					}
					return p.Meta.Ticket.AutoCreate, nil
				},
				WriteBackPointer: writeBackPointer,
			}, sess.Meta.ProjectID, sessionID, ticket.AutoCreateInput{
				Origin:       string(sess.Meta.Origin),
				ChannelKind:  channelKindOf(sess.Meta),
				FirstMessage: text,
				IsSubAgent:   sess.Meta.ParentSessionID != "",
			})
			if made {
				log.Info().Str("session", sessionID).Str("ticket", tk.ID).
					Msg("ticket auto-created from project rules")
			}
		},
		OnLifecycle: func(ev agentpool.LifecycleEvent) {
			log.Ctx(ev.Ctx).Debug().
				Str("component", "lifecycle").
				Str("session", ev.SessionID).
				Str("agent", ev.AgentName).
				Str("lifecycle", ev.Lifecycle).
				Int("pid", ev.PID).
				Msg("lifecycle: broadcasting to SSE")
			prov := ev.ProviderType
			if ev.ProviderName != "" && ev.ProviderName != ev.ProviderType {
				prov = ev.ProviderType + "/" + ev.ProviderName
			}
			agentsBcast.PublishLifecycle(ev.Ctx, ev.SessionID, ev.AgentName, ev.Lifecycle, prov, ev.PID)
			// Broadcast updated pool stats to Providers page global
			// subscribers. MUST run async: this hook can fire while the
			// pool already holds p.mu (e.g. onAgentExit → MarkKilled →
			// lifecycle hook), and broadcastPoolStats calls
			// pool.ActiveSnapshot() which re-locks p.mu — a synchronous
			// call would self-deadlock and freeze every pool-touching
			// request (the "agents page hangs" bug).
			go broadcastPoolStats(agentsBcast, agentsPool)
			// Fan out a push to opt-in subscribers when the agent
			// goes idle (the "your turn is back" moment). Other
			// transitions are skipped — see dispatchLifecyclePush. A turn
			// whose reply was [silent] must not alert either: skip the push
			// so a quiet reply stays quiet across every outward path.
			if ev.Lifecycle == "idle" && channelReg.WasLastTurnSilent(ev.SessionID) {
				log.Debug().Str("session", ev.SessionID).Msg("push: skipped (silent turn)")
			} else {
				dispatchLifecyclePush(ev.Ctx, pushSvc, agentsMgr, agentsLayout, ev)
			}
		},
		OnUserMessage: func(ev agentpool.UserMessageEvent) {
			// Push a user turn injected from a channel or the schedule runner
			// to connected web viewers, so it shows up live instead of only
			// after a refresh. Web-sourced turns are already filtered out in
			// the pool (the composer renders them optimistically).
			agentsBcast.PublishUserMessage(ev.SessionID, ev.AgentName, ev.Source, ev.Text, ev.Sender)
		},
		// Every message into a session passes the team task gate, so
		// canceling a task never stops a turn someone else's message is in.
		OnSend: agentstool.NoteSessionMessage,
		OnSpawnError: func(ev agentpool.SpawnErrorEvent) {
			// The spawn failed before the agent started, so no AgentEvent will
			// ever flow. Publish a synthetic Error (renders inline as a system
			// error turn, matching the already-persisted history) plus a Done
			// so the live turn finalizes. The request-level error still returns
			// to the caller for logging.
			log.Ctx(ev.Ctx).Error().
				Err(ev.Err).
				Str("component", "lifecycle").
				Str("session", ev.SessionID).
				Str("agent", ev.AgentName).
				Msg("spawn failed: surfacing as system error turn")
			errEv := agentevent.AgentEvent{Type: agentevent.Error, ErrorMsg: ev.Message}
			agentsBcast.Publish(ev.SessionID, ev.AgentName, errEv)
			channelReg.DispatchAgentEvent(ev.SessionID, errEv)
			doneEv := agentevent.AgentEvent{Type: agentevent.Done}
			agentsBcast.Publish(ev.SessionID, ev.AgentName, doneEv)
			channelReg.DispatchAgentEvent(ev.SessionID, doneEv)
		},
	})
	// Guard events reach the session whose agent was acted on, as a
	// system line in its history, and the Resources page reads the rest.
	resourceGuard.OnEvent = func(e resourceguard.Event) {
		if e.AgentPID == 0 || e.DryRun {
			return
		}
		for _, a := range agentsPool.ActiveSnapshot() {
			if a.PID == e.AgentPID {
				st := store.New(store.Options{Layout: agentsLayout, SessionID: a.SessionID, AgentName: a.AgentName})
				_ = st.AppendNoticeTurn(e.Detail)
				return
			}
		}
	}
	resourceGuard.OnQuotaApplied = func() {
		if err := agentsFactory.MemGuardLoader().SyncSlice(); err != nil {
			log.Warn().Err(err).Msg("resource guard: could not persist agents.slice limits")
		}
	}
	agentstool.SetResourceGuard(resourceGuard)
	go resourceGuard.Run(context.Background())
	// When the sweeper reaps an idle session's connectors, record a system
	// turn on that session so its agent's context reflects the deletion. The
	// session is idle by definition (that's why it was reaped), so a non-user
	// turn is BUFFERED, not spawned (see pool.send): it costs nothing now and
	// the agent reads it as leading context the next time the user messages —
	// at which point it already knows the connector is gone. No spawn, no
	// channel bubble.
	sessionworkspace.SetReapNotify(func(sessionID string, tombs []sessionworkspace.Tombstone) {
		names := make([]string, 0, len(tombs))
		why := "this session went idle"
		for _, t := range tombs {
			label := t.Label
			if strings.TrimSpace(label) == "" {
				label = t.BaseKey
			}
			names = append(names, label)
			if t.Reason == sessionworkspace.ReasonExpired {
				why = "the expiry set on them passed"
			}
		}
		msg := "[system] Your session connector(s) were auto-deleted because " + why + ": " +
			strings.Join(names, ", ") + ". Their config (including secrets) is gone. " +
			"This is context only — do not act on it now; if you need them again, re-create them."
		if err := agentsPool.Send(context.Background(), sessionID, "", "reap", "system", msg); err != nil {
			log.Warn().Err(err).Str("session", sessionID).Msg("reap-notify: send failed")
		}
	})
	// Reap any session connectors whose sessions went idle while the process
	// was down, and keep the reaper running if any remain. Wired here (after
	// the pool + reap-notify) so the boot scan can notify too. The reaper
	// self-terminates when no instances remain and respawns on the next add.
	sessionworkspace.StartSweeper(agentsLayout)

	// Ticket sweeper: wakes a stale ticket's agent with the project's
	// follow-up prompt (role "user" + source "ticket" so the send SPAWNS,
	// unlike the buffered reap-notify above — the prompt tells the agent to
	// act now), and closes tickets idle past the project's window.
	go ticket.Start(context.Background(), ticket.Deps{
		Layout: agentsLayout,
		ListProjects: func() ([]agentproject.Project, error) {
			m := agentsMgr.Registry().Projects()
			out := make([]agentproject.Project, 0, len(m))
			for _, p := range m {
				out = append(out, p)
			}
			return out, nil
		},
		SendFollowup: func(sessionID, text string) error {
			// A ticket's room is attached to it, but never runs a provider.
			if err := team.RefuseRoomSession(agentsLayout, sessionID); err != nil {
				return err
			}
			return agentsPool.Send(context.Background(), sessionID, "", "ticket", "user", text)
		},
	})

	// Wire the hook writer so Manager injects .claude/settings.local.json
	// into every workspace on create or switch. The loader re-reads gate config
	// on each call so UI toggles take effect immediately without a restart.
	agentsMgr.HookWriter = agentgate.HookWriter{}
	agentsMgr.GateBinLoader = func() string {
		if configsSvc.GetOwned("agents", "gate_enabled") != "true" {
			return ""
		}
		return resolvedGateBin
	}

	agentstool.SetManager(agentsMgr)
	ui.SetNavParamsFn(func(ctx context.Context, u *entity.User) ui.NavParams {
		return ui.NavParams{
			CanSeeAgents: authSvc.CanAccessTool(ctx, u, "/tools/agents", entity.VisibilityPrivate),
		}
	})
	agentstool.SetPool(agentsPool)
	agentstool.SetBroadcaster(agentsBcast)
	agentstool.SetLayout(agentsLayout)
	agentstool.SetSpawnLogger(agentsSpawnLogger)
	agentstool.SetConfigs(configsSvc)
	agentstool.SetAuth(authSvc)
	go agentstool.AutoInstallMCP()
	agentstool.SetDB(db)
	agentstool.SetPromptGuard(promptGuard)
	// Agents app: the MCP layer narrows an agent session's connector
	// reach to that agent's checklist through this resolver.
	teamSvc = team.NewService(db, agentsLayout)
	// Team identity: read per Build so a rename or a new teammate shows up
	// on the next spawn.
	agentsFactory.TeamPromptLoader = func(sessionID string, subAgent bool) string {
		return teamSvc.PromptFor(context.Background(), sessionID, subAgent)
	}
	agentsFactory.RemoteSpawnerLoader = agentstool.RemoteSpawnerFor
	agentsFactory.TeamSpawnLoader = func(sessionID string) (agentpool.TeamSpawn, bool) {
		sp, ok := teamSvc.SpawnPromptFor(context.Background(), sessionID)
		return agentpool.TeamSpawn{Prompt: sp.Prompt, Access: sp.Access, Subagents: sp.Subagents, Schedule: sp.Schedule, Files: sp.Files, UseGlobalPrompt: sp.UseGlobalPrompt, TeamInstructions: sp.TeamInstructions, AdminAccess: sp.AdminAccess}, ok
	}
	// Action cards outside the web UI: Slack buttons and numbered replies
	// reach the agent through the same postback check as the web endpoint.
	agentchannels.CardPostback = agentstool.ChannelPostback
	// Source tags in replies going out to Slack/Telegram are named from
	// the session's Team roster.
	agentchannels.SourceNames = func(sessionID string) map[string]string {
		return teamSvc.SourceNames(context.Background(), sessionID)
	}
	agentchannels.CardNumberPostback = agentstool.ChannelNumberPostback
	// The lead's in-between text stays out of Slack/Telegram while a
	// teammate of its turn still works (channel_hide_interim).
	agentchannels.HideInterim = agentstool.TeamHidesInterimCached
	agentchannels.TasksActive = agentstool.TeamTasksActive
	agentchannels.WakePending = agentstool.TeamWakePending
	agentsFactory.TeamLimitsLoader = func(sessionID string) (agentpool.TeamLimits, bool) {
		lim, ok := teamSvc.LimitsFor(context.Background(), sessionID)
		if !ok {
			return agentpool.TeamLimits{}, false
		}
		bash := slices.Contains(lim.NativeTools, "Bash")
		disabled := slices.DeleteFunc(slices.Clone(lim.DisabledSkills), skillsync.IsRequiredSkill)
		return agentpool.TeamLimits{
			AgentID:         lim.AgentID,
			DisallowedTools: team.DisallowedClaudeTools(lim.NativeTools),
			BashAllowed:     bash,
			BashRules:       lim.BashRules,
			DefaultScope:    lim.ProjectDir,
			// Host-admin skills are dropped for an agent without Bash.
			DisabledSkills: skillsync.WithAdminSkillsOff(disabled, bash),
		}, true
	}
	agentsession.ProjectAgent = func(projectID string) string {
		return teamSvc.AgentOfProject(context.Background(), projectID)
	}
	mcp.SetAgentScopeResolver(teamSvc.ScopeForSession)
	// Watch schedules with bash steps follow the agent's Bash switch AND the
	// gate: a watch has no approval prompt, so Bash held to rules, a
	// whitelist or approvals (gate on) is not enough — only an agent that
	// runs Bash unasked (gate off / bypass), or an admin creator, may store
	// and run bash steps. Checked when steps are stored, tested and per run.
	schedule.SetBashPolicy(func(ctx context.Context, sessionID, projectID string) schedule.BashAccess {
		if !teamSvc.BashAllowed(ctx, sessionID, projectID) {
			return schedule.BashOff
		}
		if agentsFactory.PermissionModeLoader != nil && agentsFactory.PermissionModeLoader() == "bypass" {
			return schedule.BashFree
		}
		return schedule.BashRestricted
	})
	schedule.SetBashAdminCheck(func(ctx context.Context, userID string) bool {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		u, err := authSvc.GetUserByID(ctx, userID)
		return err == nil && u != nil && u.Approved && u.IsAdmin()
	})
	agentstool.SetTeam(teamSvc)
	agentstool.SetChannelRegistry(channelReg)
	agentstool.SetSyncManager(syncMgr)

	// ── Ticket integrations ──────────────────────────────────────
	// Outbound webhooks: the dispatcher reads each project's webhook list
	// through the registry and is installed as the ticket package's event
	// emitter, so every ticket mutation fans out from one place. Deliveries
	// run in their own goroutines — a ticket write never waits on somebody
	// else's endpoint.
	ticketWebhooks := ticket.NewDispatcher(func(projectID string) (agentproject.TicketConfig, bool) {
		p, ok := agentsMgr.Registry().Project(projectID)
		if !ok {
			return agentproject.TicketConfig{}, false
		}
		return p.Meta.Ticket, true
	})
	// Teed into the agents stream too, so an open board refetches on a
	// ticket write instead of polling.
	ticket.SetEmitter(agentstool.WithTicketStreamSignal(ticketWebhooks))
	agentstool.SetTicketDispatcher(ticketWebhooks)

	// ask_user Manager: blocks the calling agent over MCP until the
	// user clicks an option / types an answer in the web UI. SSE
	// fan-out goes through the broadcaster (one event per request +
	// one on resolve) so every open tab updates without polling.
	askUsersMgr := askuser.NewManager(askuser.Options{
		OnRequest: func(req askuser.AskRequest) {
			agentstool.RecordAskRequest(req)
			payload, _ := json.Marshal(req)
			agentsBcast.PublishAskUser(req.SessionID, req.AgentName, payload)
		},
		OnResolved: func(sessionID, requestID string) {
			agentsBcast.PublishAskUserResolved(sessionID, requestID)
		},
		// The question stays in the thread as an input_request card, with
		// its answer once settled — not only above the composer.
		OnSettled: agentstool.RecordAskSettled,
	})
	agentstool.SetAskUsers(askUsersMgr)
	// Bind the askuser unix socket so sibling processes (stdio MCP —
	// Claude Desktop/Cursor/Claude Code running `wick mcp serve`) can
	// route ask_user / wick_session_workspace asks into this process's
	// web UI. Same trust model as gate.sock: 0700 parent dir, no HTTP
	// auth. Best-effort — stdio asks degrade to an error without it.
	if askSock, err := askuser.ServeSocket(askuser.SocketPath(appname.Resolve()), askUsersMgr); err != nil {
		log.Warn().Err(err).Msg("agents: askuser socket bind failed — stdio MCP ask_user unavailable")
	} else {
		log.Info().Str("socket", askSock.SocketPath()).Msg("agents: askuser socket ready")
	}

	// Workflow stack — bundles every workflow subpkg into one Manager
	// and bootstraps the router with every workflow folder found on disk.
	wfMgr := wfsetup.New(agentsLayout)
	// Wire live registries — workflow nodes need real providers +
	// connectors to dispatch through, not empty registries. Skipping
	// these means `type: classify`/`type: connector` nodes fail at
	// runtime with "not registered".
	wfsetup.RegisterLiveConnectors(wfMgr.Connectors)
	// Channels are owned by the base channelReg — workflow registry just
	// wraps it and filters to channels that opt into the workflow surface
	// (Slack today; Telegram/REST nyusul). No duplicate registration.
	wfsetup.RegisterLiveChannels(wfMgr.Channels, channelReg)
	// Workflow guard mode — admin-configurable via agents settings.
	// off (default) skips Guard.Review entirely; warn surfaces
	// violations without blocking; block rejects Publish/Run.
	if mode := configsSvc.GetOwned("agents", "workflow_guard_mode"); mode != "" {
		wfMgr.WithGuardConfig(wfguard.Config{Mode: mode})
	}
	// Global concurrent-run cap across all workflows. 0 = unlimited.
	if n, err := strconv.Atoi(configsSvc.GetOwned("agents", "workflow_max_parallel_global")); err == nil && n >= 0 {
		wfMgr.Router.SetGlobalConcurrency(n)
	}
	// connectorsSvc is constructed further down (line ~517) — the
	// executor is wired after that block so connector nodes can resolve
	// rows from the live connectors service. Search for
	// "SetExecutor" below.
	if provs, perr := wfsetup.NewCLIProviders(); perr == nil {
		for _, p := range provs {
			wfMgr.WithProvider(p)
		}
	} else {
		log.Warn().Err(perr).Msg("workflow: provider adapter init failed")
	}
	// Bridge engine run events → SSE broadcaster so the editor can paint
	// per-node progress without polling state.json. The broadcaster
	// session key is "wf:<id>"; client opens
	// /stream?session=wf:<id>.
	// Optionally mirror events to Loki when workflow_loki_url is set.
	sseHook := agentstool.WorkflowEventHook(agentsBcast)
	lokiURL := configsSvc.GetOwned("agents", "workflow_loki_url")
	lokiLabels := configsSvc.GetOwned("agents", "workflow_loki_labels")
	lokiPusher := wfstate.NewLokiPusher(lokiURL, lokiLabels)
	wfMgr.Engine.SetEventHook(func(id, runID string, ev wf.RunEvent) {
		sseHook(id, runID, ev)
		if lokiPusher != nil {
			lokiPusher.Push(id, runID, ev)
		}
	})
	// Wire the shared agent pool + an adapter that translates
	// tools/agents.Broadcaster events into the slim AgentEvent the
	// workflow executor consumes. Pool-routed agent nodes go through
	// the FIFO queue + session reuse machinery — see
	// internal/planning/archive/workflow/pool.md.
	wfMgr.WithAgentRuntime(agentsPool, func(sessionID string) (<-chan wfnodes.AgentEvent, func()) {
		raw, unsub := agentsBcast.Subscribe(sessionID)
		out := make(chan wfnodes.AgentEvent, 256)
		go func() {
			defer close(out)
			for ev := range raw {
				out <- wfnodes.AgentEvent{Type: ev.Type, Data: ev.Data}
			}
		}()
		return out, unsub
	})
	// Promote in-memory data tables to the Postgres backend so rows
	// survive restart and multi-instance deploys see consistent state.
	// Must run before Start so executors register against the Pg
	// service, not MockService.
	wfMgr.WithDataTablesDB(db)
	// Swap the file-based workflow service for the DB-primary one. After
	// this call, workflow body + draft + history + tests live in SQL;
	// only state.json + env.json + runs/<id>/ stay on disk.
	wfMgr.WithDB(db)
	// A workflow node (agent / session_init) may bind its session to a project.
	// Judge the author by the same visibility rule the project pickers use, so a
	// workflow cannot run inside a project its editor cannot see. An unknown
	// project id is let through here: it fails visibly when the run creates the
	// session, and a stale id must not make a draft impossible to save.
	wfMgr.WithProjectAccess(func(userID, projectID string) bool {
		p, err := agentproject.Load(agentsLayout, projectID)
		if err != nil {
			return true
		}
		var u entity.User
		if err := db.Where("id = ?", userID).First(&u).Error; err != nil {
			return false
		}
		var tags []entity.UserTag
		db.Where("user_id = ?", userID).Find(&tags)
		acc := agentproject.Access{UserID: userID, IsAdmin: u.IsAdmin() || u.CanSeeAllSessions()}
		for _, t := range tags {
			acc.TagIDs = append(acc.TagIDs, t.TagID)
		}
		return agentproject.CanAccess(p.Meta, acc)
	})
	// Per-user grants and /admin/projects tag shares count for every
	// project.CanAccess caller, the same way the sidebar counts them.
	agentproject.GrantedTo = agentstool.ProjectGrantedTo
	// Cron waits for the intake baton (started from Run); the rest of the
	// workflow subsystem — router workers, webhook index, channel triggers —
	// boots now so the UI and MCP are complete either way.
	wfMgr.DeferCron = true
	if err := wfMgr.Start(context.Background()); err != nil {
		log.Warn().Err(err).Msg("workflow bootstrap failed; workflows tab will be empty")
	}
	// Run retention: cap each workflow's finished-run history by count
	// and age. Re-read per pass so an edit on the settings page applies
	// without a restart; unset/0 falls back to the package defaults. The
	// all-workflow sweep starts with cron, once the intake baton is ours.
	wfMgr.StartRunRetention(func() wfsetup.CleanupOptions {
		opts := wfsetup.CleanupOptions{}
		if n, err := strconv.Atoi(configsSvc.GetOwned("agents", "workflow_run_keep_max")); err == nil {
			opts.KeepMax = n
		}
		if n, err := strconv.Atoi(configsSvc.GetOwned("agents", "workflow_run_retention_days")); err == nil {
			opts.TTL = time.Duration(n) * 24 * time.Hour
		}
		return opts
	})
	agentstool.SetWorkflowManager(wfMgr)
	agentstool.SetWorkflowEncService(encSvc)
	// Wire master-key decryptor into the engine so wick_enc_ workflow
	// secrets are decrypted at run time without a user context.
	wfMgr.Engine.Decryptor = encDecryptorFunc(encSvc.DecryptMaster)
	agentstool.SetDataTables(wfMgr.DataTables)
	providerstoragetool.SetSyncManager(syncMgr)
	// Restore writes session/project files straight to disk, bypassing the
	// registry's in-memory cache. Wire the reload hook so a restore refreshes
	// the sidebar immediately instead of waiting for the next boot.
	providerstoragetool.SetReloadRegistryHook(agentsMgr.Registry().Reload)
	provider.SetAppName(appname.Resolve())
	// Wire the auto-rescan toggle: provider package consults this
	// before triggering background stale-version re-probes. Defaults
	// true when configs row is empty.
	provider.SetAutoRescanLookup(func() bool {
		v := configsSvc.GetOwned("agents", "auto_rescan")
		return v != "false"
	})
	// Wire the AI-router spawn injection so agent spawners can route through a
	// registered router (9router / OmniRoute / …), plus the secret decrypter so
	// they can unwrap the stored router API key (wick_cenc_ token) at spawn.
	airouter.Init()
	airouter.SetSecretDecrypter(configsSvc.DecryptSecret)
	// Prime the persistent status cache once in the background so the
	// first load of /tools/agents/providers renders from cache instead
	// of waiting on three cold `--version` spawns. Subsequent boots
	// hit the cache directly until 24h staleness or a manual rescan.
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		// Fresh persisted probes (<24h, same binary) are not re-spawned.
		_ = provider.RescanStale(ctx)
	}()

	// ── Gate: ApprovalManager (shared socket + initial spec.json) ────────
	// RouteByCWD maps the gate binary's working directory to the wick
	// session that owns that workspace so SSE events land in the right tab.
	approvalMgr, amErr := gate.NewApprovalManager(gate.ApprovalManagerOptions{
		AppName: appname.Resolve(),
		// Route by active pool sessions only — multiple sessions can share the
		// same workspace name, so iterating the registry (which includes idle
		// sessions) is non-deterministic and picks the wrong session. The active
		// pool is precise: only the running agent owns that CWD right now.
		RouteByCWD: func(cwd string) (string, bool) {
			cleanCWD := filepath.Clean(cwd)
			for _, entry := range agentsPool.ActiveSnapshot() {
				if entry.CWD == "" {
					continue
				}
				wsPath := filepath.Clean(entry.CWD)
				if cleanCWD == wsPath || strings.HasPrefix(cleanCWD, wsPath+string(filepath.Separator)) {
					return entry.SessionID, true
				}
			}
			return "", false
		},
		OnRequest: func(sessionID string, r gate.ApprovalRequest) {
			agentstool.RecordApprovalRequest(sessionID, r)
			agentsBcast.PublishApprovalRequest(sessionID, r)
			channelReg.DispatchApprovalRequest(sessionID, r)
		},
		OnResolved: func(sessionID, requestID, decision string) {
			agentstool.RecordApprovalResolved(sessionID, requestID, decision)
			agentsBcast.PublishApprovalResolved(sessionID, requestID, decision)
			channelReg.DispatchApprovalResolved(sessionID, requestID, decision)
		},
		// Read on every request so flipping the Permission Gate config
		// applies to the next prompt without restarting the daemon.
		WaitPolicy: func() gate.WaitPolicy {
			p := gate.WaitPolicy{
				TimeoutEnabled: configsSvc.GetOwned("agents", "approval_timeout_enabled") == "true",
			}
			// n > 0 only: a zero or unparseable value would otherwise mean
			// "block instantly", which is never what an operator wants from
			// a blank field. Zero falls back to DefaultApprovalTimeout.
			if n, err := strconv.Atoi(configsSvc.GetOwned("agents", "approval_timeout_sec")); err == nil && n > 0 {
				p.Timeout = time.Duration(n) * time.Second
			}
			return p
		},
		// A prompt only waits while somebody can still answer it. That is
		// a browser tab on the SSE stream, OR a channel (Slack, Telegram)
		// currently driving the session — it renders the same approval as
		// buttons, so treating "no tab" as "unattended" would revoke them
		// before anyone could press one.
		HasViewer: func(sessionID string) bool {
			return agentsBcast.HasSubscribers(sessionID) ||
				channelReg.CanAnswerApproval(sessionID)
		},
	})
	if amErr != nil {
		log.Warn().Err(amErr).Msg("agents: gate ApprovalManager init failed — interactive approval disabled")
		gateStatus.Enabled = false
		gateStatus.Reason = amErr.Error()
	} else if _, err := approvalMgr.Start(); err != nil {
		log.Warn().Err(err).Msg("agents: gate socket bind failed — interactive approval disabled")
		gateStatus.Enabled = false
		gateStatus.Reason = "listener start: " + err.Error()
	} else {
		gateSocketOK = true
		// Write initial spec.json so the gate binary finds the whitelist
		// rules on the very first spawn before any agent has started.
		initialRules := parseGateRules(configsSvc.GetOwned("agents", "allowed_cmds"))
		if wsErr := gate.WriteSharedSpec(appname.Resolve(), gate.Spec{
			Rules:        initialRules,
			DefaultScope: agentsLayout.ProjectsDir(),
		}); wsErr != nil {
			log.Warn().Err(wsErr).Msg("agents: write initial spec.json failed")
		}
		agentstool.SetApprovals(approvalMgr)
		log.Info().Str("socket", approvalMgr.SocketPath()).Msg("agents: gate socket ready")
	}
	agentstool.SetGateStatus(gateStatus)

	// ── Channel registry: shared deps (session checker, approve fn) ──
	// Per-channel SendFunc is wired below with its own workspace lookup so
	// each channel can have its own configured workspace.
	channelReg.WithSessionChecker(agentsPool)
	// A Team agent's quiet answer to its teammates' results still gets
	// the results to the thread.
	channelReg.WithTurnFallback(agentstool.TeamFallbackNotice)
	if approvalMgr != nil {
		channelReg.WithApproveFn(func(channelName, sessionID, requestID, decision, matchKey string) error {
			ok, err := approvalMgr.Resolve(sessionID, requestID, decision, channelName, matchKey)
			if !ok && err == nil {
				return fmt.Errorf("approval request already resolved or timed out")
			}
			return err
		})
	}

	// sendFnFor returns a pool-dispatch closure. The project binding is read
	// off the dispatch ctx, which the originating channel instance stamps
	// from its own live config — so UI changes take effect without a restart
	// AND two bots of the same transport keep separate projects. Resolving it
	// here by channel type would be wrong: one process hosts many instances
	// per type (one per owning user) and they all share this one closure.
	sendFnFor := func(channelType string) agentchannels.SendFunc {
		raw := agentchannels.SendFunc(func(ctx context.Context, sessionID, agentName, source, role, text string) error {
			pid := ""
			// Per-request override (e.g. REST body `project`) wins, when it
			// names a real project; then the originating instance's own
			// configured project; then the sole project on the box.
			if ov := agentchannels.ProjectOverride(ctx); ov != "" && agentproject.Exists(agentsLayout, ov) {
				pid = ov
			}
			if pid == "" {
				pid = agentchannels.ChannelProject(ctx)
			}
			if pid == "" {
				if ids, err := agentproject.List(agentsLayout); err == nil && len(ids) == 1 {
					pid = ids[0]
				}
			}
			if source == "slack" || source == "telegram" {
				// A chat channel carries what a person wrote, whether its
				// instance was there at boot or added later. REST is an API
				// token (often a script) and A2A another agent, often
				// replying to the session's own task: neither is marked.
				ctx = teamlink.WithPersonMessage(ctx)
			}
			return agentsPool.SendWithProject(ctx, sessionID, agentName, source, role, text, pid)
		})
		return agentchannels.WrapSendFunc(raw, agentsLayout, agentsPool, func(sessionID, agentName, source, text string) {
			if err := agentsMgr.RefreshSession(sessionID); err != nil {
				log.Warn().Err(err).Str("session", sessionID).Msg("agents: refresh session after provider switch failed")
			}
			agentsBcast.PublishRaw(sessionID, agentName, "text_delta", text)
			agentsBcast.PublishRaw(sessionID, agentName, "done", "")
			channelReg.DispatchAgentEvent(sessionID, agentevent.AgentEvent{Type: agentevent.TextDelta, Text: text})
			channelReg.DispatchAgentEvent(sessionID, agentevent.AgentEvent{Type: agentevent.Done})
		})
	}

	// PAT service is needed by the REST channel (per-request Bearer auth).
	// Instantiated here so channelsetup.All can pass it in; the handler
	// further below reuses the same instance.
	tokensSvc := accesstoken.NewServiceFromDB(db)

	// Ticket REST surface: a PAT may stand in for the session cookie on the
	// ticket endpoints, for projects that switched the API on. Wired here
	// rather than beside the dispatcher because tokensSvc lives at this
	// point in boot.
	agentstool.SetTicketAPIAuth(tokensSvc, authSvc)
	// A CLI token is useless without the address to send it to, and on a
	// host behind a proxy that address is not the loopback port.
	clitoken.SetBaseURL(configsSvc.AppURL)
	slackch.SetAppURL(configsSvc.AppURL)
	// !link / !status on a Team agent's chat open it in the Team app.
	slackch.SetTeamSessionPath(agentstool.TeamSessionPath)
	// CLI tokens are signed statements, not rows in a map: the app's own
	// session secret is what lets ANY process — including a successor that
	// booted after the token was minted — verify one. Rotating that secret
	// invalidates outstanding CLI tokens too, which is the behaviour
	// somebody rotating it expects.
	clitoken.SetSecret(configsSvc.SessionSecret)
	// The per-spawn MCP credentials are signed with the same key and for
	// the same reason: an agent outlives the daemon that spawned it, and a
	// successor must be able to verify a token it never issued.
	mcp.SetScopedTokenSecret(configsSvc.SessionSecret)

	// One call wires every built-in channel: setup.All handles EnsureChannel,
	// config load, NewChannel, setters, and registry.Add per transport.
	// Adding a new channel = subpackage + composer in channels/setup; this
	// line never changes.
	channelStore := agentchannels.NewDBStore(db)
	channelStore.Configs = configsSvc
	// Channels added after boot (a Team agent's own bot, a per-user
	// instance saved from the dashboard) take their dispatch from
	// SendFuncFor. Without this they get nil and the first message panics.
	// The closure does not depend on the transport, so one serves all.
	channelReg.WithSendFunc(sendFnFor("runtime"))
	bootClk := newBootClock()
	channelsetup.All(channelReg, channelStore, sendFnFor, tokensSvc)
	bootClk.mark("channels set up")

	// Team agents as A2A servers (/integrations/a2a/<agent_id>). One channel
	// serves every agent; each agent's connection row decides if it answers.
	a2aSrv := a2aserver.New(agentstool.A2ADirectory(), a2aserver.NewStore(db), tokensSvc, configsSvc.AppURL)
	channelReg.Add(a2aSrv, nil)
	a2aSrv.SetSendFunc(sendFnFor("a2a"))
	agentstool.SetA2AServer(a2aSrv)
	// Team agents over the OpenAI-compatible endpoint ("model": "agent:<handle>").
	agentrest.SetAgentDirectory(agentstool.RESTDirectory())

	// Wire each channel's workflow integration surface — registers
	// per-event + per-action descriptors and attaches the inbound
	// event sink that fires router.Dispatch. Per-channel calls so
	// telegram/rest can opt in independently as they grow workflow
	// surfaces.
	wfsetup.RegisterSlackIntegration(wfMgr.Integration, channelReg, wfMgr.Router, wfMgr.MCP.Pickers)

	bootClk.mark("workflow slack integration")
	// ── Connectors (LLM-facing via MCP) ──────────────────────────
	// Register the code-side definitions for dispatch and auto-seed
	// one DB row per Key on first boot. The MCP server below is the
	// runtime entry point for LLM clients.
	connectorsSvc := connectors.NewServiceFromDB(db)
	connectorsSvc.SetEnc(encSvc)
	connectorsSvc.SetConfigs(configsSvc)
	metricsRec := metrics.NewSimpleRecorder()
	connectorsSvc.SetMetrics(metricsRec)
	// An agent's tier defaults and "include new connectors" toggle reach
	// only what its owner's own catalog lists — not the triggering user's.
	ownerCatalog := func(ctx context.Context, userID string) ([]connectors.CatalogEntry, error) {
		u, err := authSvc.GetUserByID(ctx, userID)
		if err != nil {
			return nil, err
		}
		ctx = connectors.WithoutAgentScope(ctx)
		return connectorsSvc.AgentCatalog(ctx, userID, authSvc.GetUserFilterTagIDs(ctx, userID), u.IsAdmin())
	}
	teamSvc.SetOwnerCatalog(ownerCatalog)
	// "Frequent ops" in a Team agent's spawn prompt: its most used and
	// pinned ops, callable without discovery.
	teamSvc.SetFrequent(func(ctx context.Context, agentID string, allow map[string]func(string) bool) string {
		return connectorsSvc.FrequentBlock(connectors.WithoutAgentScope(ctx), agentID, allow)
	})
	teamSvc.SetOwnerReach(func(ctx context.Context, userID string) (team.Reach, error) {
		cat, err := ownerCatalog(ctx, userID)
		if err != nil {
			return nil, err
		}
		return team.ReachOf(cat), nil
	})
	// A "Same as me" agent run by its caller follows the caller's own
	// reach, which may hold connectors its owner never sees; their tiers
	// come from here so tier defaults still apply to them.
	// A connector an agent's owner lends runs as that owner for a person
	// chatting who cannot reach it (see connectors.LendingScope).
	connectorsSvc.SetIdentityLookup(func(ctx context.Context, userID string) (*entity.User, []string, error) {
		u, err := authSvc.GetUserByID(ctx, userID)
		if err != nil {
			return nil, nil, err
		}
		return u, authSvc.GetUserFilterTagIDs(ctx, userID), nil
	})
	teamSvc.SetConnectorTiers(func(ctx context.Context) (map[string]string, error) {
		rows, err := connectorsSvc.List(connectors.WithoutAgentScope(ctx))
		if err != nil {
			return nil, err
		}
		out := make(map[string]string, len(rows))
		for _, r := range rows {
			if mod, ok := connectorsSvc.Module(r.Key); ok {
				out[r.ID] = team.TierOf(mod.Meta.DefaultTags)
			}
		}
		return out, nil
	})

	// Map an agent session to the Slack bot that owns it, so the Slack
	// connector's "Sent using @bot" footer always names the session
	// owner's bot — regardless of which connector instance does the send.
	// A Slack session id carries its instance's prefix (slack-<owner>-…);
	// we find the channel that claims it and read its resolved bot id.
	connectorsSvc.SetSessionOwnerBotResolver(func(sessionID string) (string, bool) {
		if sessionID == "" {
			return "", false
		}
		for _, ch := range channelReg.Channels() {
			sc, ok := ch.(*slackch.Channel)
			if !ok || !sc.OwnsSession(sessionID) {
				continue
			}
			if bot := sc.BotUserID(); bot != "" {
				return bot, true
			}
			return "", false
		}
		return "", false
	})

	// Map an agent session to the wick user that owns it (session.Meta.UserID),
	// so per-owner connector ops (data tables) attribute create/access to the
	// human behind the session — agent spawns authenticate with a shared
	// internal token, so the token's principal is not the real owner.
	sessionOwner := func(sessionID string) (string, bool) {
		if sessionID == "" {
			return "", false
		}
		if sess, ok := agentsMgr.Registry().Session(sessionID); ok && sess.Meta.UserID != "" {
			return sess.Meta.UserID, true
		}
		return "", false
	}
	connectorsSvc.SetSessionOwnerUserResolver(sessionOwner)
	// The same owner decides whether an MCP caller that names a session by
	// header or session_id argument may use what that session lends.
	mcphandlers.SetSessionOwnerResolver(sessionOwner)

	// Name people to the model instead of handing it a uuid. The id stays the
	// stored value (a name freezes at write time and goes stale on a rename);
	// this resolves it per call, the same way the web UI does.
	connectorsSvc.SetUserNameResolver(func(userID string) (string, bool) {
		if userID == "" {
			return "", false
		}
		u, err := authSvc.GetUserByID(context.Background(), userID)
		if err != nil || u == nil || u.Name == "" {
			return "", false
		}
		return u.Name, true
	})

	// Filter tags per user, so a connector's own account gate (custom
	// connectors) honours per-account tag shares like the account list does.
	connectorsSvc.SetUserFilterTagResolver(authSvc.GetUserFilterTagIDs)

	// Surface connector run start/finish to the conversation SSE stream so a
	// running tool call can show a per-run Cancel button (the FE needs the run
	// id, which only exists inside connectors.Service).
	connectorsSvc.SetRunObserver(func(ev connectors.RunEvent) {
		agentsBcast.PublishConnectorRun(ev.SessionID, ev.RunID, ev.ConnectorID, ev.OperationKey, string(ev.Status), ev.Running)
	})

	// Hot-reload poller: built here where pluginMgr + connectorsSvc are
	// both in scope, started in Run with the server lifetime ctx.
	var pluginReloader *connplugin.Reloader
	if pluginMgr != nil {
		pluginReloader = connplugin.NewReloader(connplugin.DefaultDir(), connectorsSvc, pluginMgr, 0, pluginStore)
		pluginReloader.SetModuleObserver(wfMgr.Connectors.Register, wfMgr.Connectors.Unregister)
	}
	// Wire the connectors service into the agents tool so the session
	// Config tab can read connector field schemas + AllowSessionConfig.
	agentstool.SetConnectors(connectorsSvc)

	bootClk.mark("connector services wired")
	// Wire the agent factory's connector-catalog loader now that the
	// connectors service exists. The loader runs at every agent spawn,
	// listing only connector definitions whose Meta.Key has at least
	// one instance with status="ready" — so the model never sees a
	// connector the operator hasn't finished configuring. A 2s ctx
	// budget keeps a slow DB from stalling spawn.
	//
	// DISABLED: the injected catalog lists connector KEYS but not the
	// per-instance ids, and it renders the global registry rather than the
	// caller's visible set — so the agent saw connectors it couldn't use and
	// mis-referenced them (id/uuid not carried, and each user's visible list
	// differs). Left nil so the factory skips the section entirely; the agent
	// discovers connectors via wick_list/wick_search/wick_get, which are
	// already scoped per caller. Re-enable once the catalog is per-user and
	// carries instance ids.
	//
	// agentsFactory.ConnectorCatalogLoader = func() string {
	// 	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	// 	defer cancel()
	// 	rows, err := connectorsSvc.List(ctx)
	// 	if err != nil {
	// 		return ""
	// 	}
	// 	ready := make(map[string]bool, len(rows))
	// 	for _, row := range rows {
	// 		if connectorsSvc.Status(row) == "ready" {
	// 			ready[row.Key] = true
	// 		}
	// 	}
	// 	return systemprompt.ConnectorCatalog(ready)
	// }

	// Workflow connector nodes run through the connectors service —
	// wire after the service is built.
	wfMgr.Connectors.SetExecutor(wfsetup.ConnectorsExecutor(connectorsSvc))
	// Run identity-gated connector ops as the workflow owner — headless
	// runs have no cookie session to stamp login.GetUser. See connector
	// node executor.
	wfMgr.Connectors.SetUserResolver(wfsetup.UserResolverAdapter(authSvc))
	// run_code nodes: Code Mode as the workflow owner, every wick.call
	// through RunCodeAs. Workflows have no session, so no session
	// connectors ("").
	wfMgr.WithCodeRunner(func(ctx context.Context, req codemode.Request, u *entity.User, tagIDs []string) (*codemode.Result, error) {
		return mcphandlers.RunCodeAs(ctx, connectorsSvc, agentsLayout, req, "", u, tagIDs)
	})

	// Resolve every tool meta up front — wick stamps the mount path
	// from meta.Key so modules never have to. (Earlier here than in
	// past versions: wickmanager.Module needs the resolved tool list
	// for its tool_list / tool_get ops, so we have to compute this
	// before registering wickmanager.)
	var allItems []tool.Tool
	for _, m := range modules {
		meta := m.Meta
		meta.Path = "/tools/" + meta.Key
		allItems = append(allItems, meta)
	}
	// Jobs and connectors are appended after the tools; liveItems below
	// rebuilds the tool part per call and keeps this tail.
	bootToolItems := len(allItems)

	// workflow is a built-in single-instance connector that exposes the
	// workflow engine's full Tier 1/2/3 MCP surface. Lets any AI client
	// (Claude Desktop, ChatGPT, Gemini) create/edit/test/run workflows
	// over MCP without native file access. Late-bound here because it
	// needs wfMgr.MCP — the resolved Ops bundle built during workflow
	// bootstrap above.
	if wfMgr != nil && wfMgr.MCP != nil {
		wfRunner := wftest.New(wfMgr.Engine, wfMgr.Service, wfMgr.Layout)
		connectors.Register(wfconn.ModuleWithRunner(wfMgr.MCP, wfRunner))
		// Data tables ride the same Ops bundle but live in their own
		// connector so table access can be tagged and audited apart from
		// the workflow authoring surface.
		connectors.Register(dtconn.Module(wfMgr.MCP))
	}

	// Tickets and notes are two connectors, not one: notes work on a
	// session that belongs to no ticket, so note-taking has to be
	// grantable without any access to the ticket board.
	connectors.Register(ticketconn.Module(agentsLayout))
	connectors.Register(notesconn.Module(agentsLayout))
	connectors.Register(sourceconn.Module(agentsLayout))

	// Notes follow their session when it changes ticket. Wired as a hook
	// because internal/agents/notes already imports internal/agents/ticket
	// to resolve a scope, so the ticket package cannot call it directly.
	ticket.SetNotesMover(agentnotes.MoveForSession)

	bootClk.mark("built-in connectors A")
	// wickmanager is a built-in single-instance connector that exposes
	// wick's own management plane (apps, jobs, tools, connectors,
	// process lifecycle) via the same connector contract every
	// downstream connector uses. Register here, after all services
	// the handlers need are constructed but before Bootstrap so the
	// fixed instance gets seeded in the same pass as user connectors.
	// The admin handler that serves People & usage is built further down;
	// the usage_* ops read it through this variable once it exists.
	var adminUsage wickmanager.UsageSource
	var adminPeople wickmanager.PeopleSource
	var adminSystem *admin.Handler
	var pluginsHandler *manager.PluginsHandler
	// Set once tagsSvc exists; connector_delete reads it to drop the
	// owner tag with the instance, like the connectors page does.
	var ownerTagDeleter func(ctx context.Context, connectorID string) error
	connectors.Register(wickmanager.Module(wickmanager.Deps{
		DeleteOwnerTag: func(ctx context.Context, connectorID string) error {
			if ownerTagDeleter == nil {
				return nil
			}
			return ownerTagDeleter(ctx, connectorID)
		},
		Usage:    func() wickmanager.UsageSource { return adminUsage },
		Sessions: agentsLayout,
		People:   func() wickmanager.PeopleSource { return adminPeople },
		Marketplace: func() wickmanager.MarketplaceSource {
			if pluginsHandler == nil {
				return nil
			}
			return pluginsHandler
		},
		LiveHandover: func() map[string]any {
			if adminSystem == nil {
				return nil
			}
			return adminSystem.ServingPayload()
		},
		ForceSwap: func(expectedVersion string) (map[string]any, error) {
			if adminSystem == nil {
				return nil, fmt.Errorf("system handler unavailable")
			}
			return adminSystem.ManagerForceSwap(expectedVersion)
		},
		AlertDoors: func(ctx context.Context, userID string) []string {
			rows, err := channelIdentities.ActiveForUser(ctx, userID)
			if err != nil {
				return nil
			}
			out := make([]string, 0, len(rows))
			for _, r := range rows {
				out = append(out, r.InstanceKey)
			}
			return out
		},
		Configs:    configsSvc,
		Connectors: connectorsSvc,
		Jobs:       jobsSvc,
		Login:      authSvc,
		Tools:      allItems,
		ToolsFn:    liveToolItems,
		AppName:    appname.Resolve(),
		Prompts:    promptGuard,
		AgentOf: func(sessionID string) string {
			if p := teamSvc.AgentFor(context.Background(), sessionID); p != nil {
				return "@" + p.Handle
			}
			return ""
		},
	}))
	connectors.Register(notifications.Module(notifications.Deps{
		DB:   db,
		Push: pushSvc,
	}))
	// Skins: user-installable stylesheets over a built-in theme. Served while
	// ui_skins_enabled is on (the default); with it off the theme pickers and
	// every page render exactly as before.
	skinStore := skins.NewStore(filepath.Join(connplugin.RootDir(), "skins"), func() bool {
		return configsSvc.Get(configs.KeyUISkinsEnabled) == "true"
	})
	ui.SetSkinProvider(skinStore)
	// delegationSvc is declared with the spawn factory above and assigned
	// much further down, once every service it needs exists. The
	// sub-agents connector closes over the variable, not its value.

	// Sub-agent delegation. Registered here — before Bootstrap — so its
	// fixed instance is seeded in the same pass as every other connector,
	// even though the delegation service itself is built much further
	// down. The closure is what bridges that gap: it is not called until
	// an op runs, by which time delegationSvc is assigned.
	connectors.Register(subagents.Module(subagents.Deps{
		Service: func() *delegation.Service { return delegationSvc },
		Layout:  agentsLayout,
		TeamChats: func(ctx context.Context, sessionID string) any {
			if tc := agentstool.TeamLinkedChats(ctx, sessionID); len(tc) > 0 {
				return tc
			}
			return nil
		},
	}))

	// Team messaging over A2A. Same late binding as sub-agents: the Hub
	// needs the Team service and the pool, built further down.
	var (
		teamHub     *teamlink.Hub
		teamHubOnce sync.Once
	)
	hub := func() *teamlink.Hub {
		teamHubOnce.Do(func() {
			if teamSvc == nil {
				return
			}
			d := poolDeliverer{pool: agentsPool, channels: channelReg}
			teamHub = agentstool.NewTeamLinkHub(teamSvc, func(ctx context.Context, sessionID, text string) error {
				return d.DeliverToSession(ctx, sessionID, "", text)
			})
			// A teammate restarting or queued shows on its task's card.
			agentsPool.SetOnWaitChange(teamHub.RefreshWaiting)
		})
		return teamHub
	}
	connectors.Register(teamlinkconn.Module(teamlinkconn.Deps{Hub: hub, AgentOf: agentstool.TeamCallerOf, SessionUser: agentstool.SessionUserOf, InRoom: agentstool.InTicketRoom, Lookup: agentstool.TeamSessionLookup, SetHold: agentstool.SetTeamHold,
		ReadChat: func(sessionID string, offset, limit int, order, detail string) (map[string]any, error) {
			return ticketconn.ReadConversation(agentsLayout, sessionID, ticketconn.ConversationPage{Offset: offset, Limit: limit, Order: order, Detail: detail})
		}}))
	// wick_roles / wick_roles_set: an agent's own roles, on every Team agent.
	mcphandlers.RolesRead = agentstool.SessionRolesGet
	mcphandlers.RolesWrite = agentstool.SessionRolesSet
	// Access requests: an agent asks a person to approve actions its own
	// access cannot run; approved ones run with the approver's access.
	{
		d := poolDeliverer{pool: agentsPool, channels: channelReg}
		wireAccessRequests(db, connectorsSvc, authSvc, teamSvc, channelReg,
			func(ctx context.Context, sessionID, text string) error {
				return d.DeliverToSession(ctx, sessionID, "", text)
			},
			configsSvc.AppURL, agentsLayout)
	}
	// Session secrets: values a person hands a session through the Slack
	// form, encrypted; the agent gets tokens, a script resolves them.
	{
		d := poolDeliverer{pool: agentsPool, channels: channelReg}
		cr := credreq.New(db, encSvc)
		cr.SetWaker(func(ctx context.Context, sessionID, text string) error {
			return d.DeliverToSession(ctx, sessionID, "", text)
		})
		slackch.SessionSecrets = cr
		agentstool.SetSessionSecrets(cr)
		// Session connector setup from Slack: a Fill in card instead of the
		// web-only modal when the session lives in a Slack thread.
		slackch.WakeSession = func(ctx context.Context, sessionID, text string) error {
			return d.DeliverToSession(ctx, sessionID, "", text)
		}
		slackch.SessionConfigForm = func(sessionID, instID string, keys []string) (string, []slackch.ConfigField, error) {
			label, fs, err := mcphandlers.SessionConfigForm(connectorsSvc, agentsLayout, sessionID, instID, keys)
			out := make([]slackch.ConfigField, 0, len(fs))
			for _, f := range fs {
				cf := slackch.ConfigField{Key: f.Key, Help: f.Help, Type: f.Type, Value: f.Value, Placeholder: f.Placeholder}
				for _, o := range f.Options {
					cf.Options = append(cf.Options, o.Value)
				}
				out = append(out, cf)
			}
			return label, out, err
		}
		slackch.SessionConfigSave = func(sessionID, instID string, values map[string]string) ([]string, error) {
			return mcphandlers.StoreSessionConfigFromUser(connectorsSvc, agentsLayout, sessionID, instID, values)
		}
		mcphandlers.SlackConfigCard = func(ctx context.Context, sessionID, instID, label, reason string, keys []string) (bool, error) {
			for _, c := range channelReg.Channels() {
				if sc, ok := c.(interface {
					OwnsSession(string) bool
					PostSessionConfigCard(context.Context, string, string, string, string, []string) (bool, error)
				}); ok && sc.OwnsSession(sessionID) {
					return sc.PostSessionConfigCard(ctx, sessionID, instID, label, reason, keys)
				}
			}
			return false, nil
		}
		go func() {
			for {
				if n, err := cr.Sweep(context.Background()); err != nil {
					log.Warn().Err(err).Msg("credreq: sweep failed")
				} else if n > 0 {
					log.Info().Int("requests", n).Msg("credreq: wiped idle session secrets")
				}
				time.Sleep(10 * time.Minute)
			}
		}()
	}
	connectors.Register(teamagentsconn.Module(teamagentsconn.Deps{Ops: agentstool.TeamAgentOps}))
	agentstool.SetTeamHub(hub)
	agentsFactory.LinkedChatsLoader = agentstool.TeamLinkedChatsPrompt
	agentsFactory.ListenPromptLoader = channelReg.ListenPrompt
	agentsFactory.LinkedSessionsLoader = func(sessionID string) string { return sessionlink.Prompt(agentsLayout, sessionID) }
	// team_* tools only in a Team agent's session with a reachable teammate.
	mcphandlers.TeamToolsVisible = func(ctx context.Context, sessionID string) bool {
		h := hub()
		id := agentstool.TeamCallerOf(ctx, sessionID)
		if h == nil || id == "" {
			return false
		}
		peers, err := h.Reachable(ctx, id)
		return err == nil && len(peers) > 0
	}

	bootClk.mark("built-in connectors B")
	// Custom connectors: replay admin-built definitions from the DB
	// into the registry. MUST run before Bootstrap so custom modules
	// ride the same instance seeding, allItems, and tag passes as
	// built-ins. Tags are late-bound below (tagsSvc doesn't exist yet).
	customConnSvc := customconn.New(customconn.Deps{
		DB:         db,
		Connectors: connectorsSvc,
		Keys:       configsSvc,
		BaseURL:    configsSvc.AppURL,
	})
	// Type-level sharing: a custom connector's creator always sees its type.
	connectorsSvc.SetTypeOwnerResolver(customConnSvc.OwnerOfKey)
	configsSvc.SetReplicaCustomLoaded(customConnSvc.ReplicaDefinitionLoaded)
	// Paste-page AI tab: the provider list resolves live per render /
	// per parse, so adding or disabling a provider instance shows up
	// without a restart. Only structured-output-capable providers
	// qualify (NewProviderAIParser returns nil otherwise).
	customConnSvc.SetAIProviders(func() []customconn.AIProviderEntry {
		provs, perr := wfsetup.NewCLIProviders()
		if perr != nil {
			return nil
		}
		out := []customconn.AIProviderEntry{}
		for _, p := range provs {
			if ai := customconn.NewProviderAIParser(p); ai != nil {
				out = append(out, customconn.AIProviderEntry{Name: p.Name(), Parser: ai})
			}
		}
		return out
	})
	// Generate jobs ("✨ Generate" buttons, the paste page's AI tab) run
	// queued behind the agent pool: each borrows a pool slot before it
	// forks a CLI, so a burst of clicks waits in line instead of
	// overloading the host. The provider defaults to the operator's
	// default_provider, read live.
	aigenSvc := aigen.New(aigen.Config{
		Gate: aigen.GateFunc(func(key, pType, pName string) (func(), bool) {
			if agentsPool == nil {
				return func() {}, true
			}
			return agentsPool.TryLease(key, pType, pName)
		}),
		Resolve: aigen.ListResolver(wfsetup.NewCLIProviders, func() string {
			return configsSvc.GetOwned("agents", "default_provider")
		}),
	})
	aigenSvc.Register(aigen.Kind{
		Name:     "connector-parse",
		MaxInput: 8 * 1024,
		Validate: func(in aigen.Input) error { return customconn.CheckPasteSize(in.Text) },
		Build: func(in aigen.Input) (wfprovider.StructuredRequest, error) {
			return customconn.AIParseRequest(in.Text), nil
		},
		Finish: func(res wfprovider.StructuredResult) (any, error) {
			return customconn.DraftFromAIResult(res)
		},
	})
	// "agent-persona": the Team app's New agent brief and Settings ›
	// Persona Generate / Improve.
	aigenSvc.Register(team.PersonaKindSpec())
	aigenHandler := aigen.NewHandler(aigenSvc)
	bootClk.mark("custom connector service ready")
	if err := customConnSvc.RegisterAllAtBoot(context.Background()); err != nil {
		log.Error().Err(err).Msg("custom connectors: boot registration failed")
	}
	// custom-connector is the management connector for custom defs:
	// the UI's create/update/re-sync/disable/delete lifecycle exposed
	// as admin-only MCP operations, so an LLM can build a connector
	// without the dashboard.
	connectors.Register(customconnector.Module(customconnector.Deps{
		Custom:     customConnSvc,
		Connectors: connectorsSvc,
	}))
	// wick_get lazily re-syncs custom MCP tool catalogs (throttled).
	connectorsSvc.SetCatalogRefresh(customConnSvc.RefreshIfStale)

	bootClk.mark("custom connectors replayed")
	if err := connectorsSvc.Bootstrap(context.Background(), connectors.All()); err != nil {
		log.Fatal().Msgf("connectors bootstrap: %s", err.Error())
	}

	// Give the notifier a way onto the chat channels. Done here rather than at
	// construction because the registry does not exist yet when the notifier is
	// built, and the notifier needs the registry to pick the right instance.
	channelNotifier.Channels = channelSenderFunc(channelReg.SendDirect)
	channelNotifier.Rooms = roomPosterFunc(channelReg.PostToRoom)

	// Wire Slack user-token lookup via the connectors service.
	// SetTokenRefreshFn + RefreshTokenMap seeds the initial userID→token cache
	// by calling auth.test once per Slack connector row configured in
	// user_token mode. A background ticker keeps the cache fresh every 5
	// minutes so new connector rows are picked up without a restart.
	//
	// Note: OAuth flow (start/callback) has moved to the generic connector
	// manager at /manager/connectors/{key}/oauth/*. The Slack channel only
	// needs token-refresh wiring for the send-proxy feature.
	// Team agents with their own Slack app or Telegram bot join the registry
	// here so the wiring below (identity, owner, tokens) reaches them too.
	bootClk.mark("connectors bootstrapped")
	agentstool.RegisterAgentSlackInstances(context.Background())
	agentstool.RegisterAgentTelegramInstances(context.Background())
	bootClk.mark("agent slack/telegram instances")
	wireChannel := func(ch agentchannels.Channel) {
		if slackCh, ok := ch.(*slackch.Channel); ok {
			// Team agent bots join the registry after RegisterSlackIntegration
			// ran (and hot-added bots after boot), so they never got the
			// workflow sink: their events and button clicks fired no trigger.
			if !slackCh.HasWorkflowEventSink() {
				wfsetup.AttachSlackWorkflowSinkKeyed(slackCh, wfMgr.Router, channelReg.InstanceKeyOf(ch))
			}

			// Wire the refresh function so RefreshTokenMap can rebuild the map
			// from connector rows without a server restart.
			slackCh.SetTokenRefreshFn(func(ctx context.Context) map[string]string {
				return buildSlackUserTokenMap(ctx, connectorsSvc)
			})

			// Seed the initial cache synchronously (same behaviour as before,
			// but now stored in userTokenCache instead of a closed-over map).
			slackCh.RefreshTokenMap(context.Background())

			// ConnectorTokenFn is called on every cache miss. Returning false
			// signals resolveUserToken to trigger a background RefreshTokenMap
			// so subsequent requests will find the token in cache.
			slackCh.SetConnectorTokenFn(func(_ context.Context, _ string) (string, bool) {
				return "", false
			})

			// WickUserIDFn resolves a Slack user ID to a wick platform user ID
			// by scanning ConnectorAccount rows where ExternalUserID matches the
			// inbound Slack user ID and returning the stored WickUserID.
			slackCh.SetWickUserIDFn(func(ctx context.Context, slackUserID string) (string, bool) {
				rows, err := connectorsSvc.ListByKey(ctx, "slack")
				if err != nil {
					return "", false
				}
				for _, row := range rows {
					accs, err := connectorsSvc.ListAccounts(ctx, row.ID)
					if err != nil {
						continue
					}
					for _, acc := range accs {
						if acc.ExternalUserID == slackUserID && acc.WickUserID != "" {
							return acc.WickUserID, true
						}
					}
				}
				return "", false
			})

			// Email-based identity: a Slack-started session belongs to the
			// wick user behind the sender, so the agent runs with THAT
			// user's connector access — the same identity they would get by
			// opening the session in the web UI. Email is the join key
			// because it is the only field both sides agree on.
			slackCh.SetUserResolver(slackUserResolver{
				users:      authSvc,
				identities: channelIdentities,
				notifier:   channelNotifier,
				// Install-level switch, read live. Deliberately NOT the channel's
				// own config: channel rows are per-owner, so a per-channel toggle
				// would let any user with their own bot mint pending accounts.
				autoRegister: func() bool {
					return configsSvc.GetOwned("agents", "channel_auto_register") == "true"
				},
				// Same auto-approve domain list as Google sign-in. Slack
				// reports the workspace's verified email, so a listed domain
				// is the same claim the Google path accepts.
				autoApprove: func(email string) (bool, []string) {
					p := ssoSvc.SignupPolicy(entity.SSOProviderGoogle, email)
					return p.AutoApprove, login.SplitIDs(p.Tags)
				},
				// Which bot this resolver serves. A recorded identity must be
				// messaged back through the SAME instance: a Slack user id only
				// means something inside its own workspace.
				instanceKey: channelReg.InstanceKeyOf(ch),
			})

			// OwnerFn stamps the resolved wick user ID on the session.
			if agentsPool != nil {
				slackCh.SetOwnerFn(func(ctx context.Context, sessionID, userID string) {
					agentsPool.EnsureSessionOwner(ctx, sessionID, userID)
				})
			}

			// Record whether each reply reached its Slack thread, for the
			// web UI's "Sent to Slack" status on the bubble.
			slackCh.SetDeliveryFn(agentstool.RecordChannelDelivery)

			// Show a reply listen mode is holding the moment it arrives.
			slackCh.SetHeldFn(func(sessionID, text string, extras map[string]string) {
				agentstool.EmitSystemEvent(sessionID, store.KindListenHeld, text, extras)
			})
			// A reply held at its end ([silent] after text in a turn nobody
			// typed) shows in its session and goes to whoever decides.
			slackCh.SetReplyHeldFn(agentstool.NotifyHeldReply)
			// A person's turn that stayed empty after its [silent]
			// follow-up goes to the same handle.
			slackCh.SetEmptyNetFn(agentstool.NotifyEmptyReply)
			// Slack's native Stop button stops the thread's turn the way the
			// web UI's stop does.
			if agentsPool != nil {
				slackCh.SetStopFn(func(sessionID, by string) error {
					return agentsPool.KillBy(sessionID, "", by, "stopped from Slack")
				})
			}
			// Each reply a listening thread hears lands in its session at once.
			slackCh.SetHeardFn(func(sessionID, text string, extras map[string]string) {
				agentstool.EmitSystemEvent(sessionID, store.KindThreadHeard, text, extras)
			})

			// Background ticker: refresh every 5 minutes.
			go func(ch *slackch.Channel) {
				ticker := time.NewTicker(5 * time.Minute)
				defer ticker.Stop()
				for range ticker.C {
					ch.RefreshTokenMap(context.Background())
				}
			}(slackCh)
		}

		// Telegram identity. Same resolver, same install-level auto-register
		// switch, and the same approval gate as Slack — a second transport
		// that skipped them would be a way around the dashboard's own access
		// control.
		//
		// The join key differs because Telegram's API reports no email at
		// any scope: the channel synthesises a reserved-domain stand-in from
		// the sender's numeric id (see telegram/identity.go). An admin can
		// merge that placeholder account into the person's real one later;
		// the link survives because it is keyed on the numeric id.
		if tgCh, ok := ch.(*telegramch.Channel); ok {
			tgCh.SetUserResolver(slackUserResolver{
				users:      authSvc,
				identities: channelIdentities,
				notifier:   channelNotifier,
				autoRegister: func() bool {
					return configsSvc.GetOwned("agents", "channel_auto_register") == "true"
				},
				instanceKey: channelReg.InstanceKeyOf(ch),
			})
			if agentsPool != nil {
				tgCh.SetOwnerFn(func(ctx context.Context, sessionID, userID string) {
					agentsPool.EnsureSessionOwner(ctx, sessionID, userID)
				})
			}
		}
	}
	for _, ch := range channelReg.Channels() {
		wireChannel(ch)
	}
	// A bot connected while wick runs gets the same wiring.
	agentstool.SetChannelWirer(wireChannel)

	bootClk.mark("channel wiring")
	// ── Personal Access Tokens (MCP bearer auth) ─────────────────
	// tokensSvc instantiated earlier so the REST channel can reuse it.
	tokensHandler := accesstoken.NewHandler(tokensSvc, configsSvc)

	// ── OAuth 2.1 server (issues bearer tokens for MCP) ──────────
	// Issuer is the live app_url; the handler refreshes it from
	// configs.Service on every request, so admin URL edits take
	// effect without a restart.
	oauthSvc := oauth.NewServiceFromDB(db, configsSvc.AppURL())
	oauthHandler := oauth.NewHandler(oauthSvc, configsSvc)

	// ── MCP server (JSON-RPC over /mcp) ──────────────────────────
	// Bearer auth in front, connector dispatch behind. PAT and
	// OAuth-issued tokens both flow through the same middleware —
	// dispatch by prefix.
	scheduleStore := schedule.NewStore(db).SetLayout(agentsLayout)

	bootClk.mark("oauth + schedules")
	// ── Sub-agent delegation ─────────────────────────────────────
	// Sub-agents authenticate to the loopback MCP server with SCOPED
	// tokens (their triggering user + an already-narrowed tag set), never
	// with mcpInternalToken — that one maps to a synthetic admin and
	// would bypass tag filtering entirely, making a profile's tool
	// restrictions decorative.
	// Per-user MCP identity for top-level spawns. Without this every web
	// chat reaches the MCP server as the SAME synthetic admin, so connector
	// access control and tag filtering never apply — user A and user B are
	// indistinguishable. Minting per session makes the spawn authenticate
	// as the human who owns it.
	//
	// stripAdmin=false, unlike a sub-agent token: the principal here IS the
	// chatting human, so demoting them would remove their own admin-only
	// tools while narrowing nothing on their behalf.
	//
	// ok=false (no owner: legacy rows, cron, system jobs) makes the factory
	// fall back to the internal token rather than lose MCP access.
	// Shared between the delegation service (which computes the narrowing)
	// and the MCP minter above (which must apply it).
	delegationChildGrants := delegation.NewChildGrants()
	agentsFactory.SessionMCPToken = func(sessionID, callerUserID string) (func() (string, error), string) {
		// A running SUB-AGENT has an identity chosen for it: its triggering
		// human, with tags already intersected against the role's allowed
		// list. Honour that first — the delegation computing the narrowing
		// and this minter ignoring it is how a role's allowed_tags became
		// decorative (see delegation.ChildGrants).
		if g, ok := delegationChildGrants.Get(sessionID); ok {
			// stripAdmin=true: the narrowing is the whole point, so a child
			// must be tag-filtered even when the human who triggered it is
			// an administrator.
			return func() (string, error) {
				current, ok := delegationChildGrants.Get(sessionID)
				if !ok || current.UserID != g.UserID || !slices.Equal(current.TagIDs, g.TagIDs) {
					return "", fmt.Errorf("delegation MCP grant changed")
				}
				return mcpScopedTokens.IssueForSession(g.UserID, sessionID, g.TagIDs, true)
			}, g.UserID
		}
		sess, found := agentsMgr.Registry().Session(sessionID)
		if !found {
			return nil, ""
		}
		// WHOSE access this spawn gets. The caller wins when a human
		// triggered it: a turn must run with the reach of the person who
		// asked for it, not of whoever happens to own the conversation.
		//
		// Keying this on the owner alone was a privilege escalation on any
		// shared session — a Slack thread is multi-user by design, so a
		// teammate replying into an admin's thread had their turn served
		// with the admin's connectors. It also quietly disabled
		// RespawnOnCallerChange, which kills the process precisely so the
		// next turn can be minted for the new caller.
		//
		// The owner remains the fallback for spawns with no human behind
		// them — a schedule fire, a cron job — where there is no caller to
		// be faithful to. Either way the identity is a real user's own, so
		// this can only narrow what a spawn reaches.
		//
		// A Team agent's session follows the agent's run_as mode instead:
		// "owner" always runs as the agent's owner, "caller" as above but
		// falling back to the agent's owner. The agent's checklist narrows
		// either identity — the scope resolver applies it on every MCP
		// request, and a deleted agent resolves to deny-all.
		identity := team.SpawnIdentity(sess.Meta, teamSvc.AgentFor(context.Background(), sessionID), callerUserID)
		if identity == "" {
			return nil, ""
		}
		// The session rides in the token as well as in the per-spawn
		// header. claude sends the header; codex cannot send any header at
		// all, so without this its calls have no session to resolve and
		// every session-scoped tool falls back to whatever id the model
		// remembered to type.
		return func() (string, error) {
			return mcpScopedTokens.IssueForSession(identity, sessionID,
				authSvc.GetUserFilterTagIDs(context.Background(), identity), false)
		}, identity
	}
	delegationSvc = &delegation.Service{
		Repo:     delegation.NewRepo(db),
		Children: delegationChildGrants,
		Runner:   delegation.NewPoolRunner(agentsPool, agentsLayout, agentsMgr.Register),
		Stream:   agentstool.NewDelegationStream(agentsBcast),
		Tokens:   mcpScopedTokens,
		Tags:     authSvc,
		// Phase 3: private git worktrees for sub-agents that edit code.
		// Falls back to the shared workspace (with a note) on non-git
		// projects rather than refusing the work.
		Workspaces: delegation.NewGitWorktrees(agentsLayout),
		// Phase 2/4: where an async result goes once it lands.
		Deliver: poolDeliverer{pool: agentsPool, channels: channelReg},
		// @handle lines naming a Team agent go over the Team A2A link.
		TeamRouter: agentstool.TeamMentionRouter{Hub: hub},
		// Take-over: a human steering a running sub-agent.
		Steerer: poolSteerer{pool: agentsPool},
		// Keeps the "leader stopped, sub-agents still running" thread notice
		// honest: each detached child that ends re-reports the remaining set,
		// so the notice is edited rather than left claiming stale work.
		OnDetachedChange: func(parentSessionID string, survivors []delegation.Survivor) {
			out := make([]agentchannels.DetachedSurvivor, 0, len(survivors))
			for _, sv := range survivors {
				out = append(out, agentchannels.DetachedSurvivor{
					Handle: sv.Handle, ProfileKey: sv.ProfileKey,
				})
			}
			channelReg.DispatchDetachedSurvivors(parentSessionID, out)
		},
		// Background sub-agents in a channel thread: one start ping each, and
		// a banner kept up from the same rows the web UI's sub-agent rail
		// spins on, so Slack does not read as finished while they work.
		OnBackgroundStart: func(parentSessionID string, st delegation.BackgroundStart) {
			channelReg.DispatchBackgroundStart(parentSessionID, channelSurvivor(st.Agent), st.Task, st.Queued)
		},
		OnBackgroundChange: func(parentSessionID string, active []delegation.Survivor) {
			// Recomputed whole: the set also carries the teammates the
			// session waits on, which active does not know.
			if bgSets != nil {
				bgSets.report(parentSessionID)
			} else {
				channelReg.DispatchBackgroundAgents(parentSessionID, channelSurvivors(active))
			}
			// And the Team roster, whose card shows the same set.
			agentstool.TeamSubagentsChanged(parentSessionID)
		},
		// Messaging: make an exited sub-agent addressable again, and say
		// so when it can only come back without its memory.
		Waker: poolWaker{pool: agentsPool, layout: agentsLayout},
		// Continue: the same check, asked before a continuation rather
		// than before a message, so a leader is told when its sub-agent
		// came back to the session without its memory.
		Resumable: poolWaker{pool: agentsPool, layout: agentsLayout}.resumable,
		// Lets the sweeper tell a slow sub-agent from one that exited
		// without its run ever being closed — the difference between
		// leaving it alone and rescuing a stranded delegation.
		AgentAlive: func(childSessionID, agentName string) bool {
			for _, a := range agentsPool.ActiveSnapshot() {
				if a.SessionID == childSessionID {
					return true
				}
			}
			return false
		},
		// Continue refuses while the child's previous turn still runs, so
		// it never starts a second process on the same session.
		AgentBusy: func(childSessionID, agentName string) bool {
			return slices.Contains(turnSessions(agentsPool), childSessionID)
		},
		// Where a draining predecessor lists the sub-agents it is still
		// running — the same dir drainForUpgrade publishes into.
		DrainDir: agentsLayout.BaseDir,
		// Customer-facing drafts are masked on the way out. The drafter's
		// prompt asks it not to include credentials; this is what makes
		// that true when a prompt injection asks otherwise.
		Secrets: secretValuesFor(configsSvc),
		ProjectRoot: func(ctx context.Context, projectID string) string {
			if projectID == "" {
				return ""
			}
			return agentsLayout.ProjectDir(projectID)
		},
		// Inheritance chain for a sub-agent whose role names no provider:
		// the parent conversation first, then its project. Deliberately NOT
		// the global DefaultProvider — that is a new-session default, and
		// falling through to it is how delegated work ended up on whichever
		// instance was configured globally instead of the one its own
		// conversation runs on.
		SessionTarget: func(sessionID string) (provider.RunTarget, bool) {
			prov, model, ok := agentsession.ActiveRunTarget(agentsLayout, sessionID)
			if !ok {
				return provider.RunTarget{}, false
			}
			return provider.RunTarget{Provider: prov, ModelID: model}, true
		},
		ProjectTarget: func(projectID string) (provider.RunTarget, bool) {
			p, err := agentproject.Load(agentsLayout, projectID)
			if err != nil {
				return provider.RunTarget{}, false
			}
			return provider.RunTarget{
				Provider: p.Meta.Defaults.Provider,
				ModelID:  p.Meta.Defaults.Model,
			}, true
		},
		AskTimeout: time.Duration(intOr(
			configsSvc.GetOwned("agents", "sub_agents_ask_timeout_min"),
			agentconfig.DefaultGeneralConfig().SubAgentsAskTimeoutMin,
		)) * time.Minute,
		InboxCap: intOr(
			configsSvc.GetOwned("agents", "sub_agents_inbox_cap"),
			agentconfig.DefaultGeneralConfig().SubAgentsInboxCap,
		),
		// Resolved per call, so flipping the kill-switch or tightening a
		// ceiling takes effect on the next delegation, not the next boot.
		LimitsFn: func() delegation.Limits { return delegationLimits(configsSvc) },
	}
	// Hand the same service to the HTTP layer so the rail panel, the
	// interrupt endpoints and the leader-kill cascade all act on the very
	// delegations the MCP tool created.
	agentstool.SetDelegation(delegationSvc)
	// A channel's background banner asks again once it has gone stale, so a
	// sub-agent that died without closing its row cannot hold it forever.
	bgSets = newBackgroundSets(delegationSvc, hub, channelReg, agentstool.TeamHidesTeammates)
	channelReg.SetBackgroundRecheck(bgSets.recheck())
	// A Team task the session sent moved: a just-sent working task gets
	// its start ping, and the set (banner) follows every move.
	agentstool.SetOnTeamTaskMoved(teamTaskMoved(bgSets, agentstool.TeamHidesTeammates, func(sessionID string, mate agentchannels.DetachedSurvivor, task string) {
		channelReg.DispatchBackgroundStart(sessionID, mate, task, false)
	}))
	// "Show teammates in channels" changed: the threads the agent waits
	// in repaint now, named or generic, not on the next task move.
	agentstool.SetOnTeamVisibilityChanged(bgSets.reportAgent)

	// Return board tasks whose worker vanished to the queue; without this
	// a crashed worker's claim pins its task forever.
	staleAfter := time.Duration(intOr(
		configsSvc.GetOwned("agents", "sub_agents_stale_claim_min"),
		agentconfig.DefaultGeneralConfig().SubAgentsStaleClaimMin,
	)) * time.Minute
	// Declare delegations to the drain tracker (the Service is a literal, so
	// it has no constructor to self-register from).
	delegationSvc.RegisterDrain()
	delegation.NewStaleClaimSweeper(delegationSvc.Repo, staleAfter).Start(context.Background())

	// Backstop for the serial queue: release slots held by delegations
	// that finished without clearing their flag, and restart queues whose
	// wake-up poke was lost. The poke path does the real work; this only
	// has to be eventually right.
	delegation.NewDelegationSweeper(delegationSvc, 15*time.Second).Start(context.Background())

	bootClk.mark("delegation wired")
	// Install the investigation roles once, so a team gets a working
	// incident workflow without writing seven prompts first. Marked in
	// configs afterwards: an operator's edits survive every restart, and
	// a role they deleted stays deleted.
	if err := delegation.SeedProductionRoles(context.Background(), delegationSvc.Repo,
		configSeedMarker{cfg: configsSvc, key: delegation.SeedMarkerKey}); err != nil {
		log.Warn().Err(err).Msg("agents: investigation roles not seeded")
	}

	// Sub-agents now run in the background unless a role opts into
	// foreground. Roles created before that change carry the old blocking
	// default because it was the only value create_agent ever wrote, so
	// move them once — see delegation.MigrateModeDefault.
	if err := delegation.MigrateModeDefault(context.Background(), delegationSvc.Repo,
		configSeedMarker{cfg: configsSvc, key: delegation.ModeMigrationMarkerKey}); err != nil {
		log.Warn().Err(err).Msg("agents: role mode default not migrated")
	}

	bootClk.mark("delegation roles seeded")
	mcpHandler := mcp.NewHandler(connectorsSvc).
		WithBuildInfo(releaseAppVersion, buildCommit, buildTime).
		WithAppURL(configsSvc.AppURL).
		WithDB(db).
		WithAskUser(askUsersMgr).
		WithAskUserPolicy(func(sessionID string) (bool, string) {
			// Resolved per session origin — independent of the master
			// command gate. ui/external → global agents.ask_user_mode;
			// slack/telegram/rest → that channel's own ask_user_mode.
			return askUserPolicy(db, configsSvc, agentsLayout, sessionID)
		}).
		WithPool(agentsPool, agentsLayout).
		// wick_usage answers "what is left on the account" as well as
		// "what has this cost". The reading comes from the agents tool's
		// paced probe cache, so an agent asking cannot contribute to the
		// rate limit it is asking about.
		WithAccountQuota(func(ctx context.Context, key string) (mcphandlers.AccountQuota, bool) {
			q, ok := agentstool.ProviderAccountQuota(ctx, key)
			if !ok {
				return mcphandlers.AccountQuota{}, false
			}
			// Everything the Usage panel shows, minus the account email:
			// it names a person and answers none of the questions this
			// reading exists for. A failed probe is passed through as
			// itself — a 401 has to arrive as "401", not as an account
			// with no windows, which reads as "you have nothing left".
			out := mcphandlers.AccountQuota{
				Provider: q.Provider, Supported: q.Supported, Reason: q.Reason,
				Connected: q.Connected, Plan: q.Plan, Org: q.Org,
				AuthMethod: q.AuthMethod,
				Pending:    q.Pending, Checking: q.Checking, Err: q.Err,
			}
			now := time.Now()
			if !q.ExpiresAt.IsZero() {
				out.ExpiresAt = q.ExpiresAt.UTC().Format(time.RFC3339)
			}
			if !q.FetchedAt.IsZero() {
				out.FetchedAt = q.FetchedAt.UTC().Format(time.RFC3339)
				out.AgeS = int(now.Sub(q.FetchedAt).Round(time.Second) / time.Second)
			}
			if d := q.NextAt.Sub(now); d > 0 {
				out.NextS = int(d.Round(time.Second) / time.Second)
			}
			for _, w := range q.Windows {
				row := mcphandlers.AccountQuotaWindow{
					Key:         w.Key,
					Label:       mcphandlers.QuotaWindowLabel(w.Key),
					Utilization: w.Utilization,
				}
				if !w.ResetsAt.IsZero() {
					row.ResetsAt = w.ResetsAt.UTC().Format(time.RFC3339)
					if d := w.ResetsAt.Sub(now); d > 0 {
						row.ResetsInS = int(d.Round(time.Second) / time.Second)
					}
				}
				if !w.ObservedAt.IsZero() {
					row.ObservedAt = w.ObservedAt.UTC().Format(time.RFC3339)
				}
				out.Windows = append(out.Windows, row)
			}
			return out, true
		}).
		WithSchedule(scheduleStore).
		WithThreadListen(channelReg.ThreadListen).
		WithRefreshSession(func(id string) error {
			syncSessionMeta(id)
			return nil
		})

	// Ops that start a long-running job (connector Track) are followed by a
	// watch in this store, mirrored into the caller's checklist.
	mcphandlers.SetAutoTrackStore(scheduleStore)
	mcphandlers.AutoTrackTodoNotify = agentstool.PublishTodoChanged

	// Expose the full MCP tool surface (ask_user, wick_set_title,
	// wick_session_info, connectors, providers, skills, wickmanager, …) to
	// the built-in in-process wick provider agent. It reuses the same MCP
	// dispatch + the same synthetic-admin identity the CLI providers use
	// over loopback — no new auth surface. nil provider = only shell/todo.
	wickprovider.SetToolProvider(func(scope wickprovider.ToolScope) []wickprovider.ExternalTool {
		ctx := context.Background()
		// Run as the human who owns the session, so an in-process agent sees
		// exactly the tools that user may reach. The CLI providers get this
		// from their per-session scoped token; the in-process path has no
		// bearer to carry, so the principal is resolved here and passed
		// directly. Ownerless session → zero identity → synthetic admin.
		id := agentToolIdentity(ctx, agentsMgr, authSvc, scope.SessionID)
		descs := mcpHandler.AgentToolDescriptorsAs(mcphandlers.WithSessionID(ctx, scope.SessionID), id)
		out := make([]wickprovider.ExternalTool, 0, len(descs))
		for _, d := range descs {
			name := d.Name
			out = append(out, wickprovider.ExternalTool{
				Name:        name,
				Description: d.Description,
				Params:      toSchemaMap(d.InputSchema),
				Handler: func(hctx context.Context, args map[string]any) (string, bool) {
					text, isErr := mcpHandler.CallAgentToolAs(hctx, name, args, scope.SessionID, id)
					return text, isErr
				},
			})
		}
		return out
	})

	bootClk.mark("mcp handler")
	// wickGateExemptTools mirrors the CLI gate's built-in always-allow
	// list (docs/guide/command-gate.md "wick's own read-only MCP tools
	// are gate-exempt") — read-only discovery / session-housekeeping
	// calls never warrant an approval popup regardless of whitelist
	// state. wick_execute and wick_skill_sync are deliberately NOT here:
	// they run real connector ops / write files and stay gated.
	wickGateExemptTools := map[string]bool{
		"wick_list": true, "wick_search": true, "wick_get": true, "wick_info": true,
		"wick_list_providers": true, "wick_skill_list": true, "wick_session_info": true,
		"wick_set_title": true, "wick_session_workspace": true, "ask_user": true,
		"todo":       true, // wick's own task-list tool — no side effects outside the session
		"wick_roles": true, // read-only: who is who on this agent
	}
	// Command gate for the wick provider's in-process tool dispatch.
	// Enforced natively (no subprocess PreToolUse hook), covering every
	// tool call — not just "shell" — the same catch-all scope
	// docs/guide/command-gate.md describes for the CLI providers:
	//   - exempt tools (read-only/no side effects): always allow
	//   - native fs tools (read_file/write_file/edit_file): always
	//     allow — fsResolvePath already confines them to the session
	//     workspace, equivalent to the CLI gate's in-scope auto-allow
	//     for Read/Write/Edit
	//   - shell: whitelist check (allowed_cmds), same as before
	//   - everything else (wick_execute, connector calls, unknown/future
	//     MCP tools): no whitelist concept applies, so ask — same as the
	//     CLI gate's "no scope to check → ask user" rule
	// "Ask" blocks synchronously on the SAME ApprovalManager the CLI
	// gate binary drives, so a wick tool call shows the identical modal
	// (with the identical approve_once/session/always/block choices) in
	// the same web UI.
	wickprovider.SetGateChecker(func(ctx context.Context, sessionID, toolName string, args map[string]any) (bool, string) {
		if configsSvc.GetOwned("agents", "gate_enabled") != "true" {
			return false, "" // gate off → allow
		}
		// PermissionMode mirrors the CLI providers' PermissionModeLoader
		// (server.go ~line 589): "bypass" means spawns run unguarded — no
		// hook installed for claude/codex, no approval prompt at all. wick
		// must honor the same policy: a card showing "locked (bypass)"
		// promised unguarded execution, so falling through to the approval
		// modal here (as it did before this check existed) broke that
		// promise — every non-whitelisted command sat waiting on a prompt
		// the operator was told wouldn't happen. gate_enabled=true +
		// permission_mode=bypass is exactly the config Slack/HTTP channels
		// use (no human available to answer a modal), so this combination
		// is expected, not a misconfiguration.
		permissionMode := configsSvc.GetOwned("agents", "permission_mode")
		if permissionMode == "" {
			permissionMode = "on"
		}
		if permissionMode == "bypass" {
			return false, ""
		}
		if wickGateExemptTools[toolName] {
			return false, ""
		}
		switch toolName {
		case "read_file", "write_file", "edit_file":
			return false, "" // scoped to the session workspace by fsResolvePath
		case "shell":
			cmd, _ := args["command"].(string)
			matcher := gate.NewMatcher(
				parseGateRules(configsSvc.GetOwned("agents", "allowed_cmds")),
				agentsLayout.ProjectsDir(),
			).WithAllowShellMetachars(configsSvc.GetOwned("agents", "allow_shell_metachars") == "true")
			if allow, _ := matcher.Decide(cmd); allow {
				return false, ""
			}
			// Not on the whitelist — fall through to the same ask-user
			// path as any other non-exempt tool, rather than a bare deny,
			// so the operator can approve a one-off command exactly like
			// the CLI providers' modal already allows.
			return wickRequestApproval(ctx, approvalMgr, agentsPool, sessionID, toolName, cmd)
		default:
			cmd := summarizeToolArgs(args)
			return wickRequestApproval(ctx, approvalMgr, agentsPool, sessionID, toolName, cmd)
		}
	})

	mcpAuth := mcp.NewAuthMiddleware(
		tokensSvc,
		authSvc,
		oauthSvc,
		strings.TrimRight(configsSvc.AppURL(), "/")+"/.well-known/oauth-protected-resource",
	).WithInternalToken(mcpInternalToken).WithScopedTokens(mcpScopedTokens)

	// Tools declare routes through a write-only Router; wick collects
	// them here so duplicate "METHOD PATH" across modules fails the boot
	// with a pointed error instead of silently clobbering each other at
	// mux.Handle. Module paths are relative to /tools/{meta.Key}; the
	// router prefixes the base per meta before mounting.
	toolsMux := http.NewServeMux()
	bootClk.mark("mcp gate wiring")
	tr := newToolRouter(configsSvc)
	for _, m := range modules {
		// Tool plugins mount on pluginTools below so they can come and go.
		if toolPlugins.Owns(m.Meta.Key) {
			continue
		}
		meta := m.Meta
		meta.Path = "/tools/" + meta.Key
		tr.withScope(meta, len(m.Configs) > 0, m.Register)
	}
	if err := tr.validate(); err != nil {
		log.Fatal().Msgf("%s", err.Error())
	}
	tr.mount(toolsMux)
	// Tool plugins: one dispatcher over the live set, same Ctx and the same
	bootClk.mark("tool routes mounted")
	// RequireToolAccess check as the built-ins above. Plugins loaded at boot
	// are mounted now; installs, updates, enables and disables while wick
	// runs go through toolPlugins.Reconcile → liveToolSink.
	pluginTools := newPluginToolRoutes(configsSvc, func(meta login.ToolMeta, next http.Handler) http.Handler {
		return authMidd.RequireToolAccess([]login.ToolMeta{meta})(next)
	})
	for _, m := range toolPlugins.Modules() {
		if err := pluginTools.set(m); err != nil {
			log.Warn().Str("tool", m.Meta.Key).Err(err).Msg("tool plugin: not mounted")
			tools.Unregister(m.Meta.Key)
			toolPlugins.Reject(m.Meta.Key, err)
		}
	}
	// Log the unauthenticated surface at boot. A webhook group answers
	// without a login, so which prefixes are open should be visible in the
	// startup log rather than discoverable only by reading module source.
	if prefixes := tr.WebhookPrefixes(); len(prefixes) > 0 {
		log.Info().
			Strs("prefixes", prefixes).
			Msg("tools: webhook groups mounted without authentication — handlers own request verification")
	}

	// Auto-start each embedded AI router at boot when the admin enabled it for
	// that router. MUST run after tr.mount — that's when the agents tool's
	// Register wires the airouter config store the autostart hook reads. When
	// any router is set to auto-start it joins the boot gate so the "Booting…"
	// screen waits for the routers to be ready. Skipped entirely (no gate step,
	// instant) when none auto-start.
	if agentstool.AirouterEnabled() && agentstool.AnyAirouterAutostart() {
		bootGate.Register("airouter")
		go func() {
			defer bootGate.Done("airouter")
			bootGate.SetPhase("starting-airouter")
			agentstool.AirouterAutostart(func(m string) { log.Warn().Msg(m) })
		}()
	}

	tagsSvc := tags.NewService(db)
	ownerTagDeleter = tagsSvc.DeleteOwnerTag
	// Who owns a connector instance, for who may approve a per-call
	// config override.
	connectorsSvc.SetOwnerCheck(func(ctx context.Context, userID, connectorID string) bool {
		owns, _ := tagsSvc.UserOwnsConnector(ctx, userID, connectorID)
		return owns
	})
	// Late-bind tags into the custom-connector service and link the
	// per-def access tags ([custom:<key> filter, Connector, category])
	// onto existing instance rows. Idempotent — rows that already carry
	// tags keep their admin edits.
	customConnSvc.SetTags(tagsSvc)

	// What a tool module is allowed to know about its caller. Wired here
	// rather than at the router, because tag NAMES need tagsSvc and that
	// only exists at this point in boot.
	//
	// Two doors, one shape: a browser session (Ctx.User) and a Personal
	// Access Token (WebhookCtx.TokenUser). Both carry the person's access
	// tags, so a tool everyone may read can still gate its writes.
	toolTagNames := func(ctx context.Context, ids []string) []string {
		if len(ids) == 0 {
			return nil
		}
		rows, err := tagsSvc.TagsByIDs(ctx, ids)
		if err != nil {
			return nil
		}
		names := make([]string, 0, len(rows))
		for _, t := range rows {
			names = append(names, t.Name)
		}
		return names
	}
	tool.SetUserResolver(func(r *http.Request) (tool.User, bool) {
		u := login.GetUser(r.Context())
		if u == nil {
			return tool.User{}, false
		}
		return tool.User{
			ID: u.ID, Name: u.Name, Email: u.Email, IsAdmin: u.IsAdmin(),
			Tags: toolTagNames(r.Context(), login.GetUserTagIDs(r.Context())),
		}, true
	})
	// One loader for both verified credentials (PAT, SSO JWT): unknown,
	// deleted and not-approved users are refused on every request.
	loadToolUser := func(ctx context.Context, uid string) (tool.User, bool) {
		return approvedToolUser(ctx, uid, authSvc.GetUserByID, func(ctx context.Context, uid string) []string {
			return toolTagNames(ctx, authSvc.GetUserFilterTagIDs(ctx, uid))
		})
	}
	tool.SetTokenResolverWithError(func(ctx context.Context, plain string) (tool.User, bool, error) {
		uid, err := tokensSvc.Authenticate(ctx, plain)
		if errors.Is(err, credentialpause.ErrPaused) {
			return tool.User{}, false, err
		}
		if err != nil {
			return tool.User{}, false, nil
		}
		u, ok := loadToolUser(ctx, uid)
		return u, ok, nil
	})
	// wick's own SSO JWT (X-Wick-User), sent by a custom MCP connector whose
	// server is a tool on this wick: recognised when it was minted for that
	// tool on this wick and its subject is an approved user (or wick itself).
	// The key is loaded once here so verifying never touches the DB.
	if err := customConnSvc.WarmSSOKey(); err != nil {
		log.Warn().Err(err).Msg("sso key not loaded; SSO JWTs are refused until one is minted")
	}
	tool.SetHeaderTokenResolver(customconn.SSOTokenResolver(customConnSvc.VerifySSOCaller, loadToolUser))
	agentstool.SetTagsService(tagsSvc)
	agentstool.SetSkillStore(agentskills.NewStore(db))
	customConnSvc.EnsureInstanceTags(context.Background())

	// Gate the MCP/agent data-table ops per session owner (owner:<slug> tag),
	// so the AI reads/writes only tables the human behind the session owns or
	// was granted — same rule as the /data-tables UI.
	if wfMgr != nil && wfMgr.DataTables != nil {
		dtconn.SetDataTableACL(dataTableACL{tags: tagsSvc, login: authSvc, dt: wfMgr.DataTables, cfg: configsSvc})
	}
	// Same idea for workflows the agent creates: record the session owner so
	// the workflow shows up for them, instead of being visible to admins only.
	wfconn.SetWorkflowOwnership(workflowOwnership{tags: tagsSvc})
	wfconn.SetWorkflowSharing(agentstool.WorkflowShares{})
	// Connect MCP custom connectors before the gate lifts: boot
	// registered them without probing, this pass pulls each server's
	// live catalog now that configs (incl. oauth instance tokens) are
	// loaded — so the app opens with every MCP connector already
	// connected instead of racing the first wick_list.
	bootGate.Register("mcp-connectors")
	go func() {
		defer bootGate.Done("mcp-connectors")
		bootGate.SetPhase("connecting-mcp")
		customConnSvc.ResyncMCPAtBoot(context.Background())
	}()
	managerHandler := manager.NewHandler(jobsSvc, configsSvc, connectorsSvc, tagsSvc, authSvc, allItems).
		WithWebhookRoutes(tr.WebhookRoutes())
	managerHandler.SetWebhookRoutesSource(pluginTools.WebhookRoutes)
	managerHandler.SetCustomConnectors(customConnSvc)
	managerHandler.SetAuditPlaces(auditPlaces{layout: agentsLayout})
	if pluginMgr != nil {
		managerHandler.SetPluginResolver(pluginMgr)
	}

	// Build the hidden-key set from the "agents" module's seed. Any config
	// field tagged with `wick:"hidden"` is managed from a dedicated UI page
	// (Channels, Providers) and must not appear on the generic Settings page.
	agentsHidden := make(map[string]bool)
	for _, m := range modules {
		if m.Meta.Key == "agents" {
			for _, row := range m.Configs {
				if row.Hidden {
					agentsHidden[row.Key] = true
				}
			}
			break
		}
	}
	// Registered on the Service, not on a handler: a widget CSP row can be
	// written from the manager SPA, the legacy form POST, and the
	// wickmanager MCP tool, and a rule only some of those doors enforce is
	// not a rule.
	//
	// The combined memory ceiling is checked against the machine's real
	// RAM, read now rather than assumed, together with the free-memory
	// floor: a ceiling the host cannot hold never binds.
	configsSvc.RegisterValidator("agents", func(key, value string) error {
		if err := agentconfig.ValidateConfigValue(key, value); err != nil {
			return err
		}
		if key != "agents_total_memory_mb" && key != "min_free_memory_mb" {
			return nil
		}
		total, _ := strconv.Atoi(configsSvc.GetOwned("agents", "agents_total_memory_mb"))
		minFree, _ := strconv.Atoi(configsSvc.GetOwned("agents", "min_free_memory_mb"))
		n, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil {
			return nil // not a number: the generic form validation reports it
		}
		if key == "agents_total_memory_mb" {
			total = n
		} else {
			minFree = n
		}
		ramBytes, ok := sysmem.Total()
		if !ok {
			return nil
		}
		return agentconfig.ValidateMemoryBudget(total, minFree, int(ramBytes/(1024*1024)))
	})

	managerHandler.RegisterConfigDecorator("agents", func(rows []pkgentity.Config) []pkgentity.Config {
		projectIDs, _ := agentproject.List(agentsLayout)
		// Build "label::path" options for the allowed_cmds scope column.
		var scopeOpts string
		if len(projectIDs) > 0 {
			var scopeParts []string
			for _, id := range projectIDs {
				p, lerr := agentproject.Load(agentsLayout, id)
				if lerr != nil {
					continue
				}
				label := p.Meta.Name
				if label == "" {
					label = id
				}
				if path, err := agentproject.ResolvePath(agentsLayout, id); err == nil && path != "" {
					scopeParts = append(scopeParts, label+"::"+path)
				}
			}
			if len(scopeParts) > 0 {
				scopeOpts = strings.Join(scopeParts, "|")
			}
		}
		// default_provider dropdown options = the live provider instances
		// ("type" or "type/name"), not a hardcoded list. Always overrides the
		// bare-flag seed options (which would otherwise render the literal
		// "true"). Empty when no instances load → just "— select —".
		providerOpts := provider.DropdownOptions()
		// Return only rows not managed by a dedicated UI page, with ColOptions injected.
		out := rows[:0]
		for _, r := range rows {
			if agentsHidden[r.Key] {
				continue
			}
			if r.Key == "allowed_cmds" && scopeOpts != "" {
				r.ColOptions = map[string]string{"scope": scopeOpts}
			}
			if r.Key == "default_provider" {
				// Always replace the seed options (bare-flag "true") with the
				// live instance list, even when empty, so "true" never leaks.
				r.Options = providerOpts
			}
			out = append(out, r)
		}
		return out
	})

	// jobrunnerHandler exposes /jobs/{key} — the operator surface with
	// a Run Now button and run history. Admin-only settings stay on
	// /manager/jobs/{key} via managerHandler above.
	jobrunnerHandler := jobrunner.NewHandler(jobsSvc, configsSvc)

	// Register jobs as items — same pattern as tools above. One module
	// registration = one row. Jobs have no self-hosted UI; the card in
	// home deep-links into the manager detail page (settings + runs).
	for _, jd := range jobs.All() {
		m := jd.Meta
		allItems = append(allItems, tool.Tool{
			Name:              m.Name,
			Description:       m.Description,
			Icon:              m.Icon,
			Path:              "/jobs/" + m.Key,
			Category:          "job",
			DefaultVisibility: entity.VisibilityPrivate,
			DefaultTags:       m.DefaultTags,
		})
	}

	// Register connectors as items. One module = one card path under
	// /manager/connectors/{key} where users see N rows for that
	// definition (one per credential set), each with a test panel and
	// enable/disable/duplicate actions. These entries stay in allItems
	// for the admin tag UI, access-control seeding, and wickmanager's
	// tool_list — but the home grid does NOT render them individually;
	// it shows a single "Connectors" launcher instead (see homeItems
	// below). The connector set is expected to grow large and every row
	// needs config before use, so per-connector home tiles only add noise.
	for _, cm := range connectors.All() {
		m := cm.Meta
		allItems = append(allItems, tool.Tool{
			Name:              m.Name,
			Description:       m.Description,
			Icon:              m.Icon,
			Path:              "/manager/connectors/" + m.Key,
			Category:          "connector",
			DefaultVisibility: entity.VisibilityPrivate,
			DefaultTags:       m.DefaultTags,
		})
	}

	// Every tool list (manager, admin, home grid) reads the registry per call:
	// tool plugins are loaded and unloaded while wick runs.
	liveItems := func() []tool.Tool {
		return append(liveToolItems(), allItems[bootToolItems:]...)
	}
	managerHandler.SetToolsSource(liveItems)

	// ── Self-updater (web System page) ──────────────────────────
	// Build the updater + its web coordinator from the release info set
	// by app.main. The updater persists staged-update state into the
	// per-app userconfig (same file the tray uses) via a load/save pair
	// scoped to the resolved app name, so a download here and an apply on
	// the next boot agree. When release info is empty, updater.New still
	// succeeds but Configured() is false — the System page degrades to a
	// "not configured" notice and the coordinator's Check is a no-op.
	updAppName := appname.Resolve()
	updCfg, _ := userconfig.Load(updAppName)
	saveUpdCfg := func() error { return userconfig.Save(updAppName, updCfg) }
	upd, err := updater.New(&updCfg, saveUpdCfg, updAppName, releaseAppVersion, releaseRepo, releasePAT)
	if err != nil {
		log.Warn().Err(err).Msg("web updater init failed — System page update controls disabled")
	}
	updCoord := updater.NewCoordinator(upd, releaseAppVersion)
	// Background-refreshed version cache for the user-menu dropdown. Seeded
	// with the boot versions now; a goroutine (started in Run) fills the
	// "latest"/update flags and re-checks periodically, so the dropdown
	// reads it with zero network cost. App update is only known when the
	// app's updater is configured; the wick framework (public repo) is
	// always checkable.
	verCache := updater.NewVersionCache(updCoord, releaseAppVersion, buildWickVersion)
	sysCfg := admin.SystemConfig{
		Coordinator:  updCoord,
		VersionCache: verCache,
		AppName:      updAppName,
		DataDir:      agentsLayout.BaseDir,
		AppVersion:   releaseAppVersion,
		WickVersion:  buildWickVersion,
		Commit:       buildCommit,
		BuildTime:    buildTime,
	}

	// ── Admin ────────────────────────────────────────────────────
	skillsStore := agentskills.NewStore(db)
	var wfLister admin.WorkflowLister
	if wfMgr != nil {
		wfLister = wfListerAdapter{svc: wfMgr.Service}
	}
	adminHandler := admin.NewHandler(db, allItems, configsSvc, ssoSvc, jobsSvc, connectorsSvc, tokensSvc, oauthSvc, authSvc, agentsMgr.Registry(), wfLister, skillsStore, sysCfg)
	adminHandler.SetToolsSource(liveItems)
	adminUsage = adminHandler
	agentstool.SetSkillUsageSource(adminHandler.AgentSkillUses)
	adminPeople = adminHandler
	adminSystem = adminHandler
	// The People & usage page reads the session store. Handed the SAME
	// resolved layout the agents tool uses — resolving that path twice is how
	// two parts of one binary end up reading two different directories.
	admin.SetAgentsLayout(agentsLayout)
	if wfMgr != nil && wfMgr.DataTables != nil {
		adminHandler.SetDataTables(wfMgr.DataTables) // /admin/data-tables grant page
	}
	// /admin/schedule — the identity each scheduled fire runs as.
	adminHandler.SetSchedules(scheduleStore, scheduleProjectNamer{layout: agentsLayout})
	// /admin/projects — re-stamping a project's owner needs the manager, not
	// the registry the page lists through.
	if agentsMgr != nil {
		adminHandler.SetProjectWriter(agentsMgr)
	}
	// /admin/projects?show=deleted — deleted projects and their Restore.
	adminHandler.SetProjectTrash(agentstool.ProjectTrash{})
	// /admin/team-agents — share Team agents by tag.
	adminHandler.SetTeamAgents(teamAgentLister{})
	// usage_connectors — each Team agent's connector access lists.
	adminHandler.SetAgentAccess(agentAccessLister{})
	// Fold connector runs that predate the daily usage rollup into it.
	// Idempotent (only runs older than the rollup's first row), so it is
	// safe on every boot; in the background so boot never waits on it.
	go func() {
		if n, err := connectorsSvc.BackfillUsageDaily(context.Background()); err != nil {
			log.Warn().Err(err).Msg("connectors: usage rollup backfill failed")
		} else if n > 0 {
			log.Info().Int("runs", n).Msg("connectors: usage rollup backfilled")
		}
	}()
	// /admin/workflows — same for a workflow's owner. Only the DB-backed
	// service can re-stamp one, so the picker appears when that is what is
	// running and stays a plain label otherwise.
	if wfMgr != nil {
		if ow, canSet := wfMgr.Service.(admin.WorkflowOwnerWriter); canSet {
			adminHandler.SetWorkflowOwnerWriter(ow)
		}
	}

	// ── Shared services ─────────────────────────────────────────
	bookmarkSvc := bookmark.NewService(db)
	bookmarkHandler := bookmark.NewHandler(bookmarkSvc)
	pushHandler := pwa.NewPushHandler(pushSvc, authSvc)

	// Seed default tags for items that have them.
	for _, t := range allItems {
		if len(t.DefaultTags) == 0 {
			continue
		}
		if err := tagsSvc.EnsureToolDefaultTags(context.Background(), t.Path, t.DefaultTags); err != nil {
			log.Error().Msgf("seed default tags for %s: %s", t.Path, err.Error())
		}
	}
	// Backfill System tags for existing admins. New admins get the
	// sync inline via admin.Repo.SetRole; this catches admins that
	// pre-date a newly-introduced System tag.
	if err := tagsSvc.SyncSystemTagsForAllAdmins(context.Background()); err != nil {
		log.Error().Msgf("backfill system tags for admins: %s", err.Error())
	}

	// ── Home ─────────────────────────────────────────────────────
	// Home shows connectors as one launcher tile under the AI group
	// instead of one tile per definition. Derive a home-only item list:
	// drop the per-connector entries, append a single "Connectors" card
	// that deep-links to the Agents-hosted connectors page (which embeds
	// /manager/connectors inside the Agents shell). Connectors are an
	// Agents-domain concern UX-wise, so the launcher tile is a shortcut
	// into Agents rather than the raw /manager surface.
	connectorsTile := tool.Tool{
		Name:              "Connectors",
		Description:       "Browse and manage LLM-callable connectors that wrap external APIs.",
		Icon:              "🔌",
		Path:              "/tools/agents/connectors",
		Category:          "connector",
		DefaultVisibility: entity.VisibilityPrivate,
		DefaultTags:       []tool.DefaultTag{tags.AI},
	}
	// Seed the AI group tag on the launcher path so it lands in the AI
	// card next to Agents (the generic loop above only walks allItems).
	if err := tagsSvc.EnsureToolDefaultTags(context.Background(), connectorsTile.Path, connectorsTile.DefaultTags); err != nil {
		log.Error().Msgf("seed connectors launcher tag: %s", err.Error())
	}
	homeItems := func() []tool.Tool {
		all := liveItems()
		out := make([]tool.Tool, 0, len(all)+1)
		for _, t := range all {
			if t.Category == "connector" {
				continue
			}
			out = append(out, t)
		}
		return append(out, connectorsTile)
	}
	homeHandler := home.NewHandler(homeItems(), authSvc, tagsSvc, bookmarkSvc).SetItemsSource(homeItems)

	// ── Router ───────────────────────────────────────────────────
	r := http.NewServeMux()

	// Global SPA dev-reload SSE endpoint. No-op when WICK_DEV_REPO_ROOT is
	// unset — all Loader.New() calls auto-register their dist/ dirs.
	spa.RegisterGlobalHandler(r)

	// Health check endpoint — used by load balancers and uptime monitoring.
	r.Handle("GET /health", http.HandlerFunc(healthHandler.Check))
	// /boot-status reports readiness for the boot gate page. The gate
	// middleware answers this with {"ready":false} while booting; once
	// bootReady flips, requests fall through to here and get true.
	r.HandleFunc("GET /boot-status", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		// Same shape the gate answers with, so a caller does not have to
		// know which side replied — and it carries the version/pid the
		// navbar compares to notice a handover happened under it.
		_ = json.NewEncoder(w).Encode(bootStatusPayload(true, ""))
	})

	// PWA manifest is dynamic — bakes the configured app name into the
	// installable identity so downstream "MyApp" doesn't install as
	// "wick". Registered before the static catch-all below.
	r.Handle("GET /public/manifest.json", http.HandlerFunc(pwa.ManifestHandler))

	// Service worker served from the root so its scope covers the whole
	// app — required for the PWA install prompt to appear. Default on;
	// WICK_SW_ENABLED=false (set in dev launch configs) 404s /sw.js
	// instead so the browser drops any previously-registered worker —
	// the SW's own caching otherwise pins a stale build across rebuilds.
	if cfg.App.SWEnabled {
		r.Handle("GET /sw.js", http.HandlerFunc(pwa.ServiceWorkerHandler))
	} else {
		r.Handle("GET /sw.js", http.HandlerFunc(pwa.DisabledServiceWorkerHandler))
	}

	// Static files (embedded in binary). Directory listings are blocked.
	//
	// In dev (WICK_DEV_REPO_ROOT) /public is served from disk instead: the
	// embed freezes app.css into the binary, so a Tailwind rebuild would
	// otherwise be invisible until the server is recompiled — the same trade
	// spa.Loader already makes for the SPA bundles.
	publicFS := fs.FS(web.PublicFiles)
	if root := os.Getenv("WICK_DEV_REPO_ROOT"); root != "" {
		webDir := filepath.Join(root, "web")
		if info, err := os.Stat(filepath.Join(webDir, "public")); err == nil && info.IsDir() {
			fmt.Fprintf(os.Stderr, "[static] live disk — /public → %s\n", webDir)
			publicFS = os.DirFS(webDir)
		}
	}
	r.Handle("GET /public/", ui.StaticHandler("", publicFS))

	// Home module static assets (JS etc.) — served at /modules/home/js/*
	r.Handle("GET /modules/home/", ui.StaticHandler("/modules/home/", home.StaticFS))

	// Admin module static assets (tag picker etc.)
	r.Handle("GET /modules/admin/", ui.StaticHandler("/modules/admin/", admin.StaticFS))

	// MCP access page static assets (copy buttons, create-form toggle)
	r.Handle("GET /modules/accesstoken/", ui.StaticHandler("/modules/accesstoken/", accesstoken.StaticFS))

	// Auth routes: /auth/login, /auth/callback, /auth/logout, /auth/pending
	authHandler.Register(r, authMidd)

	// Skins (store built before the connector bootstrap, see skinStore).
	skinWeb := &skinsweb.Handler{Store: skinStore, State: skinstate.NewStore(db)}
	skinWeb.Register(r)
	homeHandler.SetAppHome(skinWeb.ServeHome)

	// Admin routes: /admin, /admin/tools, /admin/configs, /admin/configs/sso, ...
	// Tell a user their account was approved, on every door they have. The
	// channel they registered from is usually where they are waiting, so a
	// web-only notice would be the one place they are not looking.
	adminHandler.SetOnUserApproved(func(ctx context.Context, userID string) {
		u, err := authSvc.GetUserByID(ctx, userID)
		if err != nil || u == nil {
			return
		}
		channelNotifier.NotifyUserApproved(ctx, u)
	})
	adminHandler.Register(r, authMidd)

	// Bookmark API (auth-gated inside)
	bookmarkHandler.Register(r, authMidd)

	// Queued LLM generate jobs (auth-gated inside, owner-scoped).
	aigenHandler.Register(r, authMidd)

	// Notification API (auth-gated inside)
	pushHandler.Register(r, authMidd)
	// Channel connections panel on the account page: which chat accounts this
	// user is reachable on, and a pause switch per connection.
	channelidentity.NewHandler(channelIdentities).Register(r, authMidd)

	// Personal access tokens + MCP install — /profile/tokens, /profile/mcp.
	tokensHandler.Register(r, authMidd)

	// MCP JSON-RPC endpoint. Bearer-authed (PAT or OAuth access
	// token). Mounted on the cookie-bypass mux because LLM clients
	// carry a bearer header, not a session cookie — RequireAuth would
	// 302 them into /auth/login which they can't follow.
	//
	// Full Streamable HTTP transport: POST (JSON-RPC), GET (server→client
	// SSE channel the client needs to finish its handshake), DELETE
	// (session teardown). One wrapped handler dispatches by method.
	wrappedMCP := mcpAuth.Wrap(mcpHandler)
	r.Handle("POST /mcp", wrappedMCP)
	r.Handle("GET /mcp", wrappedMCP)
	r.Handle("DELETE /mcp", wrappedMCP)

	// Channel webhooks — public, no session auth (each channel enforces
	// integrity inside its handler, e.g. Slack HMAC). Mounted from
	// whichever channels implement HTTPHandlerProvider.
	for path, h := range channelReg.HTTPHandlers() {
		r.Handle(path, h)
	}

	// Workflow webhook triggers.
	// /webhook/  — dispatches against the published workflow copy.
	// /webhook-test/ — dispatches against the draft copy so operators
	// can test changes without publishing. Both accept optional HMAC
	// via X-Wick-Sig; path format: /{wf_id}/{slug}.
	if wfMgr != nil && wfMgr.Router != nil {
		r.Handle("/webhook/", wftrigger.NewWebhookHandler(wfMgr.Router))
		r.Handle("/webhook-test/", wftrigger.NewDraftWebhookHandler(wfMgr.Router, wfMgr.Service))
	}

	// OAuth 2.1 surface — .well-known metadata + /oauth/{register,
	// authorize, token} (public) + /profile/connections (auth-gated
	// inside, per-user grant dashboard).
	oauthHandler.Register(r, authMidd)

	// Manager (admin settings) + jobrunner (operator surface) routes.
	// The two share manager.Service so run history and banners stay in
	// sync across /manager/jobs/{key} and /jobs/{key}.
	managerHandler.Register(r, authMidd)
	jobrunnerHandler.Register(r, authMidd)

	// Connector-plugin marketplace surface (admin-only): merged Installed +
	// Available list from the registry, plus install/enable/disable/remove.
	// Self-contained handler with its own DB + registry so the manager
	// Handler signature stays untouched. Wire the reloader so install / enable /
	// disable / remove reconcile immediately. Guard the typed-nil: passing a nil
	// *Reloader into the interface would make it non-nil (and panic on Reload).
	pluginsHandler = manager.NewPluginsHandler(db).SetReplaceRefresh(configsSvc.EnsureOwned)
	// Non-admins may install catalog tool plugins for themselves only while
	// this setting is on (off by default).
	pluginsHandler.SetAutoInstall(func() bool { return configsSvc.Get(configs.KeyPluginAutoInstall) == "true" })
	// Install / enable / disable reconcile connectors and tool plugins at once.
	pluginsHandler.SetReloader(pluginReloaders{conn: pluginReloader, tools: toolPlugins})
	// Admin → Plugins shows what this process serves, not just the stored flag.
	pluginsHandler.SetLoadState(func(kind, key string) (string, string) {
		switch kind {
		case wickplugin.KindTool:
			return toolPlugins.State(key)
		case wickplugin.KindJob:
			// Job plugins still load only at start (the worker schedules
			// them); say so instead of showing an unloaded job as Active.
			for _, m := range jobs.All() {
				if m.Meta.Key == key {
					return toolplugin.StateActive, ""
				}
			}
			return toolplugin.StateError, "job plugins load at start: restart wick to load it"
		}
		return "", ""
	})
	pluginsHandler.RegisterRoutes(r, authMidd)

	// Service plugins (plugins/services/<key>) are supervised with restart
	// backoff (and auto-off sleep when it applies) and served at /x/{key}/* with per-route auth
	// (public / admin-issued token / wick session). Admin API under
	// /manager/api/service-plugins; plugin callbacks under /x/-/api/.
	servicePlugins := serviceplugin.NewHost(serviceplugin.NewTokens(filepath.Join(connplugin.RootDir(), "service-tokens.json")), "")
	servicePlugins.RequireAdminStepUp = authMidd.RequireSensitivePasskey
	servicePlugins.RenderAdminPage = func(req *http.Request, svc *serviceplugin.Service, doc wickplugin.AdminPageView) ([]byte, error) {
		user := login.GetUser(req.Context())
		if user == nil || !user.IsAdmin() {
			return nil, errors.New("administrator required")
		}
		var out bytes.Buffer
		err := adminview.NativeServicePage(user, svc.Key, svc.Manifest.Meta.Name, doc).Render(req.Context(), &out)
		return out.Bytes(), err
	}

	servicePlugins.BaseURL = func() string { return strings.TrimRight(configsSvc.AppURL(), "/") }
	servicePlugins.SessionUser = func(req *http.Request) *serviceplugin.User {
		u := login.GetUser(req.Context())
		if u == nil {
			return nil
		}
		return &serviceplugin.User{ID: u.ID, Email: u.Email, Name: u.Name, Admin: u.IsAdmin()}
	}
	servicePlugins.Configs = configsSvc
	// Plugin Host API: one server, a gRPC door per plugin process (broker)
	// and a private loopback HTTP door for every kind. Rest dispatches into
	// the inner mux r, not the outer middleware chain.
	hostAPISvc := startHostAPI(context.Background(), hostAPIDeps{
		db: db, router: r, auth: authSvc, pats: tokensSvc, configs: configsSvc,
		connectors: connectorsSvc, custom: customConnSvc, layout: agentsLayout, service: servicePlugins,
		send: func(ctx context.Context, _, sessionID, text string) (bool, error) {
			if agentsPool == nil {
				return false, errors.New("agent pool is not running")
			}
			if err := team.RefuseRoomSession(agentsLayout, sessionID); err != nil {
				return false, err
			}
			if err := agentsPool.Send(ctx, sessionID, "", string(agentsession.OriginREST), "user", text); err != nil {
				return false, err
			}
			return true, nil
		},
	})
	hostAPISvc.RegisterAdmin(r, authMidd.RequireAdmin)
	if pluginMgr != nil {
		r.Handle("/c/{key}/", connectorHTTP(connectorsSvc, pluginStore, pluginMgr.Client, authMidd.RequireAuth, authSvc.GetUserFilterTagIDs, hostAPISvc.allowConnectorHTTP))
	}

	// Plugin processes spawned from here on carry the Host API; keep_warm
	// tools and the connector warm-up start only now (see TestHostAPIStartsBeforePluginSpawns).
	toolSink := newLiveToolSink(pluginTools)
	toolSink.ensureConfigs = configsSvc.EnsureOwned
	toolSink.ensureTags = tagsSvc.EnsureToolDefaultTags
	toolSink.migrate = pluginreplace.New(db).ApplyAll
	toolSink.rememberBootReplaced(toolsBeforeReplace, replacePairs)
	toolPlugins.Attach(toolSink)
	toolPlugins.Start()
	if pluginMgr != nil {
		go pluginMgr.WarmUp()
	}
	if n := servicePlugins.Load(connplugin.KindDir(wickplugin.KindService), jobPluginStore.Enabled, jobPluginStore.Record); n > 0 {
		log.Info().Int("plugins", n).Msg("service plugins: loaded")
	}
	servicePlugins.RegisterAdmin(r, authMidd.RequireAdmin)
	r.Handle("/x/", servicePlugins)
	serviceplugin.SetDefault(servicePlugins)
	servicePlugins.Start()
	// Uninstall stops what is running before the files go: the service
	// process, the tool runner, and drops a job / tool from its registry so
	// it is no longer scheduled or listed.
	pluginsHandler.SetUninstall(func(ctx context.Context, kind, key string) {
		switch kind {
		case wickplugin.KindService:
			servicePlugins.Remove(key)
		case wickplugin.KindTool:
			// Stops the runner and drops routes + registry entry via the sink.
			toolPlugins.Remove(key)
		case wickplugin.KindJob:
			jobs.Unregister(key)
		}
	}, func(key string) bool {
		for _, m := range connectors.All() {
			if m.Meta.Key == key {
				return true
			}
		}
		for _, m := range tools.All() {
			if m.Meta.Key == key {
				return true
			}
		}
		for _, m := range jobs.All() {
			if m.Meta.Key == key {
				return true
			}
		}
		return false
	})

	// Plugin sources (url / GitHub releases): Admin → Plugins → Sources,
	// Available, Add (upload / link / GitHub). Installs land in the kind
	// folder; connectors reconcile through the reloader, a service plugin is
	// reloaded from its new manifest and started, a tool is loaded live (an update
	// swaps to the new version), jobs pick it up on next start.
	pluginSources := &pluginsource.Manager{
		DB:      db,
		Client:  pluginsource.NewClient(configsSvc.DecryptSecret),
		Encrypt: configsSvc.EncryptSecret,
		OnInstalled: func(ctx context.Context, kind, key string) {
			switch kind {
			case wickplugin.KindConnector:
				if pluginReloader != nil {
					pluginReloader.Reload(ctx)
				}
			case wickplugin.KindService:
				servicePlugins.Install(connplugin.KindDir(wickplugin.KindService), key, jobPluginStore.Enabled, jobPluginStore.Record)
			case wickplugin.KindTool:
				toolPlugins.Reconcile()
			}
		},
	}
	// Code Mode limits come from the agents settings, read on every run so a
	// change applies to the next one.
	codemode.SetLimitsSource(func() codemode.Limits {
		return codemode.ParseLimits(func(key string) string { return configsSvc.GetOwned("agents", key) })
	})
	// Code Mode: a run that finds no runner installs codemode_goja from the
	// official catalog through the verified source path and loads it live
	// (OnInstalled above), once for all concurrent runs.
	mcphandlers.CodeModeInstall = (&codemode.Installer{Install: func(ctx context.Context) error {
		key := codemode.DefaultRunnerKey
		if !jobPluginStore.Enabled(key) {
			return fmt.Errorf("%s is turned off in Admin → Plugins", key)
		}
		if _, ok := servicePlugins.Get(key); !ok {
			if _, err := pluginSources.InstallFromIndex(ctx, connplugin.DefaultRegistry().URL(), key, wickplugin.KindService, "codemode-auto-install"); err != nil {
				return err
			}
		}
		if _, ok := servicePlugins.Get(key); !ok {
			return fmt.Errorf("%s was installed but did not load (see the plugin log)", key)
		}
		return nil
	}}).Ensure
	pluginSourcesHandler := &manager.PluginSourcesHandler{
		Sources: pluginSources,
		Health: manager.InstalledHealth(func(kind, key string) (bool, string) {
			if kind == wickplugin.KindTool {
				if !jobPluginStore.Enabled(key) {
					return true, "disabled"
				}
				switch state, reason := toolPlugins.State(key); state {
				case toolplugin.StateActive:
					return true, "loaded"
				case toolplugin.StateError:
					return false, reason
				default:
					return false, "not loaded"
				}
			}
			if kind != wickplugin.KindService {
				return true, "verified"
			}
			svc, ok := servicePlugins.Get(key)
			if !ok {
				return false, "not loaded (reload wick)"
			}
			st := svc.Sup.Status()
			// sleeping = stopped by auto-off; the next request wakes it.
			return st.State == serviceplugin.StateRunning || st.State == serviceplugin.StateSleeping, st.State
		}),
	}
	servicePlugins.Audit = func(actor, key, detail string) { pluginSources.Record(actor, "service_auto_off", key, detail) }
	pluginSourcesHandler.RegisterRoutes(r, authMidd)
	pluginsHandler.SetSources(pluginSourcesHandler)
	go pluginSources.Run(context.Background(), time.Minute)

	// Tool routes — per-tool visibility enforced via RequireToolAccess.
	// Public tools are reachable without login; Private tools require
	// approval and (when set) matching tags.
	toolMetas := make([]login.ToolMeta, 0, len(allItems))
	for _, t := range allItems {
		// Tool plugins carry their own access check (pluginTools); leaving
		// them out here makes a disabled plugin's path a plain 404.
		if toolPlugins.Owns(t.Key) && t.Path == "/tools/"+t.Key {
			continue
		}
		toolMetas = append(toolMetas, login.ToolMeta{Path: t.Path, DefaultVisibility: t.DefaultVisibility})
	}
	// Webhook groups declared via Router.WebhookGroup are exempt: a webhook
	// sender is a program with no session cookie, so RequireToolAccess would
	// 302 it to /auth/login, which it cannot follow. webhookBypass routes
	// those prefixes straight to toolsMux and leaves every other path on the
	// gated chain. Authentication for an exempt route is the module's job —
	// see tool.WebhookGroup's contract.
	gatedTools := authMidd.RequireToolAccess(toolMetas)(toolsMux)
	r.Handle("/tools/", pluginTools.wrap(webhookBypass(
		tr.WebhookPrefixes(),
		toolsMux,
		gatedTools,
	)))

	// Machine-facing REST APIs live at the wick root under /api — short,
	// stable, and one base URL for every integration. This catch-all serves
	// the ticket surface today: the shim rewrites onto the tool-internal
	// routes, so tool access and per-project checks apply unchanged.
	// TicketAPIAuthMW (bearer → user) wraps ONLY this mount: a Personal
	// Access Token works here and nowhere else — /tools/ stays cookie-only.
	// It must sit in front of RequireToolAccess, which turns away a request
	// with no user in context.
	//
	// Extending /api needs NO new plumbing here:
	//   - a new agents endpoint joins by adding its path to the token
	//     allowlist (agentstool isTicketAPIPath) — the shim forwards it;
	//   - a new module mounts its own r.Handle("/api/<thing>/", h) — the
	//     longer ServeMux pattern wins over this catch-all automatically.
	//
	// Two validators sit in front of it, each owning its own paths and its
	// own token prefix: PATs reach the ticket endpoints, and the CLI
	// channel's session-bound tokens reach /api/cli/… and nothing else.
	// Neither can widen the other, and a request the CLI middleware does
	// not recognise as its own passes straight through to the ticket one.
	r.Handle(agentstool.TicketRESTBase+"/",
		agentstool.TicketRESTShim(
			agentstool.CLIAPIAuthMW(agentstool.TicketAPIAuthMW(gatedTools))))

	// AI-router dashboards + OpenAI-compatible API proxies, mounted at the wick
	// root (not under the tool) so each embedded Next.js app's root-absolute
	// URLs rewrite to a single per-router prefix. Multiple routers run
	// concurrently, each at /airouter/<id>/. The /v1 API subtree is
	// UNAUTHENTICATED (spawned AI CLIs point their base URL here and must reach
	// the router without a wick session cookie — auth is the router's own API
	// key); the dashboard is admin-only. Both 404 when the master switch is off.
	// The longer /v1/ pattern wins over the dashboard mount in http.ServeMux's
	// longest-match routing.
	for _, id := range airouter.IDs() {
		base := "/airouter/" + id
		r.Handle(base+"/v1/", airouter.APIProxy(id))
		r.Handle(base+"/", authMidd.RequireAdmin(airouter.RootProxy(id)))
	}

	// Routers emit some root-absolute /_next/* asset URLs (fonts/CSS/chunks)
	// assembled at runtime that the body rewriter can't catch, so they land at
	// the wick root. Serve them from the active router's dashboard proxy (the
	// one whose dashboard HTML was last rendered). /_next/ is unique to Next.js
	// so this can't shadow a wick route. Admin-gated like the dashboards.
	r.Handle("/_next/", authMidd.RequireAdmin(airouter.NextAssetProxy()))

	// API — JSON endpoints
	r.Handle("GET /api/tools", http.HandlerFunc(homeHandler.APITools))
	// The account-menu details compare the immutable running build with GitHub.
	// The checker caches responses, so opening the normal menu never hits the network.
	sourceChecker := buildsource.NewChecker(buildsource.Current(buildWickVersion, releaseAppVersion, releaseRepo), buildTime)
	r.HandleFunc("GET /api/account-menu-status", func(w http.ResponseWriter, r *http.Request) {
		user := login.GetUser(r.Context())
		if user == nil {
			http.Error(w, "authentication required", http.StatusUnauthorized)
			return
		}
		snap := verCache.Snapshot()
		out := map[string]any{
			"pid": os.Getpid(), "app_version": snap.AppVersion, "wick_version": snap.WickVersion,
			"commit": buildCommit, "official": snap.IsOfficial,
			"update_available": (snap.AppUpdateKnown && snap.AppUpdate) || (snap.WickUpdateKnown && snap.WickUpdate),
			"handing_over":     upgrade.HandingOver(), "draining": upgrade.Draining(),
		}
		if user.IsAdmin() && adminSystem != nil {
			state := adminSystem.ServingPayload()
			for _, key := range []string{"swap", "auto_swap", "last_handover"} {
				if value, ok := state[key]; ok {
					out[key] = value
				}
			}
			_, previousDraining := state["draining"]
			out["previous_draining"] = previousDraining
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "private, no-store")
		_ = json.NewEncoder(w).Encode(out)
	})
	r.HandleFunc("GET /api/build-source", func(w http.ResponseWriter, r *http.Request) {
		if login.GetUser(r.Context()) == nil {
			http.Error(w, "authentication required", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "private, no-store")
		_ = json.NewEncoder(w).Encode(sourceChecker.Snapshot(r.Context()))
	})

	// Prometheus-compatible metrics scrape endpoint. Admin-only — bearer
	// token or session required so the endpoint is not public by default.
	r.Handle("GET /metrics", authMidd.RequireAdmin(metricsRec.Handler()))

	// Home
	r.Handle("/", authHandler.WithCloudflareLogin(http.HandlerFunc(homeHandler.RootRedirect)))
	r.Handle("/mini-tools", http.HandlerFunc(homeHandler.Launcher))

	runAsUsable := func(ctx context.Context, userID string) bool {
		if userID == "" {
			return false
		}
		// Bounded on purpose. This runs inside a runner tick that delivers a
		// batch of due schedules, so an unreachable database must cost one
		// fire rather than stalling every schedule behind it. Failing the
		// lookup refuses the fire, which is the safe direction: better a
		// visible failed row than a run under an identity nobody confirmed.
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		u, err := authSvc.GetUserByID(ctx, userID)
		return err == nil && u != nil && u.Approved
	}
	// Watch connector steps run as the schedule's run-as user, through the
	// wick_execute path (instance visibility, per-op gate, account
	// ownership, audit), narrowed by the agent scope of the session the
	// watch fires into — exactly what that session could call itself.
	scheduleConnExec := schedule.NewConnectorExecutor(
		func(ctx context.Context, userID string) (*entity.User, []string, error) {
			u, err := authSvc.GetUserByID(ctx, userID)
			if err != nil || u == nil {
				return nil, nil, err
			}
			return u, authSvc.GetUserFilterTagIDs(ctx, userID), nil
		},
		func(ctx context.Context, toolID string, params map[string]any, sessionID string, u *entity.User, tagIDs []string) (string, error) {
			ctx = mcp.WithAgentScope(ctx, sessionID)
			return mcphandlers.ExecuteAs(ctx, connectorsSvc, agentsLayout, toolID, params, sessionID, u, tagIDs, entity.ConnectorRunSourceSchedule)
		},
	)
	// Watch code steps: the same identity, every wick.call through ExecuteAs.
	scheduleCodeExec := schedule.NewCodeExecutor(
		func(ctx context.Context, userID string) (*entity.User, []string, error) {
			u, err := authSvc.GetUserByID(ctx, userID)
			if err != nil || u == nil {
				return nil, nil, err
			}
			return u, authSvc.GetUserFilterTagIDs(ctx, userID), nil
		},
		func(ctx context.Context, run schedule.CodeRun, sessionID string, u *entity.User, tagIDs []string) (*schedule.CodeOutcome, error) {
			ctx = mcp.WithAgentScope(ctx, sessionID)
			ctx = mcphandlers.WithCodeRunOrigin(ctx, entity.CodeModeViaWatch, run.ScriptPath)
			res, err := mcphandlers.RunCodeAs(ctx, connectorsSvc, agentsLayout, codemode.Request{Lang: run.Lang, Code: run.Code, Input: run.Input, Timeout: run.Timeout, Dir: run.Dir, NoDir: run.NoDir}, sessionID, u, tagIDs)
			if err != nil {
				return nil, err
			}
			return &schedule.CodeOutcome{OK: res.OK, Result: res.Result, Error: res.Error, Logs: res.Logs, Calls: len(res.Calls)}, nil
		},
	)
	// Boot-time tag snapshot ends here: later seeds read the DB.
	tagsSvc.EndBoot()
	return &Server{runAsUsable: runAsUsable, scheduleConnExec: scheduleConnExec, scheduleCodeExec: scheduleCodeExec, router: r, configsSvc: configsSvc, authMidd: authMidd, agentsPool: agentsPool, agentsLayout: agentsLayout, syncSessionMeta: syncSessionMeta, resyncSessions: agentsMgr.Registry().ResyncFromDisk, channelReg: channelReg, bgSets: bgSets, db: db, scheduleStore: scheduleStore, gateBin: resolvedGateBin, jobsSvc: jobsSvc, wfMgr: wfMgr, bootGate: bootGate, intakeReady: make(chan struct{}), pluginMgr: pluginMgr, toolPlugins: toolPlugins, servicePlugins: servicePlugins, hostAPI: hostAPISvc, pluginReloader: pluginReloader, verCache: verCache, resourceSampler: resourceSampler, mcpScopedTokens: mcpScopedTokens, teamHub: hub, customConn: customConnSvc}
}

type Server struct {
	router         *http.ServeMux
	hostAPI        *hostAPI
	configsSvc     *configs.Service
	authMidd       *login.Middleware
	agentsPool     *agentpool.Pool
	agentsLayout   agentconfig.Layout
	pluginMgr      *connplugin.Manager
	toolPlugins    *toolplugin.Pool
	servicePlugins *serviceplugin.Host
	pluginReloader *connplugin.Reloader
	// syncSessionMeta reloads one session into the in-memory registry
	// and broadcasts its meta over SSE. Built in NewServer (where the
	// registry + broadcaster are in scope) and reused by Run to wire
	// the agentctl refresh_session handler. nil before agents boot.
	syncSessionMeta func(sessionID string)
	// resyncSessions takes session meta the draining predecessor wrote
	// after this process loaded its registry (Registry.ResyncFromDisk).
	// Run calls it once the intake baton is held. nil before agents boot.
	resyncSessions func() int
	// customConn learns the listen port in Run, so SSO JWTs a custom MCP
	// connector mints for wick's loopback address are recognised.
	customConn *customconn.Service
	channelReg *agentchannels.Registry
	// bgSets re-reports the channels' background sets after boot.
	bgSets *backgroundSets
	db     *gorm.DB
	// resourceSampler records agent memory/CPU/IO into the history buffer
	// behind the Resources page. Built in NewServer but STARTED in Run,
	// which owns the context cancelled at shutdown — running it on
	// context.Background() would leak the goroutine past every stop.
	resourceSampler *memreport.Sampler
	// runAsUsable reports whether a user id may still be run as — it exists
	// and is approved. The schedule runner consults it at fire time so a
	// disabled account stops its jobs instead of silently handing them to the
	// internal principal.
	runAsUsable func(ctx context.Context, userID string) bool
	// scheduleConnExec runs watch schedules' connector steps.
	scheduleConnExec schedule.ConnectorExecutor
	// scheduleCodeExec runs watch schedules' code steps (Code Mode).
	scheduleCodeExec schedule.CodeExecutor
	// scheduleStore backs wick_schedule_message; Run starts the runner that
	// polls it and delivers due messages through agentsPool. nil-safe: the
	// runner is only started when both store and pool are present.
	scheduleStore *schedule.Store
	gateBin       string // resolved gate binary path; used for hook cleanup on shutdown
	jobsSvc       *manager.Service
	wfMgr         *wfsetup.Manager
	// verCache holds the background-refreshed version + update snapshot the
	// user-menu dropdown renders. Run starts its refresh goroutine; the
	// version middleware injects its snapshot into each request context.
	verCache *updater.VersionCache
	// bootGate tracks the async boot steps that must finish before the HTTP
	// surface opens. Until it lifts, bootGateHandler serves a lightweight
	// "Booting…" page (HTTP 503, auto refreshing) for every non-exempt
	// request, so users see progress instead of an empty sidebar or a
	// 502/503. /health stays exempt so load-balancer / k8s probes succeed
	// during the restore window. The gate lifts only once EVERY registered
	// step is Done — add a step by Register/Done, not by flipping a flag.
	bootGate *BootGate
	// intakeReady closes once this process holds the intake baton, i.e. once
	// it is the process allowed to accept NEW work (channel listeners, cron,
	// scheduled messages). During a graceful upgrade the successor parks here
	// until the draining parent is finished; channel listeners alone may start
	// earlier, when the parent offers them (channelsOnce). Read by the
	// single-node `all` entrypoint, which must hold its job scheduler back.
	intakeReady chan struct{}
	// channelsOnce starts the channel listeners once, from whichever comes
	// first: the predecessor's offer or the intake baton.
	channelsOnce sync.Once
	// teamHub builds the Team A2A hub on first use. Run builds it once the
	// intake baton is held, so tasks a restart left working are settled
	// without waiting for someone to touch a team feature.
	teamHub func() *teamlink.Hub
	// httpInflight counts requests still being handled, so a handover waits
	// for them like any other work instead of cutting them off when a
	// shutdown deadline expires. Streams exclude themselves — see
	// drain_http.go.
	httpInflight *httpInflight
	// mcpScopedTokens issues the per-spawn MCP credentials agents use. Held
	// on the server so a graceful upgrade can hand the live grants to its
	// successor — without that, every running agent's wick tools answer 401
	// the moment the successor owns the socket.
	mcpScopedTokens *mcp.ScopedTokens
}

// IntakeReady closes when this process may start accepting new work. Callers
// outside the server (the `all` command's cron scheduler) wait on it so a
// draining predecessor keeps ownership of every singleton until it exits.
func (s *Server) IntakeReady() <-chan struct{} { return s.intakeReady }

// JobsSvc returns the manager.Service the API server owns. Exposed so
// the single-node `lab all` entrypoint can hand it to worker.RunScheduler
// — both the HTTP handlers and the cron loop then share one Service,
// avoiding the double-fire race two independent Services would have.
func (s *Server) JobsSvc() *manager.Service { return s.jobsSvc }

// startChannels starts every configured channel and launches the
// registry's hot-reload watcher. Replaces the per-channel watchSlack /
// watchTelegram methods — Reload semantics now live inside each
// channel's ConfigSource.
func (s *Server) startChannels(ctx context.Context) {
	s.startChannelListeners(ctx)
	s.startIntakeWatchers(ctx)
}

// startChannelListeners starts the channel instances (Slack sockets,
// Telegram polling) and their config hot-reload, once per process. During a
// handover it runs before the intake baton is ours — as soon as the
// draining predecessor offers its channels (see upgrade.ReleaseChannels).
func (s *Server) startChannelListeners(ctx context.Context) {
	s.channelsOnce.Do(func() {
		s.channelReg.StartAll(ctx)
		go s.channelReg.WatchConfigs(ctx, 30*time.Second)
		if s.agentsLayout.BaseDir != "" {
			upgrade.MarkChannelsTaken(s.agentsLayout.BaseDir)
		}
	})
}

// resyncAfterPredecessor waits for the draining predecessor to exit, then
// reads back the session meta its last turns wrote to disk.
func (s *Server) resyncAfterPredecessor(ctx context.Context) {
	dir := s.agentsLayout.BaseDir
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		if _, draining := upgrade.ReadDrainState(dir); !draining {
			s.resyncSessions()
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// startIntakeWatchers starts what must run in one process only and so
// moves with the intake baton: background-set replay and the workflow
// watcher.
func (s *Server) startIntakeWatchers(ctx context.Context) {
	if s.bgSets != nil {
		go replayBackgroundSets(ctx, s.bgSets)
	}
	if s.wfMgr != nil {
		go wfsetup.WatchWorkflows(ctx, s.wfMgr.Layout.WorkflowsDir(), s.wfMgr.Service, s.wfMgr.Router, s.wfMgr.Cron, s.wfMgr.ScheduleAt)
	}
}

// appNameHandler injects the configurable app name into every request
// context so templ components can read it via ui.AppNameFromContext.
func (s *Server) appNameHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := ui.WithAppName(r.Context(), s.configsSvc.AppName())
		ctx = ui.WithAppDescription(ctx, s.configsSvc.AppDescription())
		if s.verCache != nil {
			snap := s.verCache.Snapshot()
			ctx = ui.WithVersionInfo(ctx, ui.VersionInfo{
				AppVersion:      snap.AppVersion,
				BuildCommit:     buildCommit,
				AppDev:          snap.AppDev,
				AppLatest:       snap.AppLatest,
				AppUpdate:       snap.AppUpdate,
				AppUpdateKnown:  snap.AppUpdateKnown,
				WickVersion:     snap.WickVersion,
				WickDev:         snap.WickDev,
				WickLatest:      snap.WickLatest,
				WickUpdate:      snap.WickUpdate,
				WickUpdateKnown: snap.WickUpdateKnown,
				IsOfficial:      snap.IsOfficial,
				WebURL:          snap.WebURL,
			})
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// buildSlackUserTokenMap scans Slack connector rows configured in user_token
// mode, calls auth.test once per token to resolve the Slack user ID, and
// returns a map[slackUserID]xoxpToken. Called once at startup so live
// requests never pay an auth.test round-trip.
func buildSlackUserTokenMap(ctx context.Context, svc *connectors.Service) map[string]string {
	out := map[string]string{}
	rows, err := svc.ListByKey(ctx, "slack")
	if err != nil {
		log.Warn().Err(err).Msg("buildSlackUserTokenMap: ListByKey failed")
		return out
	}
	type job struct{ connectorID, token string }
	var jobs []job
	for _, row := range rows {
		cfgs := svc.LoadConfigs(row)
		if strings.TrimSpace(cfgs["auth_mode"]) != "user_token" {
			continue
		}
		token := strings.TrimSpace(cfgs["user_token"])
		if token == "" {
			continue
		}
		jobs = append(jobs, job{row.ID, token})
	}
	// Every Slack channel instance builds this map at boot, so the same
	// tokens were checked once per bot, one auth.test at a time. Answers
	// are memoized briefly per token and the remaining calls run in
	// parallel; the result is identical.
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 8)
	for _, j := range jobs {
		wg.Add(1)
		go func(j job) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			userID, err := slackUserIDForToken(ctx, j.token)
			if err != nil {
				log.Warn().Err(err).Str("connector_id", j.connectorID).
					Msg("buildSlackUserTokenMap: auth.test failed for row")
				return
			}
			mu.Lock()
			out[userID] = j.token
			mu.Unlock()
			log.Debug().Str("user_id", userID).Str("connector_id", j.connectorID).
				Msg("slack: user token registered")
		}(j)
	}
	wg.Wait()
	return out
}

// slackTokenOwners memoizes auth.test answers per xoxp token. Successes
// only; a failed token is asked again next time.
var slackTokenOwners sync.Map // token -> slackTokenOwner

type slackTokenOwner struct {
	userID string
	at     time.Time
}

const slackTokenOwnerTTL = 4 * time.Minute

func slackUserIDForToken(ctx context.Context, token string) (string, error) {
	if v, ok := slackTokenOwners.Load(token); ok {
		o := v.(slackTokenOwner)
		if time.Since(o.at) < slackTokenOwnerTTL {
			return o.userID, nil
		}
	}
	userID, err := slackch.AuthTestWithToken(ctx, token)
	if err != nil {
		return "", err
	}
	slackTokenOwners.Store(token, slackTokenOwner{userID: userID, at: time.Now()})
	return userID, nil
}

// hostAllowlistHandler rejects requests whose Host header doesn't match
// the host of app_url or any entry in allowed_origins. The /health
// endpoint is exempt so external load balancers / uptime checks can
// probe via the raw listen addr (e.g. http://10.0.0.5:9425/health)
// without first knowing the public hostname. Empty app_url AND empty
// allowed_origins disables the check entirely (a fresh DB ships with
// the default localhost URL, so this is mainly a safety valve while
// the operator is bootstrapping).
func (s *Server) hostAllowlistHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			next.ServeHTTP(w, r)
			return
		}
		// The internal agent MCP connects to /mcp over loopback
		// (127.0.0.1:<port>); exempt that so shared-MCP works even when
		// app_url is a remote/tunnel domain. Scoped to /mcp + loopback Host
		// only — other paths/hosts still enforce the allowlist. Safe:
		// DNS-rebinding attacks send the attacker's own domain as Host,
		// never a loopback address, and /mcp stays Bearer-authed.
		if mcpLoopbackExempt(r.URL.Path, r.Host) {
			next.ServeHTTP(w, r)
			return
		}
		// The AI-router OpenAI-compatible API proxies are reached by AI CLIs
		// (codex/claude) over loopback (127.0.0.1:<port>/airouter/<id>/v1/...) —
		// exempt them from the host allowlist for the same reason as /mcp, so
		// spawns work even when app_url is a remote/tunnel domain. Scoped to the
		// /airouter/<id>/v1 subtree + loopback Host only.
		//
		// When the admin has explicitly exposed a router's API externally, the
		// exemption widens to any host on that subtree: a tunnel/public host
		// then reaches the proxy, which forwards the caller as non-local so the
		// router enforces its own API key. Off (default) keeps the exemption
		// loopback-only and the proxy itself rejects off-machine callers.
		if airouterAPIExempt(r.URL.Path, r.Host) {
			next.ServeHTTP(w, r)
			return
		}
		allowed := collectAllowedHosts(s.configsSvc.AppURL(), s.configsSvc.AllowedOrigins())
		if len(allowed) == 0 {
			next.ServeHTTP(w, r)
			return
		}
		// Compare host:port. Forwarded headers win when set so reverse
		// proxies that rewrite Host can still gate by the public name.
		got := r.Host
		if fh := r.Header.Get("X-Forwarded-Host"); fh != "" {
			got = fh
		}
		for _, exp := range allowed {
			if hostMatches(got, exp) {
				next.ServeHTTP(w, r)
				return
			}
		}
		log.Warn().Str("request_host", got).Strs("allowed_hosts", allowed).Msg("hostAllowlist: forbidden — host mismatch")
		http.Error(w, "Forbidden", http.StatusForbidden)
	})
}

// mcpLoopbackExempt reports whether the request is the internal agent MCP
// path reached over loopback — /mcp from 127.0.0.1 / ::1 / localhost. Such
// requests bypass the host allowlist so shared-MCP works regardless of
// app_url. Scoped to /mcp only.
func mcpLoopbackExempt(path, host string) bool {
	return path == "/mcp" && isLoopbackHost(host)
}

// withAirouterRedirect 302-redirects a root-absolute request that belongs to an
// embedded router's SPA (e.g. GET /home) to that router's mount
// (/airouter/<id>/home). A Next.js dashboard navigates client-side to
// root-absolute paths that escape the iframe's mount and hit the wick root;
// wick's service worker then relays them to the network, still at the root, so
// they 404. Redirecting at the server fixes it regardless of how the request
// arrives — the SW's fetch() follows the 302 back into the mount. Only fires
// for a router's declared routes (via Referer or the active dashboard), so
// normal wick routing is untouched. See airouter.RedirectTargetFor.
func withAirouterRedirect(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			if target := airouter.RedirectTargetFor(r.URL.Path, r.Referer()); target != "" {
				if r.URL.RawQuery != "" {
					target += "?" + r.URL.RawQuery
				}
				http.Redirect(w, r, target, http.StatusFound)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// airouterAPIExempt reports whether the request targets an AI-router API proxy
// subtree (/airouter/<id>/v1) that must bypass the host allowlist. Spawned AI
// CLIs point their base URL at 127.0.0.1:<port>/airouter/<id>/v1, so — like
// /mcp — loopback callers are always exempt. Off-machine callers are exempt
// only when the admin exposed that router's API externally, in which case the
// proxy forwards them as non-local so the router's own API key gates them.
func airouterAPIExempt(path, host string) bool {
	for _, id := range airouter.IDs() {
		prefix := "/airouter/" + id + "/v1"
		if path != prefix && !strings.HasPrefix(path, prefix+"/") {
			continue
		}
		if isLoopbackHost(host) {
			return true
		}
		return agentstool.AirouterExternalAllowed(id)
	}
	return false
}

// isLoopbackHost reports whether host (a Host header, with or without a
// port) refers to the loopback interface.
func isLoopbackHost(hostport string) bool {
	h := strings.TrimSpace(hostport)
	if host, _, err := net.SplitHostPort(h); err == nil {
		h = host
	}
	if strings.EqualFold(h, "localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// collectAllowedHosts extracts the host:port of app_url plus each entry
// in allowed_origins. Empty / unparseable URLs are skipped. Returns
// nil when nothing was extractable so the caller can detect "no
// allowlist configured" and pass through.
func collectAllowedHosts(appURL string, origins []string) []string {
	out := make([]string, 0, 1+len(origins))
	add := func(raw string) {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			return
		}
		// Accept either a full URL or a bare host:port; neturl.Parse
		// returns Host == "" for the latter, so fall back to the raw
		// string in that case.
		if u, err := neturl.Parse(raw); err == nil && u.Host != "" {
			out = append(out, u.Host)
			return
		}
		out = append(out, raw)
	}
	add(appURL)
	for _, o := range origins {
		add(o)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// hostMatches compares request host against expected host. Both are
// normalised (lowercased, default ports stripped) so
// "localhost:9425" matches "localhost:9425" and "example.com" matches
// "example.com:80" when scheme implied port 80.
func hostMatches(got, expected string) bool {
	return strings.EqualFold(strings.TrimSpace(got), strings.TrimSpace(expected))
}

// Run starts the HTTP server. Cancel ctx to trigger a graceful
// shutdown; returns nil on clean stop or the error from
// ListenAndServe / Shutdown otherwise. CLI callers wrap with
// signal.NotifyContext; in-process callers (system tray) cancel from
// the UI.
// parseMemoryLimit parses a GOMEMLIMIT-style size string ("1200MiB",
// "2GiB", "500MB", or raw bytes) into a byte count for debug.SetMemoryLimit.
func parseMemoryLimit(s string) (int64, error) {
	s = strings.TrimSpace(s)
	mult := int64(1)
	switch {
	case strings.HasSuffix(s, "GiB"):
		mult, s = 1<<30, strings.TrimSuffix(s, "GiB")
	case strings.HasSuffix(s, "MiB"):
		mult, s = 1<<20, strings.TrimSuffix(s, "MiB")
	case strings.HasSuffix(s, "KiB"):
		mult, s = 1<<10, strings.TrimSuffix(s, "KiB")
	case strings.HasSuffix(s, "GB"):
		mult, s = 1_000_000_000, strings.TrimSuffix(s, "GB")
	case strings.HasSuffix(s, "MB"):
		mult, s = 1_000_000, strings.TrimSuffix(s, "MB")
	case strings.HasSuffix(s, "KB"):
		mult, s = 1_000, strings.TrimSuffix(s, "KB")
	case strings.HasSuffix(s, "B"):
		s = strings.TrimSuffix(s, "B")
	}
	n, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil {
		return 0, err
	}
	return int64(n * float64(mult)), nil
}

func (s *Server) Run(ctx context.Context, port int) error {
	// Tray injects serverLogger (file sink) via processctl before calling Run.
	// Lab/CLI pass a plain context — inject global logger with component=server
	// so log.Ctx(r.Context()) in middleware is not a disabled logger.
	if zerolog.Ctx(ctx).GetLevel() == zerolog.Disabled {
		ctx = log.With().Str("component", "server").Logger().WithContext(ctx)
	}
	logger := zerolog.Ctx(ctx)
	if s.pluginReloader != nil {
		go s.pluginReloader.Start(ctx)
	}
	// Resource sampling lives exactly as long as the server: ctx is
	// cancelled on shutdown, so the goroutine exits with it.
	if s.resourceSampler != nil {
		go s.resourceSampler.Run(ctx)
	}

	// Bias the kernel AWAY from killing wick when the machine as a whole
	// runs out of memory.
	//
	// The per-agent side of this is applied at spawn (MemGuard.BiasChild),
	// but that only pushes agents UP the victim list. Without the matching
	// push down here, wick was still an ordinary candidate: once the
	// agents were gone and pressure remained, the OOM killer could pick
	// the daemon whose survival is the entire point of the feature.
	//
	// Applied only in enforce mode, and only when the operator asked for
	// it — measure must not change how the machine behaves. Advisory: a
	// failure is logged, never fatal, since the process is already running.
	if s.configsSvc != nil &&
		s.configsSvc.GetOwned("agents", "memory_guard_mode") == agentconfig.MemGuardEnforce &&
		s.configsSvc.GetOwned("agents", "protect_wick_from_oom") != "false" {
		if err := oomscore.AdjustSelf(oomscore.DaemonScore); err != nil {
			logger.Debug().Err(err).Msg("could not lower wick's own oom score")
		} else {
			logger.Info().Int("oom_score_adj", oomscore.DaemonScore).
				Msg("wick biased away from OOM selection")
		}
	}
	// Opt-in profiling on loopback only. Set WICK_PPROF=1 to expose
	// /debug/pprof on 127.0.0.1:6060 (heap, goroutine, profile) for
	// diagnosing memory/CPU. Never bound to the public listener.
	if os.Getenv("WICK_PPROF") != "" {
		go func() {
			logger.Info().Msg("pprof: serving on 127.0.0.1:6060")
			if err := http.ListenAndServe("127.0.0.1:6060", nil); err != nil {
				logger.Warn().Err(err).Msg("pprof: listener closed")
			}
		}()
	}
	// Soft memory limit (GOMEMLIMIT) so GC stays aggressive and returns
	// memory to the OS on constrained hosts — helps boot restore not pin
	// RSS at its high-water mark. Opt-in via WICK_MEMORY_LIMIT
	// ("1200MiB", "2GiB", or raw bytes); the standard GOMEMLIMIT env still
	// works independently. Off by default — no cap is imposed unless set.
	if v := strings.TrimSpace(os.Getenv("WICK_MEMORY_LIMIT")); v != "" {
		if n, err := parseMemoryLimit(v); err == nil && n > 0 {
			debug.SetMemoryLimit(n)
			logger.Info().Str("limit", v).Int64("bytes", n).Msg("memory: soft limit applied (WICK_MEMORY_LIMIT)")
		} else {
			logger.Warn().Str("value", v).Msg("memory: invalid WICK_MEMORY_LIMIT, ignored")
		}
	}
	// WICK_HOST pins the listen interface — empty (default) binds all
	// interfaces so Docker and remote-VPS deploys keep working as-is.
	// Set WICK_HOST=127.0.0.1 (or use --localhost on `server` / `start`)
	// to make wick unreachable from the LAN — required on Termux phones
	// where unrooted Android has no firewall to keep port :9425 private.
	host := os.Getenv("WICK_HOST")
	addr := fmt.Sprintf("%s:%d", host, port)

	// Expose the server port to agent subprocesses via WICK_PORT so they
	// can reach wick's local proxy endpoints (e.g. /integrations/slack/send)
	// without needing any credentials injected into their environment.
	os.Setenv("WICK_PORT", fmt.Sprintf("%d", port)) //nolint:errcheck
	if s.customConn != nil {
		s.customConn.SetListenPort(port)
	}

	// Start agent control socket — lets stdio MCP processes send
	// switch_provider / kill commands to this daemon's pool.
	if s.agentsPool != nil {
		agentctlSrv := agentctl.NewServer(s.agentsPool, s.agentsLayout)
		if s.syncSessionMeta != nil {
			agentctlSrv.WithRefresh(s.syncSessionMeta)
		}
		go func() {
			if err := agentctlSrv.Listen(ctx); err != nil {
				log.Warn().Err(err).Msg("agentctl: socket closed")
			}
		}()
	}

	// Graceful upgrade. When enabled, the listener below is inherited from a
	// predecessor instead of freshly bound, and SIGHUP starts a successor that
	// takes over the socket while this process finishes what it is doing.
	// Disabled or unsupported (Windows, tray-managed) degrades to a normal
	// listener and the classic stop/start.
	upg, upgWhy := upgrade.New(s.agentsLayout.BaseDir)
	// Mirror the answer where the admin UI can read it without holding the
	// Upgrader: the Force control only makes sense when a handover is what
	// would happen.
	upgrade.MarkArmed(upg.Enabled())
	upgrade.LoadBootStats(s.agentsLayout.BaseDir)
	if s.mcpScopedTokens != nil {
		baseDir := s.agentsLayout.BaseDir
		// Hand the live MCP credentials to the successor just before it is
		// forked. An agent still running in THIS process keeps calling wick
		// tools over the socket the successor now owns, and a token the
		// successor never issued is a 401 — tools silently broken mid-turn,
		// which is worse than the interruption the handover avoids.
		upgrade.BeforeSpawn = func() {
			n, err := s.mcpScopedTokens.SaveHandoff(baseDir)
			if err != nil {
				logger.Warn().Err(err).Msg("upgrade: could not hand MCP tokens to the successor")
			} else {
				logger.Info().Int("grants", n).Msg("upgrade: MCP tokens handed to the successor")
			}
		}
		// The other side of that: adopt what a predecessor left, then delete
		// it. Unconditional — a file only exists when one was written.
		if n := s.mcpScopedTokens.LoadHandoff(baseDir); n > 0 {
			logger.Info().Int("grants", n).Msg("upgrade: adopted MCP tokens from the predecessor")
		}
	}
	// A force left over from a handover that never started must not ambush
	// the next one.
	upgrade.ClearForce()
	defer upg.Stop()
	if upg.Enabled() {
		logger.Info().Bool("inherited", upg.IsChild()).
			Dur("drain_timeout", upgrade.DrainTimeout()).
			Msg("graceful upgrade armed (SIGHUP hands over to a new binary)")
	} else {
		logger.Info().Str("reason", upgWhy).Msg("graceful upgrade off")
	}
	upg.WatchSignal(ctx)
	if upg.Enabled() {
		// Self-update should use the same handover as `reload`: swap the
		// binary, fork a successor, drain. Otherwise the one path that most
		// wants to be seamless — clicking Update in the UI — is the one that
		// still closes the port.
		updater.GracefulRestart = upg.Upgrade
		// Same handover, reachable from the admin UI: a binary installed by a
		// deploy script is applied by a click instead of by finding a shell
		// to send SIGHUP from.
		upgrade.SetTrigger(upg.Upgrade)
		// And without a click at all: a binary sitting at the exec path is
		// picked up once this process is idle. See watchBinarySwap.
		go s.watchBinarySwap(ctx, releaseAppVersion, buildTime, logger)
	}

	// Intake — channel listeners, config watcher, workflow watcher and the
	// scheduled-message runner — starts only once this process holds the
	// intake baton.
	//
	// Deferred rather than started inline because during an upgrade the
	// PREDECESSOR still holds it: it keeps consuming Slack events and running
	// its turns until it is completely drained. Starting a second socket-mode
	// connection here would split inbound events between two binaries at
	// random and double-fire every cron; parking instead means intake moves
	// exactly once, at the moment the old process exits.
	batonCh := make(chan *upgrade.IntakeBaton, 1)
	intakeHeld := make(chan struct{})
	if upg.Enabled() && upg.IsChild() && s.agentsLayout.BaseDir != "" {
		// Channels need not wait for the baton: the draining predecessor
		// offers them as soon as it starts draining, so new messages reach
		// this build at once instead of the one being replaced.
		go func() {
			t := time.NewTicker(time.Second)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-intakeHeld:
					return
				case <-t.C:
				}
				if upgrade.PredecessorReleasedChannels(s.agentsLayout.BaseDir) {
					logger.Info().Msg("intake: previous process released its channels — starting them here")
					s.startChannelListeners(ctx)
					return
				}
			}
		}()
	}
	go func() {
		if upg.Enabled() && upg.IsChild() {
			logger.Info().Msg("intake: waiting for the previous process to finish draining")
		}
		baton, err := upg.AcquireIntake(ctx)
		if err != nil {
			if ctx.Err() == nil {
				logger.Error().Err(err).Msg("intake: could not acquire the baton — channels and cron are NOT running")
			}
			return
		}
		batonCh <- baton
		close(intakeHeld)
		logger.Info().Msg("intake: baton acquired — starting channels, cron and scheduled messages")
		if s.resyncSessions != nil && upg.IsChild() {
			// The predecessor hands the baton over when its drain BEGINS, so
			// it may still be finishing turns: read what reached disk now,
			// and once more when it has exited.
			go s.resyncSessions()
			go s.resyncAfterPredecessor(ctx)
		}
		s.startChannels(ctx)
		if s.teamHub != nil {
			// Off the intake path: reading the task store back is disk I/O.
			go s.teamHub()
		}
		if s.wfMgr != nil {
			s.wfMgr.StartCron(ctx)
			s.wfMgr.StartRunSweep(ctx)
		}
		if s.scheduleStore != nil && s.agentsPool != nil {
			// Boot recovery is implicit — the first tick picks up anything
			// that came due while wick was down.
			go schedule.NewRunner(s.scheduleStore, agentstool.RoomGuardScheduleSender(s.agentsPool, s.agentsLayout), s.agentsLayout).
				WithRunAsCheck(s.runAsUsable).
				WithConnectorExecutor(s.scheduleConnExec).
				WithCodeExecutor(s.scheduleCodeExec).
				WithTodoNotify(agentstool.PublishTodoChanged).
				Run(ctx)
		}
		close(s.intakeReady)
	}()

	// Refresh the user-menu version cache: once on boot, then every 6h.
	// Lives off the request path so opening the dropdown costs no network.
	if s.verCache != nil {
		go s.verCache.Run(ctx, 6*time.Hour)
	}
	// Same idea for wick-managed provider binaries (omp, opencode): the
	// newest-release + release-list snapshot refreshes in the background
	// (jittered boot, then hourly), so the Providers page reads it with no
	// GitHub call. Warm from latest-cache.json across reloads.
	go managedbin.Default.RunLatest(ctx)

	// Admin-defined startup script (e.g. ngrok / cloudflared tunnel).
	// Lifetime is tied to the server ctx — tray stop or process exit
	// kills the subprocess via signal. Edits to the script row only
	// take effect on next server boot. Runs detached from the request
	// hot path so a slow tunnel command never blocks HTTP serve.
	if s.configsSvc.Get(configs.KeyStartupScriptEnabled) == "true" {
		script := s.configsSvc.Get(configs.KeyStartupScript)
		go func() {
			if err := startupscript.Run(ctx, appname.Resolve(), script); err != nil {
				logger.Warn().Err(err).Msg("startup script")
			}
		}()
	}

	// The swap checklist lives in the user config; read on every check so a
	// change saved in the successor reaches a process that is draining.
	upgrade.SetSwapWaitForSource(func() []string {
		cfg, err := userconfig.Load(appname.Resolve())
		if err != nil || cfg.SwapWaitFor == nil {
			return nil
		}
		return *cfg.SwapWaitFor
	})

	s.httpInflight = newHTTPInflight()
	// A request being handled is work: declare it so the drain waits for it.
	upgrade.RegisterDetailed("http requests", s.httpInflight.Count, s.httpInflight.Names)

	h := chainMiddleware(
		// EmbedContext sits inside Session so every page render — tool,
		// job, error page — can ask whether it is being drawn inside an
		// <iframe> and drop the chrome accordingly. Context only: it
		// changes no routing and blocks nothing.
		s.authMidd.Session(ui.EmbedContext(withAirouterRedirect(s.router))),
		recoverHandler,
		loggerHandler(func(w http.ResponseWriter, r *http.Request) bool { return false }),
		s.appNameHandler,
		s.hostAllowlistHandler,
		realIPHandler,
		requestIDHandler,
		// Counts in-flight requests for the drain. Inside the boot gate, so
		// the gate's own 503 pages never register as work.
		s.httpInflight.middleware,
		// Outermost: short-circuit to the "Booting…" page until the async
		// boot restore + registry reload finish. Sits above auth/host checks
		// so the gate shows even before a session exists, but inside
		// requestID/realIP so the gate's own requests are still logged.
		s.bootGateHandler,
	)

	httpSrv := http.Server{
		Addr:              addr,
		Handler:           h,
		ReadHeaderTimeout: 30 * time.Second,
		// Close idle keep-alive connections OURSELVES, well before anything
		// else on the path does it silently.
		//
		// With IdleTimeout unset, Go falls back to ReadTimeout — also unset
		// here (deliberately: SSE streams must never be cut server-side), so
		// an idle connection was kept forever. Nothing on the Go side ever
		// closed it; instead the OS, a NAT, or an intermediary eventually
		// dropped it WITHOUT a FIN that reached the browser. Chrome kept that
		// socket in its keep-alive pool, believed it live, and wrote the next
		// request into a dead one: the request stalls at the TCP layer with no
		// error and no response — fetch neither resolves nor rejects, and the
		// entry sits at "pending" indefinitely. That is the "server has been
		// up a while, then suddenly everything hangs" report, and it needs no
		// unusual load to trigger — just an idle tab.
		//
		// A server-initiated close is the fix because it is orderly: Go sends
		// the FIN, Chrome retires the socket, and the next request opens a
		// fresh one. 60s is comfortably under the ~2min idle window where
		// intermediaries start reaping, and comfortably above normal
		// think-time between requests on a live page.
		//
		// SSE is unaffected: IdleTimeout only applies between requests, and a
		// stream always has one in flight. sw.js documents the client-side
		// mitigation for the same failure (an 8s AbortController) — that stays
		// as defence in depth for network-level stalls this cannot cover.
		IdleTimeout: 60 * time.Second,
		// BaseContext propagates the caller's logger (tray injects
		// serverLogger here) into every request context. Without this,
		// r.Context() defaults to context.Background() and middleware's
		// log.Ctx() lookups fall back to the global logger — so HTTP
		// access logs land in app.log instead of server.log.
		BaseContext: func(_ net.Listener) context.Context { return ctx },
	}

	shutdownErr := make(chan error, 1)
	// drained marks a completed graceful handoff. The hard-stop goroutine
	// below also fires on the way out (the process cancels ctx as it exits),
	// and re-running teardown that has already happened is how a clean
	// upgrade turned into a panic at the last moment.
	var drained atomic.Bool
	go func() {
		<-ctx.Done()
		if drained.Load() {
			shutdownErr <- nil
			return
		}
		logger.Info().Msg("server is shutting down...")
		// Name what is about to be killed. This is a hard stop (SIGTERM /
		// tray stop), not a drain: run `reload` instead when the work should
		// be allowed to finish.
		if busy := upgrade.Busy(); len(busy) > 0 {
			logger.Warn().Strs("outstanding", busy).
				Msg("hard stop: background work is still running and will be interrupted")
		}
		if s.agentsPool != nil {
			s.agentsPool.Stop()
		}
		agentstool.StopFailoverRecovery()
		agentstool.StopUsageRecorder()
		// After the pool: its turns are gone, so the shared opencode
		// servers have no one left to serve and must not outlive wick.
		opencodeprovider.ShutdownServers()
		ompprovider.ShutdownServers()
		// Web terminals are shells on this host: never leave one behind.
		_ = terminal.Default.Shutdown(context.Background())
		if s.pluginReloader != nil {
			s.pluginReloader.Stop()
		}
		if s.toolPlugins != nil {
			s.toolPlugins.KillAll()
		}
		// Service plugins are always-on children: SIGTERM, then SIGKILL.
		if s.servicePlugins != nil {
			s.servicePlugins.Shutdown()
		}
		jobplugin.KillAll()
		s.hostAPI.Close()
		if s.pluginMgr != nil {
			s.pluginMgr.KillAll()
		}
		sctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		httpSrv.SetKeepAlivesEnabled(false)
		shutdownErr <- httpSrv.Shutdown(sctx)
	}()

	appURL := strings.TrimRight(s.configsSvc.AppURL(), "/")
	if appURL == "" {
		appURL = fmt.Sprintf("http://localhost:%d", port)
	}
	fmt.Printf("\n  ✓ %s is running\n", s.configsSvc.AppName())
	fmt.Printf("  → Listening on: %s\n", addr)
	fmt.Printf("  → App URL:      %s\n", appURL)
	if !s.configsSvc.AdminPasswordChanged() {
		// Tray pipes stdout to app.log, so printing plaintext password
		// here would leak it to disk. Headless / CLI gets the full
		// banner (operator might be reading from a journal, no GUI).
		if os.Getenv("WICK_TRAY") != "1" {
			appName := appname.Resolve()
			if info, ok := initcreds.Read(appName); ok {
				fmt.Printf("  → Email:            %s\n", info.Email)
				fmt.Printf("  → Default password: %s\n", info.Password)
			}
		}
		fmt.Printf("\n  ⚠ WARNING: Change the default password at %s/profile/setup\n\n", appURL)
	} else {
		fmt.Println()
	}
	logger.Info().Msgf("server serving on port %d", port)
	// The listener, not ListenAndServe: during an upgrade this socket is
	// inherited from the predecessor, so the port is never closed and no
	// client ever sees a refused connection.
	ln, lnErr := upg.Listen("tcp", addr)
	if lnErr != nil {
		return fmt.Errorf("listen on %s: %w", addr, lnErr)
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- httpSrv.Serve(ln) }()
	// Tell the service manager we hold the socket now (and, under systemd,
	// that it should follow THIS pid). Deliberately before the boot gate:
	// Type=notify has a start timeout that a slow registry restore would blow.
	upg.NotifyServing()
	// Record HOW this process came to be serving. A UI can then say "handover
	// complete, now on 0.1.126" instead of leaving the operator to work it
	// out from a version number that changed while they were not looking.
	upgrade.MarkServing(upg.IsChild())

	// Report readiness only once boot restore has finished. Announcing
	// earlier would hand traffic to a process that still answers the
	// "Booting…" gate, and would tell a draining predecessor to let go while
	// this one cannot yet do the work.
	go func() {
		// No deadline: readiness is a condition, not a duration. Reporting
		// ready on a timer would do the one thing the whole handover exists
		// to prevent — move traffic onto a process that cannot serve it. A
		// successor that never finishes booting is bounded from the OTHER
		// side, where the failure is safe: the predecessor gives up on it,
		// keeps serving, and the binary is rolled back.
		s.waitBootGate(ctx)
		if ctx.Err() != nil {
			return
		}
		// Measure before announcing: this is the duration a watching operator
		// is about to be told to expect next time.
		upgrade.RecordBootComplete(s.agentsLayout.BaseDir)
		child := upg.IsChild()
		if err := upg.Ready(); err != nil {
			return
		}
		if child {
			if dp, err := daemon.ResolvePaths(appname.Resolve()); err == nil {
				if err := daemon.RegisterServing(dp, daemon.DetectSource()); err != nil {
					logger.Warn().Err(err).Msg("daemon: could not register serving PID")
				}
			}
		}
		upgrade.RecordSuccessorReady(child)
	}()

	select {
	case err := <-serveErr:
		// Normal path (including ctx-cancelled shutdown, which closes Serve).
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("listen on %s: %w", addr, err)
		}
	case <-upg.Exit():
		s.drainForUpgrade(logger, &httpSrv, batonCh)
		drained.Store(true)
		return nil
	}
	if e := <-shutdownErr; e != nil {
		return fmt.Errorf("shutdown: %w", e)
	}
	logger.Info().Msg("server stopped")
	return nil
}

// waitBootGate blocks until the boot gate lifts or ctx is done. Polled rather
// than signalled: BootGate is written by many independent boot steps and
// exposes Ready() as the single source of truth.
//
// It cannot time out on purpose — see the caller. A slow boot is reported
// every 30s so the wait is legible instead of looking like a hang.
func (s *Server) waitBootGate(ctx context.Context) {
	if s.bootGate == nil {
		return
	}
	started := time.Now()
	report := time.NewTicker(30 * time.Second)
	defer report.Stop()
	for {
		if s.bootGate.Ready() {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-report.C:
			log.Info().Dur("waited", time.Since(started).Round(time.Second)).
				Str("phase", s.bootPhaseLabel()).
				Msg("boot gate still closed — not reporting ready yet")
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// turnSessions lists the sessions with an agent turn in flight — spawning or
// working, not an idle process kept warm between turns.
func turnSessions(p *agentpool.Pool) []string {
	if p == nil {
		return nil
	}
	var out []string
	for _, a := range p.ActiveSnapshot() {
		if a.Lifecycle == "spawning" || a.Lifecycle == "working" {
			out = append(out, a.SessionID)
		}
	}
	return out
}

// channelsHandoverWait bounds how long a draining process waits for the
// successor to take its channels, and channelsOverlap how long both listen
// before this one stops. Vars for tests.
var (
	channelsHandoverWait = 2 * time.Minute
	channelsOverlap      = 5 * time.Second
)

// handOverChannels stops this draining process's channel listeners once the
// successor has started its own (upgrade.ChannelsTakenByOther). Until then
// both listen; briefly sharing a socket loses nothing, a gap would. A
// successor that never takes them — an older binary, after a rollback — gets
// them the old way: this process keeps listening until it exits. Sending is
// untouched either way, so a reply still being written goes out.
func (s *Server) handOverChannels(logger *zerolog.Logger, dir string) {
	deadline := time.Now().Add(channelsHandoverWait)
	for !upgrade.ChannelsTakenByOther(dir) {
		if time.Now().After(deadline) {
			logger.Warn().Msg("upgrade: successor did not take the channels — keeping them until this process exits")
			return
		}
		time.Sleep(time.Second)
	}
	time.Sleep(channelsOverlap)
	if s.channelReg != nil {
		s.channelReg.StopAll()
	}
	logger.Info().Msg("upgrade: channels handed to the successor — this process takes no new messages")
}

// drainForUpgrade runs in the OLD process once a successor has taken over the
// listener. It is the whole point of the feature: instead of killing agents
// mid-turn, this process stops answering HTTP and then simply waits for its
// own work to finish.
//
// Order matters:
//
//  1. HTTP down first — the successor already holds the same socket, so every
//     new request (including MCP calls from our own agents) is served there.
//  2. Wait for the pool. Nothing is signalled; a ten-minute debug run keeps
//     running and still posts its reply to Slack. Its channel LISTENERS move
//     to the successor right away (handOverChannels), so new messages are
//     answered by the new build; sending stays here until the turn ends.
//  3. Release the intake baton LAST. The successor is parked on it and starts
//     cron, workflows and scheduled messages the moment it is free, so those
//     move exactly once — never split across two binaries, never absent.
func (s *Server) drainForUpgrade(logger *zerolog.Logger, httpSrv *http.Server, batonCh chan *upgrade.IntakeBaton) {
	logger.Info().Msg("upgrade: successor is serving — draining this process (nothing is killed)")
	// Stop watching the binary. The successor holds the socket and runs its
	// own watcher; a draining parent that noticed a newer build would be
	// trying to start a third generation while it is itself the second.
	upgrade.MarkDraining()
	// Deliberately silent towards the service manager from here on. This
	// process is no longer the unit's main process — the successor claimed
	// that with MAINPID — and a STOPPING=1 from here reads as "the SERVICE is
	// going down": systemd starts deactivating the unit and SIGTERMs the new
	// process we just handed everything to. Even a STATUS= line would
	// overwrite the successor's. Our exit is a normal non-main process exit.

	httpSrv.SetKeepAlivesEnabled(false)
	// Shutdown stops this process accepting NEW connections (the successor
	// holds the same socket and answers them) and then waits for the
	// handlers still running. No deadline: a request being handled is work,
	// and cutting it off at 30 seconds is the behaviour this drain exists to
	// remove. It returns once every handler has — streams included, which is
	// why they are dropped explicitly further down rather than waited for.
	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		if err := httpSrv.Shutdown(context.Background()); err != nil {
			logger.Warn().Err(err).Msg("upgrade: http shutdown")
		}
	}()

	// ONE wait, on a condition, for everything this process is doing: agent
	// turns, workflow runs mid-node, cron jobs mid-write, connector and
	// plugin calls, delegations, scheduled deliveries. Whatever is running is
	// waited for until it is done, however long that takes, and the moment
	// the last of it settles this process exits.
	//
	// No default deadline, because a deadline here does not stop work — it
	// kills it, and the subsystems most likely to be mid-flight are exactly
	// the ones that cannot be resumed. An operator who cannot wait forces the
	// swap; WICK_DRAIN_TIMEOUT is an optional hard cap for an unattended
	// deploy, and is unset by default.
	if v := strings.TrimSpace(os.Getenv("WICK_DRAIN_AGENT_GRACE")); v != "" {
		// Silently ignoring it would be worse than either behaviour: the
		// operator set it to bound a handover and would never learn that the
		// bound is gone.
		logger.Warn().Str("value", v).
			Msg("upgrade: WICK_DRAIN_AGENT_GRACE is obsolete and ignored — the drain waits for the work now; use WICK_DRAIN_TIMEOUT for a hard cap")
	}
	// Say what this process is still finishing, where a process that is NOT
	// this one can read it. Once the socket is handed over this one answers
	// nothing, so its remaining work is invisible — and the successor, which
	// cannot start a third generation while this lives, could only tell the
	// operator "previous process still finishing". True, and useless: it
	// names who is blocking without ever saying why.
	drainDir := s.agentsLayout.BaseDir
	drainStarted := time.Now()
	// Offer the channels to the successor before the first record goes
	// out, so that record already carries the offer.
	if drainDir != "" {
		upgrade.ReleaseChannels()
		go s.handOverChannels(logger, drainDir)
	}
	// Hand cron, workflow triggers and scheduled messages over now, not when
	// the drain ends. This process fires none of them any more (the schedule
	// runner skips while draining, and it refuses the agent turns they start),
	// so keeping the baton until it exits leaves NOTHING running them: one
	// stuck delegation would stop every schedule and monitor for as long as
	// the drain lasts. Runs already in flight here keep going and the drain
	// still waits for them.
	go s.releaseIntakeEarly(logger, batonCh)
	stopPublish := make(chan struct{})
	go func() {
		t := time.NewTicker(3 * time.Second)
		defer t.Stop()
		// The session list lets the successor's delegation sweep tell this
		// process's sub-agents from dead ones: it shares their rows but
		// cannot see this pool.
		upgrade.PublishDrainState(drainDir, os.Getpid(), drainStarted, upgrade.Busy(), turnSessions(s.agentsPool)...)
		for {
			select {
			case <-stopPublish:
				upgrade.ClearDrainState(drainDir)
				upgrade.ClearDrainForce(drainDir)
				return
			case <-t.C:
				// A Force click lands in the successor, which serves the
				// page; it addresses the request here by pid.
				if !upgrade.Forced() && upgrade.DrainForceRequested(drainDir, os.Getpid()) {
					logger.Warn().Strs("interrupting", upgrade.Busy()).
						Msg("upgrade: force requested by the successor — not waiting for the work above")
					upgrade.ForceDrain()
				}
				upgrade.PublishDrainState(drainDir, os.Getpid(), drainStarted, upgrade.Busy(), turnSessions(s.agentsPool)...)
			}
		}
	}()
	defer close(stopPublish)
	// Cancellable work that has run past the stuck-work timeout is stopped
	// (see upgrade.RegisterStuckCancel), so one hung sub-agent cannot keep
	// this generation — and every deploy after it — waiting forever.
	if limit := upgrade.StuckWorkTimeout(); limit > 0 {
		go func() {
			t := time.NewTimer(limit)
			defer t.Stop()
			select {
			case <-stopPublish:
				return
			case <-t.C:
			}
			stopped := upgrade.CancelStuck(context.Background())
			if len(stopped) > 0 {
				logger.Warn().Interface("stopped", stopped).Dur("after", limit).
					Msg("upgrade: stopped work that outlived the drain's stuck-work timeout")
			}
		}()
	}

	quiet := upgrade.DrainQuiet()
	ev := logger.Info().Strs("outstanding", upgrade.Busy()).Dur("settle", quiet)
	dctx := context.Background()
	dcancel := context.CancelFunc(func() {})
	if hard := upgrade.DrainTimeout(); hard > 0 {
		ev = ev.Dur("cap", hard)
		dctx, dcancel = context.WithTimeout(dctx, hard)
	}
	ev.Msg("upgrade: waiting for this process to settle before exiting")
	left := upgrade.WaitSettled(dctx, quiet)
	dcancel()
	if len(left) > 0 {
		logger.Warn().Strs("still_running", left).
			Msg("upgrade: drain cap reached — exiting with work still running (it will be interrupted)")
	} else if rest := upgrade.Busy(); len(rest) > 0 {
		logger.Warn().Strs("cut_off", rest).Strs("waited_for", upgrade.SwapWaitFor()).
			Msg("upgrade: settled — work the swap checklist does not wait for is cut off")
	} else {
		logger.Info().Msg("upgrade: settled — nothing is still running")
	}

	// Everything that finishes on its own has finished. What can still hold
	// the HTTP server open is a stream nobody closed — an SSE subscriber, a
	// websocket — and those do not end while a browser is watching. Dropping
	// them is safe and invisible: the client reconnects, and the successor
	// already owns the socket.
	select {
	case <-shutdownDone:
	default:
		logger.Info().Msg("upgrade: dropping open streams — everything else has finished")
		_ = httpSrv.Close()
		<-shutdownDone
	}
	// A web terminal the dropped websocket did not already end (opened,
	// never attached) is killed here rather than left to its gotty timeout.
	_ = terminal.Default.Shutdown(context.Background())
	// Stop the workflow subsystem explicitly. Its Stop() had no caller at
	// all before this path existed, so every restart cut running workflows
	// off mid-node; here the runs above have already finished, and this only
	// unwinds the (now idle) cron + worker goroutines.
	if s.wfMgr != nil {
		s.wfMgr.Stop()
	}
	// Every turn has drained by now; the shared opencode servers go with
	// this process rather than lingering beside its successor.
	opencodeprovider.ShutdownServers()
	ompprovider.ShutdownServers()
	if s.pluginReloader != nil {
		s.pluginReloader.Stop()
	}
	if s.toolPlugins != nil {
		s.toolPlugins.KillAll()
	}
	// The successor spawns its own service plugins; stop ours (SIGTERM, then
	// SIGKILL) so none is orphaned by the handover, and reap any job run the
	// drain left behind.
	if s.servicePlugins != nil {
		s.servicePlugins.Shutdown()
	}
	jobplugin.KillAll()
	s.hostAPI.Close()
	if s.pluginMgr != nil {
		s.pluginMgr.KillAll()
	}
	select {
	case baton := <-batonCh:
		baton.Release()
		logger.Info().Msg("upgrade: intake baton handed to the successor")
	default:
		// The usual case: releaseIntakeEarly handed it over when the drain began.
	}
	logger.Info().Msg("upgrade: drained, exiting")
}

// releaseIntakeEarly runs at the start of a drain. It stops this process's
// workflow triggers, then releases the intake baton so the successor starts
// cron, workflow triggers and scheduled messages while this process finishes
// its remaining work. The triggers stop BEFORE the baton goes, so a tick is
// never fired by both processes.
func (s *Server) releaseIntakeEarly(logger *zerolog.Logger, batonCh chan *upgrade.IntakeBaton) {
	if s.wfMgr != nil {
		s.wfMgr.StopTriggers()
	}
	select {
	case baton := <-batonCh:
		baton.Release()
		logger.Info().Msg("upgrade: intake baton handed to the successor at drain start — cron and schedules run there now")
	default:
		logger.Warn().Msg("upgrade: no intake baton held at drain start — successor may already have taken over")
	}
}

// Stdio MCP entry points (BuildMCPHandler, RunMCPStdio, resolveWickGateBin)
// live in server_mcp.go. fileExists below is shared by both files.

// dispatchLifecyclePush fans an agent lifecycle transition out to the
// session's opt-in push subscribers (meta.Subscribers, populated via
// POST /tools/agents/sessions/{id}/subscribe).
//
// Only the "idle" transition surfaces a push — that's the "your turn
// is back" moment users actually care about. "working" was dropped
// because it fires at the START of a turn (noise — you just sent the
// message), "spawning" / "killed" are operational events that don't
// need a page.
//
// Body uses the last assistant message snippet so the notification
// previews the result, not just a generic "agent finished". Falls
// back to the session label when the snippet is unavailable.
//
// Sessions are shared (anyone with a wick login can open them) so
// targeting via Subscribers means a user only gets paged about the
// sessions they explicitly watched. SendToUser handles the fan-out
// across each user's devices on the receiving side.
//
// Best-effort: errors are logged but never block the SSE broadcast.
// Service worker on each receiver decides whether to surface as OS
// notification or postMessage an in-app toast — see web/public/js/sw.js.
func broadcastPoolStats(b *agentstool.Broadcaster, pool *agentpool.Pool) {
	if b == nil || pool == nil {
		return
	}
	entries := pool.ActiveSnapshot()
	procs := make([]agentstool.LiveProcessEntry, 0, len(entries))
	for _, e := range entries {
		prov := e.ProviderType
		if e.ProviderName != "" && e.ProviderName != e.ProviderType {
			prov = e.ProviderType + "/" + e.ProviderName
		}
		procs = append(procs, agentstool.LiveProcessEntry{
			SessionID: e.SessionID,
			AgentName: e.AgentName,
			Provider:  prov,
			PID:       e.PID,
			Queued:    e.Queued,
			Alive:     e.Respawns || e.PID == 0 || processctl.ProcessAlive(e.PID),
			Lifecycle: e.Lifecycle,
			Substate:  e.Substate,
		})
	}
	b.PublishPoolStats(pool.Active(), pool.MaxConcurrent(), pool.QueueLen(), procs)
}

func dispatchLifecyclePush(ctx context.Context, pushSvc *pwa.PushService, mgr *agentregistry.Manager, layout agentconfig.Layout, ev agentpool.LifecycleEvent) {
	if pushSvc == nil || mgr == nil {
		return
	}
	if ev.Lifecycle != "idle" {
		return
	}
	sess, ok := mgr.Registry().Session(ev.SessionID)
	if !ok {
		return
	}
	if len(sess.Meta.Subscribers) == 0 {
		return
	}
	title := "Agent is idle — your turn"
	body := lastAssistantPreview(layout, ev.SessionID, 140)
	if body == "" {
		// No assistant text available (early failure, killed mid-turn,
		// etc.) — fall back to the session label so the user at least
		// recognises which session pinged.
		if label := strings.TrimSpace(sess.Meta.Label); label != "" {
			body = label
		} else {
			body = ev.AgentName
		}
	}
	url := "/tools/agents/sessions/" + ev.SessionID
	subscribers := append([]string(nil), sess.Meta.Subscribers...)
	go func() {
		bgCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		for _, userID := range subscribers {
			if _, err := pushSvc.SendToUser(bgCtx, userID, title, body, url); err != nil {
				log.Warn().
					Err(err).
					Str("session", ev.SessionID).
					Str("user", userID).
					Str("lifecycle", ev.Lifecycle).
					Msg("push: lifecycle dispatch had send errors")
			}
		}
	}()
}

// lastAssistantPreview returns the trimmed first `max` runes of the
// most recent assistant turn in the session's conversation.jsonl.
// Empty string when nothing is readable (missing file, no assistant
// turns yet, decode failure). Best-effort: errors are silently turned
// into "" so callers can fall back to a label.
//
// Walks the file forward — for typical short sessions this is cheap;
// long sessions might want a reverse scan but jsonl is line-oriented
// so a forward scan is simplest and reliable.
func lastAssistantPreview(layout agentconfig.Layout, sessionID string, max int) string {
	if max <= 0 {
		max = 140
	}
	var last string
	storage.ReadJSONL(layout.SessionConversation(sessionID), func(line []byte) bool {
		var t store.ConversationTurn
		if json.Unmarshal(line, &t) != nil {
			return true
		}
		if t.Role == "assistant" && strings.TrimSpace(t.Text) != "" {
			last = t.Text
		}
		return true
	})
	last = strings.TrimSpace(last)
	if last == "" {
		return ""
	}
	// Collapse newlines so the notification doesn't render a multi-
	// line wall (most OS notif systems truncate vertically anyway).
	last = strings.Join(strings.Fields(last), " ")
	r := []rune(last)
	if len(r) > max {
		return string(r[:max]) + "…"
	}
	return last
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// summarizeToolArgs renders a tool call's args as a single-line string
// for display in the approval modal and for gate.MatchKey hashing, when
// the tool has no single obvious "command" field (unlike shell). Falls
// back to a raw JSON dump; errors render as "(unrenderable args)" rather
// than failing the gate check.
func summarizeToolArgs(args map[string]any) string {
	b, err := json.Marshal(args)
	if err != nil {
		return "(unrenderable args)"
	}
	return string(b)
}

// wickRequestApproval blocks the calling tool dispatch on the same
// ApprovalManager the CLI providers' gate binary drives — an
// in-process call (gate.ApprovalManager.RequestApproval) rather than a
// socket round-trip, since wick's engine already runs inside this
// process. Returns deny=true with a reason built from the manager's
// decision; approve_* decisions return deny=false.
func wickRequestApproval(ctx context.Context, mgr *gate.ApprovalManager, pool *agentpool.Pool, sessionID, toolName, cmd string) (bool, string) {
	if mgr == nil {
		// Gate socket failed to bind at boot — fail open rather than
		// wedging every wick tool call on a manager that can't resolve.
		return false, ""
	}
	var cwd string
	for _, e := range pool.ActiveSnapshot() {
		if e.SessionID == sessionID {
			cwd = e.CWD
			break
		}
	}
	matchKey := gate.MatchKey(toolName, cmd)
	resp := mgr.RequestApproval(ctx, gate.ApprovalRequest{
		ID:        uuid.NewString(),
		SessionID: sessionID,
		Tool:      toolName,
		Cmd:       cmd,
		WorkDir:   cwd,
		MatchKey:  matchKey,
		// Stamped like the gate binary does, so a countdown rendered for
		// an in-process request is measured from the same origin.
		Timestamp: time.Now().UnixMilli(),
	})
	if gate.IsApprove(resp.Decision) {
		return false, ""
	}
	reason := resp.Reason
	if reason == "" {
		reason = "blocked by command gate"
	}
	return true, "command gate: " + reason
}

// parseGateRules decodes the kvlist JSON (pattern|scope columns) stored in
// AllowedCmds into a slice of gate.CommandRule.
func parseGateRules(raw string) []gate.CommandRule {
	if raw == "" {
		return nil
	}
	var rows []map[string]string
	if err := json.Unmarshal([]byte(raw), &rows); err != nil {
		return nil
	}
	rules := make([]gate.CommandRule, 0, len(rows))
	for _, r := range rows {
		pattern := strings.TrimSpace(r["pattern"])
		if pattern == "" {
			continue
		}
		rules = append(rules, gate.CommandRule{
			Pattern: pattern,
			Scope:   strings.TrimSpace(r["scope"]),
		})
	}
	return rules
}

// encDecryptorFunc adapts a func(string)(string,error) to the
// engine.SecretDecryptor interface so enc.Service.DecryptMaster can
// be wired into the engine without a new concrete type in enc/.
type encDecryptorFunc func(string) (string, error)

func (f encDecryptorFunc) Decrypt(token string) (string, error) { return f(token) }

// toSchemaMap normalizes an MCP tool descriptor's InputSchema (typed as
// any) into the map[string]any JSON-Schema shape the wick provider's
// tool seam expects. Direct assert first; otherwise a JSON round-trip
// (handles typed structs). nil / unconvertible → an empty object schema.
func toSchemaMap(v any) map[string]any {
	if v == nil {
		return map[string]any{"type": "object"}
	}
	if m, ok := v.(map[string]any); ok {
		return m
	}
	b, err := json.Marshal(v)
	if err != nil {
		return map[string]any{"type": "object"}
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil || m == nil {
		return map[string]any{"type": "object"}
	}
	return m
}

// channelKindOf classifies a session's channel for ticket auto-create
// rules: "dm", "channel", or "" when the session did not come from a
// channel at all.
//
// Derived from the channel id rather than stored on the session, because
// the id already carries the fact: Slack ids start with D for a direct
// message and C/G for a channel, and a Telegram chat id is negative for a
// group. That keeps "auto-ticket everything except DMs" expressible without
// adding a field every transport would have to remember to set.
func channelKindOf(m agentsession.Meta) string {
	id := strings.TrimSpace(m.ChannelID)
	if id == "" {
		return ""
	}
	switch m.Origin {
	case agentsession.OriginSlack:
		switch id[0] {
		case 'D':
			return agentproject.ChannelKindDM
		case 'C', 'G':
			return agentproject.ChannelKindChannel
		}
	case agentsession.OriginTelegram:
		if strings.HasPrefix(id, "-") {
			return agentproject.ChannelKindChannel
		}
		return agentproject.ChannelKindDM
	}
	return agentproject.ChannelKindChannel
}

// scheduleProjectNamer resolves a project id to its display name for the
// admin schedules page, so a row reads "Ygsw Bot" rather than a uuid. A
// project that no longer exists yields "", and the page falls back to showing
// the id — better than a blank cell when the point is to spot a stale row.
type scheduleProjectNamer struct{ layout agentconfig.Layout }

func (n scheduleProjectNamer) ProjectName(id string) string {
	p, err := agentproject.Load(n.layout, id)
	if err != nil {
		return ""
	}
	return p.Meta.Name
}

// teamAgentLister feeds /admin/team-agents from the agents tool.
// agentAccessLister adapts agentstool.AgentConnectorAccess for the
// admin usage_connectors report.
type agentAccessLister struct{}

func (agentAccessLister) AgentConnectorAccess(ctx context.Context) ([]usagereport.AgentAccess, error) {
	return agentstool.AgentConnectorAccess(ctx)
}

type teamAgentLister struct{}

func (teamAgentLister) TeamAgents(ctx context.Context) ([]admin.TeamAgent, error) {
	rows, err := agentstool.TeamAgentsForAdmin(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]admin.TeamAgent, len(rows))
	for i, r := range rows {
		out[i] = admin.TeamAgent{ID: r.ID, Name: r.Name, Handle: r.Handle, OwnerUserID: r.OwnerUserID, Block: r.Block, Disabled: r.Disabled}
	}
	return out, nil
}

func (teamAgentLister) TrackTeamAgentChange(ctx context.Context, id string) func() {
	return agentstool.TrackTeamAgentChange(ctx, id)
}
