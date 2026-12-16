package manager

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	connplugin "github.com/yogasw/wick/internal/connectors/plugin"
	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/login"
	"github.com/yogasw/wick/internal/plugins/source"
	wickplugin "github.com/yogasw/wick/pkg/plugin"
)

// PluginSourcesHandler serves Admin → Plugins: sources (url / GitHub),
// the Available list they offer, zip upload, the six-step Test, Check now,
// and the per-plugin source status the detail pages use for the "Update
// available" badge. Reading is open to any logged-in user; every action is
// admin-only. A source's PAT is write-only — responses only say has_pat.
type PluginSourcesHandler struct {
	Sources *source.Manager
	// Health reports runtime health of an installed key (step 6 of Test).
	Health source.HealthFunc
}

// RegisterRoutes wires /manager/api/plugin-sources and the upload endpoint.
func (h *PluginSourcesHandler) RegisterRoutes(mux *http.ServeMux, authMidd *login.Middleware) {
	auth := func(next http.HandlerFunc) http.Handler { return authMidd.RequireAuth(next) }
	admin := func(next http.HandlerFunc) http.Handler { return authMidd.RequireAdmin(next) }
	mux.Handle("GET /manager/api/plugin-sources", auth(h.apiList))
	mux.Handle("POST /manager/api/plugin-sources", admin(h.apiCreate))
	mux.Handle("POST /manager/api/plugin-sources/test", admin(h.apiTestInput))
	mux.Handle("POST /manager/api/plugin-sources/{id}", admin(h.apiEdit))
	mux.Handle("DELETE /manager/api/plugin-sources/{id}", admin(h.apiDelete))
	mux.Handle("POST /manager/api/plugin-sources/{id}/test", admin(h.apiTest))
	mux.Handle("POST /manager/api/plugin-sources/{id}/check", admin(h.apiCheck))
	mux.Handle("POST /manager/api/plugin-sources/{id}/install", admin(h.apiInstall))
	mux.Handle("GET /manager/api/plugin-available", auth(h.apiAvailable))
	mux.Handle("GET /manager/api/plugin-audit", admin(h.apiAudit))
	mux.Handle("POST /manager/api/plugins/upload", admin(h.apiUpload))
	mux.Handle("GET /manager/api/plugins/{key}/source", auth(h.apiPluginSource))
}

// sourceView is the API shape of a source; the PAT never leaves the server.
type sourceView struct {
	ID              string     `json:"id"`
	Name            string     `json:"name"`
	Type            string     `json:"type"`
	URL             string     `json:"url,omitempty"`
	Repo            string     `json:"repo,omitempty"`
	Private         bool       `json:"private"`
	HasPAT          bool       `json:"has_pat"`
	PubKey          string     `json:"pub_key,omitempty"`
	KeyFilter       string     `json:"key_filter,omitempty"`
	AllowPrerelease bool       `json:"allow_prerelease"`
	AutoUpdate      bool       `json:"auto_update"`
	PollMinutes     int        `json:"poll_minutes"`
	Enabled         bool       `json:"enabled"`
	LastCheckAt     *time.Time `json:"last_check_at,omitempty"`
	LastStatus      string     `json:"last_status,omitempty"`
	LastError       string     `json:"last_error,omitempty"`
	Plugins         int        `json:"plugins"`
}

func viewSource(s entity.PluginSource) sourceView {
	v := sourceView{ID: s.ID, Name: s.Name, Type: s.Type, URL: s.URL, Private: s.Private, HasPAT: s.PAT != "",
		PubKey: s.PubKey, KeyFilter: s.KeyFilter, AllowPrerelease: s.AllowPrerelease, AutoUpdate: s.AutoUpdate,
		PollMinutes: s.PollMinutes, Enabled: s.Enabled, LastCheckAt: s.LastCheckAt, LastStatus: s.LastStatus,
		LastError: s.LastError, Plugins: len(source.Entries(&s))}
	if s.Type == source.TypeGitHub {
		v.Repo = s.Owner + "/" + s.Repo
	}
	return v
}

func actor(r *http.Request) string {
	if u := login.GetUser(r.Context()); u != nil {
		return u.Email
	}
	return ""
}

func isAdmin(r *http.Request) bool {
	u := login.GetUser(r.Context())
	return u != nil && u.IsAdmin()
}

func jsonErr(w http.ResponseWriter, code int, err error) {
	writeJSON(w, code, map[string]string{"error": err.Error()})
}

func (h *PluginSourcesHandler) apiList(w http.ResponseWriter, r *http.Request) {
	list, err := h.Sources.List()
	if err != nil {
		jsonErr(w, http.StatusInternalServerError, err)
		return
	}
	out := make([]sourceView, 0, len(list))
	for _, s := range list {
		out = append(out, viewSource(s))
	}
	writeJSON(w, http.StatusOK, map[string]any{"sources": out, "is_admin": isAdmin(r)})
}

