package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/playwright-community/playwright-go"
	"github.com/yogasw/wick/pkg/connector"
	wickplugin "github.com/yogasw/wick/pkg/plugin"
	"github.com/yogasw/wick/pkg/safeexec"
)

// Live sessions are the persistent-browser mode. Unlike the ephemeral task ops
// (launch → act → close), a live session is a Chromium process launched
// DETACHED — its lifetime is independent of this plugin subprocess.
//
// Why detached: wick kills an idle plugin subprocess (default 5min) and evicts
// it when the pool is full. A browser held in this process's memory would die
// with it. So instead we spawn Chromium as its own OS process listening on a
// CDP debug port, and persist just the {pid, cdp endpoint} to a file. Any later
// call — even one served by a freshly respawned plugin process — reads the file
// and reconnects over CDP (playwright.Chromium.ConnectOverCDP). The browser (and
// its open tabs) survive across plugin restarts; only session_close ends it.
//
// This was validated on Windows where a fixed debug port fails (port-exclusion
// ranges + sandbox policy): the fix is --remote-debugging-port=0 (chrome picks a
// free port) read back from the DevToolsActivePort file, plus --no-sandbox.

// sessionMeta is the on-disk record for one live browser, stored at
// <sessionDir>/<id>.json. It is the ONLY state that outlives the plugin
// process; the *playwright.Browser handle is reconnected per call from CDPURL.
type sessionMeta struct {
	ID       string    `json:"id"`
	PID      int       `json:"pid"`
	CDPURL   string    `json:"cdp_url"`
	Browser  string    `json:"browser"`
	Created  time.Time `json:"created"`
	UserData string    `json:"user_data_dir"`
	// LastUsed is refreshed every time an op touches this session. It is what
	// the idle reaper measures against — Created alone cannot tell a session
	// used seconds ago from one abandoned an hour ago. Zero value (sessions
	// written by an older plugin) is treated as Created by sessionIdleFor.
	LastUsed time.Time `json:"last_used,omitempty"`
	// Profile is the caller-supplied named profile this session runs against,
	// empty for an anonymous session. A named profile's UserData dir is
	// profile-<name> and is NOT swept on close — its login/cookies persist so a
	// later session_open(profile=<name>) reuses it. Anonymous sessions use
	// profile-<session-id> and are cleaned up as before.
	Profile string `json:"profile,omitempty"`
}

// liveConn is a per-call reconnection to a live session: a fresh playwright Run
// plus a CDP-attached Browser. Close disconnects (pw.Stop + browser disconnect)
// WITHOUT killing the detached Chromium — that only happens on session_close.
type liveConn struct {
	pw      *playwright.Playwright
	browser playwright.Browser
	meta    sessionMeta
}

// closeGrace bounds how long close() waits for the driver disconnect. Both
// browser.Close (CDP disconnect) and pw.Stop (stop the Node driver) are blocking
// pipe calls; if the driver is wedged they can hang forever. We wait this long,
// then abandon the wait so the caller returns — the OS reaps the orphaned driver
// process rather than a Go goroutine blocking on it indefinitely (a zombie).
const closeGrace = 5 * time.Second

func (lc *liveConn) close() {
	done := make(chan struct{})
	go func() {
		defer close(done)
		if lc.browser != nil {
			_ = lc.browser.Close() // CDP: disconnect only, chrome process stays
		}
		if lc.pw != nil {
			_ = lc.pw.Stop()
		}
	}()
	select {
	case <-done:
	case <-time.After(closeGrace):
		// Driver disconnect wedged. Return anyway; the abandoned goroutine ends
		// when the driver process finally dies / its pipe closes, and pw.Stop's
		// child process is reaped by the OS.
	}
}

// quiesce gives the driver a brief moment to drain in-flight CDP events before
// the deferred close() tears the connection down. On a LIVE session the same
// browser is also feeding the live-view panel's screencast, so CDP events keep
// arriving asynchronously; disconnecting (pw.Stop) while the Node driver still
// has a frame or requestfinished queued makes it write to a closing pipe and
// crash with EPIPE — which left the run "stuck" and killed the driver. Detaching
// our own capture listener removes the one source we own; this settle covers the
// events we don't (screencast), letting the queue drain first. Cheap and
// bounded — it's a teardown-only pause, not on the hot path.
func (lc *liveConn) quiesce() { time.Sleep(150 * time.Millisecond) }

// sessionDir is where session metadata AND downloaded browser assets live.
// Resolution order:
//  1. session_dir config — explicit admin override, always wins.
//  2. the plugin's persistent data dir (~/.<app>/plugins/playwright_browser),
//     resolved from the binary's own location by wickplugin.DataDir — no env,
//     no host cooperation. This is where big downloads (cloakbrowser, ~378MB)
//     land so they survive OS temp cleanups.
//
// wickplugin.DataDir itself falls back to <os-temp>/wick-plugins only for
// throwaway dev runs where the binary isn't under an installed plugins tree.
func sessionDir(c *connector.Ctx) string {
	if d := strings.TrimSpace(c.Cfg("session_dir")); d != "" {
		return d
	}
	return wickplugin.DataDir(pluginKey)
}

// maxLiveSessions is the safety cap on concurrently-live browsers.
//
// Config max_live_sessions. The field seeds as 1 (default=1 tag), so a fresh
// instance shows "1" not a confusing "0". An explicit 0 (or negative) means
// UNLIMITED — the admin opted out of the cap. Returns 0 to signal "no limit";
// openSession special-cases it rather than comparing len >= 0.
//
// CloakBrowser license lock: the free tier is ONE concurrent session (per
// CloakBrowser's plan). So when the selected engine is the free "cloakbrowser"
// (or "cloakbrowser-pro" whose CLI reports a non-pro tier), the cap is
// hard-pinned to 1 regardless of the admin's max_live_sessions — running a
// second free session would just fail to get a slot and hold the seat until it
// times out (~15 min). The pro engine at its licensed "pro" tier allows more, so
// the admin's configured cap applies (see isCloakFree).
func maxLiveSessions(c *connector.Ctx) int {
	if isCloakFree(c) {
		return 1
	}
	v := c.CfgInt("max_live_sessions")
	if v <= 0 {
		return 0 // unlimited
	}
	return v
}

// maxTabsPerSession is the per-session tab cap (config max_tabs_per_session).
// Seeds as 1 (default=1) so sessions are single-tab unless explicitly opened up.
// An explicit 0 (or negative) means UNLIMITED. Returns 0 to signal "no limit".
func maxTabsPerSession(c *connector.Ctx) int {
	v := c.CfgInt("max_tabs_per_session")
	if v <= 0 {
		return 0 // unlimited
	}
	return v
}

// ── open ─────────────────────────────────────────────────────────────