func (h *PluginSourcesHandler) save(w http.ResponseWriter, r *http.Request, id string) {
	var in source.SourceInput
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&in); err != nil {
		jsonErr(w, http.StatusBadRequest, err)
		return
	}
	s, err := h.Sources.Save(id, in, actor(r))
	if err != nil {
		jsonErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, viewSource(*s))
}

// apiCreate runs the same check as Test before saving; a failed check answers
// 422 with the steps and stores nothing, so the form can be fixed and resent.
func (h *PluginSourcesHandler) apiCreate(w http.ResponseWriter, r *http.Request) {
	var in source.SourceInput
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&in); err != nil {
		jsonErr(w, http.StatusBadRequest, err)
		return
	}
	s, steps, err := h.Sources.Add(r.Context(), in, actor(r), h.Health)
	var verr *source.ValidationError
	switch {
	case errors.As(err, &verr):
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": err.Error(), "steps": steps})
		return
	case err != nil:
		jsonErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, viewSource(*s))
}

// apiTestInput checks an unsaved source from the Add form. Nothing is stored;
// ?id= tests an edit so a stored PAT is used when the field is left empty.
func (h *PluginSourcesHandler) apiTestInput(w http.ResponseWriter, r *http.Request) {
	var in source.SourceInput
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&in); err != nil {
		jsonErr(w, http.StatusBadRequest, err)
		return
	}
	steps, err := h.Sources.TestInput(r.Context(), r.URL.Query().Get("id"), in, h.Health)
	if err != nil {
		jsonErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"steps": steps})
}
func (h *PluginSourcesHandler) apiEdit(w http.ResponseWriter, r *http.Request) {
	h.save(w, r, r.PathValue("id"))
}

func (h *PluginSourcesHandler) apiDelete(w http.ResponseWriter, r *http.Request) {
	if err := h.Sources.Delete(r.PathValue("id"), actor(r)); err != nil {
		jsonErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (h *PluginSourcesHandler) apiTest(w http.ResponseWriter, r *http.Request) {
	s, err := h.Sources.Get(r.PathValue("id"))
	if err != nil {
		jsonErr(w, http.StatusNotFound, err)
		return
	}
	steps := h.Sources.Client.Test(r.Context(), s, h.Health)
	writeJSON(w, http.StatusOK, map[string]any{"steps": steps})
}

func (h *PluginSourcesHandler) apiCheck(w http.ResponseWriter, r *http.Request) {
	res, err := h.Sources.Check(r.Context(), r.PathValue("id"))
	if err != nil {
		jsonErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *PluginSourcesHandler) apiInstall(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Key string `json:"key"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Key == "" {
		jsonErr(w, http.StatusBadRequest, fmt.Errorf("key required"))
		return
	}
	in, err := h.Sources.InstallFromSource(r.Context(), r.PathValue("id"), req.Key, actor(r), nil)
	if err != nil {
		jsonErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "key": in.Key, "kind": in.Kind, "version": in.Version})
}

// availableView is one plugin offered by a source, with its install status.
type availableView struct {
	SourceID         string   `json:"source_id"`
	SourceName       string   `json:"source_name"`
	Key              string   `json:"key"`
	Kind             string   `json:"kind"`
	Name             string   `json:"name"`
	Description      string   `json:"description,omitempty"`
	Version          string   `json:"version"`
	InstalledVersion string   `json:"installed_version,omitempty"`
	ArchOK           bool     `json:"arch_ok"`
	OSArch           []string `json:"os_arch"`
}

func (h *PluginSourcesHandler) apiAvailable(w http.ResponseWriter, r *http.Request) {
	out, err := h.listAvailable()
	if err != nil {
		jsonErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"available": out, "is_admin": isAdmin(r)})
}

func (h *PluginSourcesHandler) listAvailable() ([]availableView, error) {
	list, err := h.Sources.List()
	if err != nil {
		return nil, err
	}
	installed := installedVersions()
	out := []availableView{}
	// Installed plugins stay listed (installed_version set) so the
	// Marketplace can offer Update / Uninstall; a disabled source offers
	// nothing.
	for _, s := range list {
		if !s.Enabled {
			continue
		}
		for _, e := range source.Entries(&s) {
			v := availableView{SourceID: s.ID, SourceName: s.Name, Key: e.Key, Kind: wickplugin.NormalizeKind(e.Kind),
				Name: e.Name, Description: e.Description, Version: e.Version, InstalledVersion: installed[e.Key], OSArch: []string{}}
			for oa := range e.Assets {
				v.OSArch = append(v.OSArch, oa)
				v.ArchOK = v.ArchOK || oa == source.HostOSArch()
			}
			out = append(out, v)
		}
	}
	return out, nil
}

func (h *PluginSourcesHandler) apiAudit(…63408 tokens truncated…or use --localhost on `server` / `start`)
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