// openSession launches a detached Chromium on a dynamic CDP port and persists
// its metadata. It enforces maxLiveSessions and returns the new session id.
func openSession(c *connector.Ctx) (any, error) {
	dir := sessionDir(c)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create session dir: %w", err)
	}

	// Reclaim abandoned browsers before counting: a session nobody has touched
	// past its idle timeout should not hold the last slot hostage.
	maybeReap(c)

	// A named profile already driven by a live session is handed back instead
	// of refused: a Chromium --user-data-dir is single-owner, and an agent that
	// lost its session_id should land on the one browser, never start a second.
	// Checked before the cap so "reopen my profile" never reads as "limit hit".
	if profile, err := resolveProfile(c, c.Input("profile")); err == nil && profile != "" {
		if profileReserved(c, profile) {
			return nil, fmt.Errorf("profile %q is reserved for another browser instance (reserved_profiles in this instance's config): open it on the instance that holds it, or use a tab in a session of your own profile here", profile)
		}
		if owner, ok := profileInUse(c, profile); ok {
			touchSession(c, owner)
			return map[string]any{
				"session_id": owner,
				"profile":    profile,
				"reused":     true,
				"note":       "This profile already has a live browser; reusing it instead of opening a second one. Pass this session_id to run/screenshot/etc.",
			}, nil
		}
	}

	// Enforce the live-session cap (count valid, still-running sessions).
	// listSessions already sweeps dead ones, so a browser that crashed or was
	// killed no longer counts against the cap. cap == 0 means unlimited.
	live, err := ownedLiveSessions(c)
	if err != nil {
		return nil, err
	}
	if cap := maxLiveSessions(c); cap > 0 && len(live) >= cap {
		live = evictForSlot(c, live, cap)
		if len(live) >= cap {
			return nil, fmt.Errorf("live session limit reached (%d/%d). %s", len(live), cap, describeBlockingSessions(c, live))
		}
	}

	// Live sessions rely on the Chromium DevTools protocol (--remote-debugging-port
	// + the DevToolsActivePort file). Only Chromium engines expose that: the stock
	// chromium and both cloakbrowser variants (patched Chromium). Firefox/WebKit
	// don't, so guard early with a clear message instead of hanging until the 20s
	// port timeout.
	b := strings.ToLower(strings.TrimSpace(c.Cfg("browser")))
	if b != "" && b != defBrowser && !isCloakEngine(b) && !isMoliEngine(b) {
		return nil, fmt.Errorf("live sessions require a CDP engine (chromium, cloakbrowser, cloakbrowser-pro, or moli); this instance uses %q. Use the ephemeral ops (run/screenshot/...) for firefox/webkit, or set browser=chromium", c.Cfg("browser"))
	}
	launchExtra, err := parseLaunchArgs(c.Input("launch_args"))
	if err != nil {
		return nil, err
	}
	if isMoliEngine(b) {
		if len(launchExtra) > 0 {
			return nil, fmt.Errorf("launch_args is for chromium/cloakbrowser; on moli use get_markdown extra_args or the run cdp action")
		}
		return openMoliSession(c, dir)
	}

	// Resolve the browser binary via playwright (respects executable_path too).
	pw, err := driverFor(c)
	if err != nil {
		return nil, err
	}
	defer pw.Stop()
	bt, err := browserType(pw, c.Cfg("browser"))
	if err != nil {
		return nil, err
	}
	// Binary precedence mirrors launchOptions(): explicit executable_path wins;
	// otherwise a cloak engine uses its resolved stealth binary (free → wick's
	// GitHub download, pro → the CLI-managed one), and stock chromium falls back to
	// the Playwright-managed binary. browserType maps both cloak variants onto
	// pw.Chromium, so bt.ExecutablePath() would point at the wrong (stock chromium)
	// binary for cloak — resolve cloak explicitly.
	chromeBin := strings.TrimSpace(c.Cfg("executable_path"))
	if chromeBin == "" && isCloakEngine(b) {
		chromeBin = resolveCloakBinary(c, b)
	}
	if chromeBin == "" {
		chromeBin = bt.ExecutablePath()
	}
	if chromeBin == "" {
		return nil, fmt.Errorf("could not resolve a browser binary for live sessions")
	}

	id := newSessionID(c)

	// Resolve the profile dir. resolveProfile folds the caller's argument with
	// the instance defaults (default_profile / force_default_profile): a named
	// profile (validated) gives a stable profile-<name> dir that persists across
	// sessions so login carries over, while an empty result falls back to the
	// per-session profile-<id> dir (anonymous, swept on close). A named profile
	// already driven by a live session is rejected: a Chromium --user-data-dir is
	// single-owner, so two live browsers on the same dir corrupt it.
	profile, err := resolveProfile(c, c.Input("profile"))
	if err != nil {
		return nil, err
	}
	if profile != "" {
		if owner, ok := profileInUse(c, profile); ok {
			return nil, fmt.Errorf("profile %q is already in use by live session %s: close it first (session_close) before reopening the profile", profile, owner)
		}
	}
	udd := profileDir(dir, profile, id)

	args := []string{
		"--remote-debugging-port=0", // dynamic port — dodges Windows port-exclusion ranges
		"--user-data-dir=" + udd,
		"--no-first-run", "--no-default-browser-check",
		"--no-sandbox", // required where the sandbox helper is blocked
	}
	// Honor the Headless config. This path launches Chrome DETACHED (not via
	// Playwright), so it must stay alive on its own waiting for a CDP client.
	// Newer Chromium (the pro v150 binary) EXITS immediately under classic
	// --headless=old when detached, so use --headless=new here (it keeps serving
	// CDP). It briefly shows a window on Windows, but we do NOT force a tiny
	// off-screen window to hide it — a 1×1 off-screen window gives CloakBrowser an
	// incoherent screen size (an "impossible window" bot tell) that makes the
	// stealth binary drop the page. A momentary flash is the lesser evil vs. a
	// broken stealth session. For cloak also add the stealth fingerprint args so
	// the detached browser matches the Playwright-launched one.
	exts := installedExtensions(c)
	if headless(c) {
		args = append(args, "--headless=new")
	}
	if isCloakEngine(b) {
		args = append(args, cloakArgsFor(c, profile)...)
	}
	if c.CfgBool("in_process_iframes") {
		args = append(args, "--disable-site-isolation-trials", "--disable-features=IsolateOrigins,site-per-process")
	}
	if len(exts) > 0 {
		joined := strings.Join(exts, ",")
		args = append(args, "--load-extension="+joined, "--disable-extensions-except="+joined)
	}
	// Caller flags go before the proxy so the connector's network setting
	// is the last word on a flag both name.
	args = append(args, launchExtra...)
	if px := strings.TrimSpace(c.Cfg("proxy_server")); px != "" {
		args = append(args, "--proxy-server="+px)
	}

	cmd := safeexec.Command(chromeBin, args...)
	// Carry the CloakBrowser license key into the browser's environment so a Pro
	// key runs the licensed tier (more concurrent sessions). Applies to both cloak
	// variants; no-op for other engines / when no key is set.
	if isCloakEngine(b) {
		if env := cloakCLIEnv(c); len(env) > 0 {
			cmd.Env = append(cmd.Environ(), env...)
		}
	}
	// A browser killed without cleanup (OOM, kill -9, reaper) leaves Chrome's
	// singleton files behind pointing at a dead PID; the next launch against the
	// same user-data dir then refuses to start. Sweep them first so a crashed
	// session never wedges the profile permanently.
	clearStaleProfileLocks(udd)

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("launch detached browser: %w", err)
	}
	// Release the child handle: we never Wait() it (the browser outlives this
	// call by design), and an un-waited child becomes a <defunct> zombie when it
	// dies while this plugin is still alive. Release hands reaping to init.
	// This does NOT terminate Chrome — only session_close / the idle reaper do.
	defer func() { _ = cmd.Process.Release() }()

	// Chrome writes the chosen port to <udd>/DevToolsActivePort once ready.
	port, ok := readDevToolsPort(udd, 20*time.Second)
	if !ok {
		_ = cmd.Process.Kill()
		return nil, fmt.Errorf("browser did not expose a CDP port within 20s (check host sandbox/port policy)")
	}
	cdpURL := "http://127.0.0.1:" + port

	meta := sessionMeta{
		ID:       id,
		PID:      cmd.Process.Pid,
		CDPURL:   cdpURL,
		Browser:  c.Cfg("browser"),
		Created:  sessionNow(c),
		UserData: udd,
		Profile:  profile,
	}
	if err := writeMeta(dir, meta); err != nil {
		_ = cmd.Process.Kill()
		return nil, fmt.Errorf("persist session: %w", err)
	}
	// Detach: we intentionally do not Wait() — the browser outlives this call
	// and this plugin process. session_close reaps it by PID.
	return map[string]any{
		"session_id": id,
		"pid":        meta.PID,
		"cdp_url":    cdpURL,
		"profile":    profile,
		"note":       "Live browser started. Pass this session_id to run/screenshot/etc to reuse it. Close it with session_close when done.",
	}, nil
}

// openMoliSession is openSession for the moli engine. Moli is not Chromium, so
// instead of a detached chrome + DevToolsActivePort it starts a detached
// `moli serve` on a free port with the profile as --profile-dir. The metadata,
// profile rules and reconnect path (ConnectOverCDP) are shared with Chromium.
func openMoliSession(c *connector.Ctx, dir string) (any, error) {
	id := newSessionID(c)
	profile, err := resolveProfile(c, c.Input("profile"))
	if err != nil {
		return nil, err
	}
	if profile != "" {
		if owner, ok := profileInUse(c, profile); ok {
			return nil, fmt.Errorf("profile %q is already in use by live session %s: close it first (session_close) before reopening the profile", profile, owner)
		}
	}
	udd := profileDir(dir, profile, id)
	if err := os.MkdirAll(udd, 0o755); err != nil {
		return nil, fmt.Errorf("create profile dir: %w", err)
	}
	// Moli takes an flock on the profile, so a killed server never leaves a
	// stale lock behind — no clearStaleProfileLocks needed here.
	mp, err := startMoli(c, udd, filepath.Join(udd, "moli-serve.log"))
	if err != nil {
		return nil, err
	}
	touchProfileDir(udd, sessionNow(c))
	meta := sessionMeta{
		ID:       id,
		PID:      mp.cmd.Process.Pid,
		CDPURL:   mp.cdpURL,
		Browser:  moliEngine,
		Created:  sessionNow(c),
		UserData: udd,
		Profile:  profile,
	}
	if err := writeMeta(dir, meta); err != nil {
		mp.stop()
		return nil, fmt.Errorf("persist session: %w", err)
	}
	return map[string]any{
		"session_id": id,
		"pid":        meta.PID,
		"cdp_url":    mp.cdpURL,
		"profile":    profile,
		"note":       moliSessionNote(len(installedExtensions(c))),
	}, nil
}

// moliSessionNote is session_open's note for a moli session. Installed
// extensions only load into Chromium, so say they were skipped rather than
// leave the agent assuming they are active.
func moliSessionNote(extensions int) string {
	note := "Live moli browser started. Pass this session_id to run/screenshot/etc to reuse it. Close it with session_close when done."
	if extensions > 0 {
		note += fmt.Sprintf(" Moli does not load browser extensions; %d installed extension(s) were skipped.", extensions)
	}
	return note
}

// ── connect ──────────────────────────────────────────────────────────

// connectSession reads a session's metadata and reconnects over CDP. The
// returned liveConn.close() disconnects without killing the browser.
func connectSession(c *connector.Ctx, id string) (*liveConn, error) {
	// Every live-session op funnels through here, so this is the one place that
	// has to record activity for the idle reaper. Done before the CDP dial: a
	// slow or failing connect is still someone using the session, and letting a
	// failed reconnect count as "idle" would reap a browser mid-retry.
	touchSession(c, id)
	return connectSessionNoTouch(c, id)
}

// connectSessionNoTouch reconnects without recording activity, for reads
// (listing) that must not keep an unused browser alive.
func connectSessionNoTouch(c *connector.Ctx, id string) (*liveConn, error) {
	meta, err := readMeta(sessionDir(c), id)
	if err != nil {
		return nil, err
	}
	// Reconnecting to an already-running browser over CDP never launches a new
	// browser, so it only needs the node driver — never the Chromium download.
	pw, err := ensureDriverNoInstall()
	if err != nil {
		return nil, err
	}
	bt, err := browserType(pw, meta.Browser)
	if err != nil {
		_ = pw.Stop()
		return nil, err
	}
	browser, err := bt.ConnectOverCDP(meta.CDPURL)
	if err != nil {
		_ = pw.Stop()
		return nil, fmt.Errorf("reconnect to session %s: %w (the browser may have been closed; run session_close to clean up)", id, err)
	}
	return &liveConn{pw: pw, browser: browser, meta: meta}, nil
}

// firstContext returns the browser's default context, creating a page-less one
// only if somehow none exists (a CDP-attached chrome always has one).
func (lc *liveConn) firstContext() (playwright.BrowserContext, error) {
	ctxs := lc.browser.Contexts()
	if len(ctxs) == 0 {
		return nil, fmt.Errorf("session %s has no browser context", lc.meta.ID)
	}
	return ctxs[0], nil
}

// ── list / tabs / close ──────────────────────────────────────────────

// listSessions returns metadata for every session file whose browser is still
// reachable. Stale files (dead PID / refused CDP) are swept so the cap and the
// list stay accurate.
func listSessions(c *connector.Ctx) ([]sessionMeta, error) {
	dir := sessionDir(c)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read session dir: %w", err)
	}
	var out []sessionMeta
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		id := strings.TrimSuffix(e.Name(), ".json")
		meta, err := readMeta(dir, id)
		if err != nil {
			continue
		}
		if !cdpAlive(meta.CDPURL) {
			// Browser gone: sweep the stale metadata + profile dir.
			removeSession(dir, meta)
			continue
		}
		out = append(out, meta)
	}
	return out, nil
}

// ownedLiveSessions is listSessions narrowed to this instance. The cap is per
// instance, so a browser another instance opened (another profile, another
// job) never makes this one wait.
func ownedLiveSessions(c *connector.Ctx) ([]sessionMeta, error) {
	metas, err := listSessions(c)
	if err != nil {
		return nil, err
	}
	out := metas[:0]
	for _, m := range metas {
		if ownsSession(c, m.ID) {
			out = append(out, m)
		}
	}
	return out, nil
}

// evictIdleAfter is the config evict_idle_min as a duration; 0 disables
// eviction.
func evictIdleAfter(c *connector.Ctx) time.Duration {
	v := c.CfgInt("evict_idle_min")
	if v <= 0 {
		return 0
	}
	return time.Duration(v) * time.Minute
}

// evictForSlot closes this instance's sessions idle past evict_idle_min, the
// longest idle first, until one slot is free. It returns the sessions still
// alive. A session in use (idle under the threshold) is never touched, so a
// running test is not cut short; a forgotten one stops blocking the cap.
func evictForSlot(c *connector.Ctx, live []sessionMeta, cap int) []sessionMeta {
	after := evictIdleAfter(c)
	if after <= 0 {
		return live
	}
	now := sessionNow(c)
	sorted := append([]sessionMeta(nil), live...)
	sort.SliceStable(sorted, func(i, j int) bool {
		return sessionIdleFor(sorted[i], now) > sessionIdleFor(sorted[j], now)
	})
	dir := sessionDir(c)
	evicted := map[string]bool{}
	remaining := len(live)
	for _, m := range sorted {
		if remaining < cap {
			break
		}
		if sessionIdleFor(m, now) < after {
			break // sorted: nobody after this one is idle long enough either
		}
		killPID(m.PID)
		if m.UserData != "" {
			clearStaleProfileLocks(m.UserData)
		}
		removeSession(dir, m)
		evicted[m.ID] = true
		remaining--
	}
	out := make([]sessionMeta, 0, remaining)
	for _, m := range live {
		if !evicted[m.ID] {
			out = append(out, m)
		}
	}
	return out
}

// sessionList is the session_list op: this instance's live sessions plus their
// open tabs. others_live counts sessions of other instances (which have their
// own cap) for information only.
//
// Listing is NOT activity: it must never refresh a session's idle clock. The
// live-browser panel polls this op every few seconds while it is on screen,
// and when listing touched every session a browser nobody used stayed alive
// for as long as anyone had the panel open. It also sweeps, so an abandoned
// browser is reclaimed while somebody is watching.
func sessionList(c *connector.Ctx) (any, error) {
	maybeReap(c)
	metas, err := listSessions(c)
	if err != nil {
		return nil, err
	}
	now := sessionNow(c)
	sessions := make([]map[string]any, 0, len(metas))
	others := 0
	for _, m := range metas {
		if !ownsSession(c, m.ID) {
			others++
			continue
		}
		tabs := describeTabs(c, m.ID)
		row := map[string]any{
			"session_id": m.ID,
			"pid":        m.PID,
			"browser":    m.Browser,
			"created":    m.Created,
			"profile":    m.Profile,
			"tabs":       tabs,
		}
		// Surface the idle clock so a caller can decide whether to reuse this
		// session, close it, or simply wait for it to be reclaimed.
		row["idle_seconds"] = int(sessionIdleFor(m, now).Seconds())
		if t := idleTimeoutFor(c, m); t > 0 {
			remain := t - sessionIdleFor(m, now)
			if remain < 0 {
				remain = 0
			}
			row["auto_close_in_seconds"] = int(remain.Seconds())
		}
		sessions = append(sessions, row)
	}
	// max_tabs lets the UI disable "new tab" at the cap (0 = unlimited).
	return map[string]any{"sessions": sessions, "count": len(sessions), "others_live": others, "max_tabs": maxTabsPerSession(c)}, nil
}

// describeTabs lists a session's open pages (index, url, title). Best-effort:
// returns nil on any connect error rather than failing the whole list.
//
// Read over plain HTTP (/json/list), for every engine: it neither attaches a
// CDP client (Moli shares Playwright's utility world across clients, so an
// attach/detach tears down the world a running script uses) nor refreshes the
// idle clock (see sessionList). Playwright is only the fallback when the HTTP
// listing fails.
func describeTabs(c *connector.Ctx, id string) []map[string]any {
	meta, err := readMeta(sessionDir(c), id)
	if err != nil {
		return nil
	}
	if tabs := tabsOverHTTP(meta.CDPURL); tabs != nil || isMoliEngine(meta.Browser) {
		return tabs
	}
	lc, err := connectSessionNoTouch(c, id)
	if err != nil {
		return nil
	}
	defer lc.close()
	ctx, err := lc.firstContext()
	if err != nil {
		return nil
	}
	pages := ctx.Pages()
	tabs := make([]map[string]any, 0, len(pages))
	for i, p := range pages {
		title, _ := p.Title()
		tabs = append(tabs, map[string]any{"index": i, "url": p.URL(), "title": title})
	}
	return tabs
}

// cdpTarget is one row of Chrome's GET <cdp>/json — a debuggable target (a tab,
// worker, etc). We keep only page targets and expose the WebSocket debugger URL
// the live-browser panel's core-side proxy dials for screencast + input.
type cdpTarget struct {
	ID                   string `json:"id"`
	Type                 string `json:"type"`
	Title                string `json:"title"`
	URL                  string `json:"url"`
	WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
}

// sessionEndpoints returns the raw CDP connection details for a live session so
// the CORE process can proxy a DevTools WebSocket to it (screencast + input) —
// core reaches the loopback CDP port directly; the plugin only discovers it.
//
// Output: the session's cdp_url plus one entry per page target with its
// ws_debugger_url. Read straight from Chrome's GET <cdp>/json (not playwright),
// because that endpoint is the source of the per-target debugger WebSocket URLs.
// This is a maintenance/UI read — not meant for agent use — hence seeded
// AdminOnly like the other manager-backing ops.
func sessionEndpoints(c *connector.Ctx, id string) (any, error) {
	meta, err := readMeta(sessionDir(c), id)
	if err != nil {
		return nil, err
	}
	client := http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get(meta.CDPURL + "/json")
	if err != nil {
		return nil, fmt.Errorf("reach CDP endpoint for session %s: %w (the browser may have been closed; run session_close to clean up)", id, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("CDP /json returned %d for session %s", resp.StatusCode, id)
	}

	var targets []cdpTarget
	if err := json.Unmarshal(raw, &targets); err != nil {
		return nil, fmt.Errorf("decode CDP targets: %w", err)
	}

	tabs := make([]map[string]any, 0, len(targets))
	index := 0
	for _, t := range targets {
		if t.Type != "page" {
			continue // skip workers, service workers, iframes, etc.
		}
		tabs = append(tabs, map[string]any{
			"index":           index,
			"target_id":       t.ID,
			"ws_debugger_url": t.WebSocketDebuggerURL,
			"url":             t.URL,
			"title":           t.Title,
		})
		index++
	}
	return map[string]any{
		"session_id": id,
		"cdp_url":    meta.CDPURL,
		"tabs":       tabs,
		"count":      len(tabs),
	}, nil
}

// tabNew opens a new tab (optionally navigating to url) in a live session.
func tabNew(c *connector.Ctx, id, url string) (any, error) {
	lc, err := connectSession(c, id)
	if err != nil {
		return nil, err
	}
	defer lc.close()
	ctx, err := lc.firstContext()
	if err != nil {
		return nil, err
	}
	// Enforce the per-session tab cap. Default 1 (single-tab) — multi-tab is
	// opt-in via MaxTabsPerSession because each tab holds a page in RAM. 0 =
	// unlimited. Applies to both the manager UI "+" and agent (MCP) calls.
	if cap := maxTabsPerSession(c); cap > 0 && len(ctx.Pages()) >= cap {
		return nil, fmt.Errorf(
			"tab limit reached: this session already has %d/%d tab(s). Multi-tab is disabled by default to save memory (each tab keeps a live page in RAM). "+
				"To open more tabs, an operator must raise \"Max tabs per session\" on this connector's settings (config max_tabs_per_session; 0 = unlimited). "+
				"Alternatively, reuse the current tab (run with the existing tab index) or close a tab (tab_close) before opening a new one",
			len(ctx.Pages()), cap)
	}
	page, err := ctx.NewPage()
	if err != nil {
		return nil, fmt.Errorf("open tab: %w", err)
	}
	if url != "" {
		if _, err := page.Goto(url, playwright.PageGotoOptions{WaitUntil: playwright.WaitUntilStateLoad}); err != nil {
			return nil, fmt.Errorf("navigate new tab to %s: %w", url, err)
		}
	}
	return map[string]any{"session_id": id, "index": len(ctx.Pages()) - 1, "url": page.URL()}, nil
}

// tabClose closes the tab at index in a live session.
func tabClose(c *connector.Ctx, id string, index int) (any, error) {
	lc, err := connectSession(c, id)
	if err != nil {
		return nil, err
	}
	defer lc.close()
	ctx, err := lc.firstContext()
	if err != nil {
		return nil, err
	}
	pages := ctx.Pages()
	if index < 0 || index >= len(pages) {
		return nil, fmt.Errorf("tab index %d out of range (session has %d tabs)", index, len(pages))
	}
	if err := pages[index].Close(); err != nil {
		return nil, fmt.Errorf("close tab %d: %w", index, err)
	}
	return map[string]any{"session_id": id, "closed": index, "remaining": len(ctx.Pages())}, nil
}

// closeSession kills the detached browser and removes its files.
func closeSession(c *connector.Ctx, id string) (any, error) {
	dir := sessionDir(c)
	meta, err := readMeta(dir, id)
	if err != nil {
		return nil, err
	}
	killPID(meta.PID)
	removeSession(dir, meta)
	return map[string]any{"session_id": id, "closed": true}, nil
}

// ── file + process helpers ───────────────────────────────────────────

// sessionIDRE matches the ids minted by newSessionID (inst-pid-nano). Anything
// else — path separators, "..", empty — is rejected so a caller-supplied
// session_id can't traverse out of the session dir into arbitrary files.
var sessionIDRE = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

func validSessionID(id string) bool { return sessionIDRE.MatchString(id) }

func metaPath(dir, id string) string { return filepath.Join(dir, id+".json") }

func writeMeta(dir string, m sessionMeta) error {
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(metaPath(dir, m.ID), b, 0o644)
}

func readMeta(dir, id string) (sessionMeta, error) {
	var m sessionMeta
	if !validSessionID(id) {
		return m, fmt.Errorf("invalid session id %q", id)
	}
	b, err := os.ReadFile(metaPath(dir, id))
	if err != nil {
		if os.IsNotExist(err) {
			return m, fmt.Errorf("no live session %q (already closed or never opened)", id)
		}
		return m, err
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return m, fmt.Errorf("corrupt session file for %q: %w", id, err)
	}
	return m, nil
}

// removeSession deletes the metadata file and, for anonymous sessions, the
// browser's profile dir. A NAMED profile's dir is preserved so its login/cookies
// survive to the next session_open(profile=<name>) — only profile_delete removes
// it. Anonymous sessions (empty Profile) keep the original sweep behavior.
func removeSession(dir string, m sessionMeta) {
	_ = os.Remove(metaPath(dir, m.ID))
	_ = os.Remove(pointerPath(dir, m.ID))
	if m.Profile != "" {
		return // named profile: keep the user-data dir so login persists
	}
	if m.UserData != "" {
		_ = os.RemoveAll(m.UserData)
	}
}

// readDevToolsPort reads <udd>/DevToolsActivePort. Chrome writes the port it
// bound (first line) once the CDP endpoint is ready — the reliable way to learn
// the port when launched with --remote-debugging-port=0.
func readDevToolsPort(udd string, wait time.Duration) (string, bool) {
	f := filepath.Join(udd, "DevToolsActivePort")
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(f); err == nil {
			if line := strings.TrimSpace(strings.SplitN(string(b), "\n", 2)[0]); line != "" {
				return line, true
			}
		}
		time.Sleep(150 * time.Millisecond)
	}
	return "", false
}

// cdpAlive reports whether a CDP endpoint answers /json/version — the liveness
// probe used to sweep dead sessions.
// tabsOverHTTP lists a browser's pages from its /json/list endpoint, without
// attaching a CDP client. Nil on any error, like describeTabs.
func tabsOverHTTP(cdpURL string) []map[string]any {
	client := http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get(cdpURL + "/json/list")
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	var targets []struct {
		Type  string `json:"type"`
		URL   string `json:"url"`
		Title string `json:"title"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&targets); err != nil {
		return nil
	}
	tabs := make([]map[string]any, 0, len(targets))
	for _, t := range targets {
		if t.Type != "page" {
			continue
		}
		tabs = append(tabs, map[string]any{"index": len(tabs), "url": t.URL, "title": t.Title})
	}
	return tabs
}

func cdpAlive(cdpURL string) bool {
	client := http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get(cdpURL + "/json/version")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode == http.StatusOK
}
