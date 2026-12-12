package agents

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/yogasw/wick/internal/agents/capability"
	"github.com/yogasw/wick/internal/agents/gate"
	agentproject "github.com/yogasw/wick/internal/agents/project"
	"github.com/yogasw/wick/internal/agents/provider"
	"github.com/yogasw/wick/internal/agents/provider/logintty"
	"github.com/yogasw/wick/internal/appname"
	"github.com/yogasw/wick/internal/mcpconfig"
	"github.com/yogasw/wick/internal/processctl"

	// Blank-import each provider sub-package so its init() fires when
	// the agents UI module loads. Without this, capability.Lookup
	// returns (zero, false) for codex/gemini and the Test button
	// errors with "provider not registered" even though the adapter
	// code exists. Mirrors the cmd/gate/main.go pattern.
	_ "github.com/yogasw/wick/internal/agents/provider/agy"
	_ "github.com/yogasw/wick/internal/agents/provider/claude"
	_ "github.com/yogasw/wick/internal/agents/provider/codex"
	_ "github.com/yogasw/wick/internal/agents/provider/gemini"
	_ "github.com/yogasw/wick/internal/agents/provider/omp"
	_ "github.com/yogasw/wick/internal/agents/provider/opencode"
	// wick is imported (named) in handler.go for SetSecretDecryptor;
	// that import also runs its init() catalog/capability registration.

	"github.com/yogasw/wick/internal/tools/agents/view"
	"github.com/yogasw/wick/pkg/tool"
)

// providersPage renders the providers SPA thin-shell.
func providersPage(c *tool.Ctx) {
	if notReady(c) {
		return
	}
	// Not admin-only any more, but not open either: this page is the
	// provider MANAGER's surface, so the caller must manage at least one
	// instance (see provider_access.go). Everyone else never sees the
	// menu entry in the first place.
	if !requireProviderMenu(c) {
		return
	}
	c.HTML(view.ProvidersSPA(view.ProvidersSPAVM{
		Layout:   sidebarVM(c, "providers", ""),
		Base:     c.Base(),
		AssetURL: spaAssetURL("providers"),
	}))
}

// gateStatusVM converts the boot-time GateStatus + the live master
// switch + sub-policy modes into the view-model rendered by
// gateStatusCard. Note carries a one-sentence consequence summary so
// operators understand what each combination actually does at spawn
// time.
func gateStatusVM() view.GateStatusVM {
	s := GetGateStatus()
	configEnabled := masterGateEnabled()
	permMode := currentPermissionMode()
	// Permission bypass trumps the per-provider hook — spawner strips
	// the hook config when mode=bypass, so the gate cannot enforce
	// regardless of per-provider intent.
	bypass := permMode == "bypass"
	enabled := configEnabled && s.Binary != "" && !bypass
	vm := view.GateStatusVM{
		Enabled:        enabled,
		Binary:         s.Binary,
		Source:         s.Source,
		Reason:         s.Reason,
		PermissionMode: permMode,
		BypassLocked:   bypass,
	}
	switch {
	case !configEnabled:
		vm.Note = "Gate is off — permission prompts skipped, spawns run unguarded. Turn the master switch on to honour the permission policy below."
	case bypass:
		vm.Note = "Permission policy is set to bypass — spawns run unguarded so non-interactive channels (Slack/HTTP) don't hang on permission prompts. Switch to 'on' to gate per-provider hooks."
	case enabled:
		vm.Note = "Gate is on. Permission prompts route through the per-provider hook below."
	case configEnabled && s.Binary == "":
		vm.Note = "Gate is on in config but the gate binary did not resolve. Run `wick build` so the sibling sidecar or embedded fallback is available."
	default:
		vm.Note = "Gate binary not resolved — re-run `wick build` and reload."
	}
	return vm
}

// currentPermissionMode returns the active GateConfig.PermissionMode,
// defaulting to "on" when the row is empty so a fresh install enforces
// permission prompts out of the box.
func currentPermissionMode() string {
	if globalConfigs == nil {
		return "on"
	}
	v := globalConfigs.GetOwned("agents", "permission_mode")
	if v == "" {
		return "on"
	}
	return v
}

// toggleGate flips the agents.gate_enabled master switch AND
// cascades the new value into every per-provider Hooks[PreToolUse]
// flag. When turning ON, it also kicks off a background capability
// probe per provider so the UI badge reflects verified state without
// the user clicking Test on each card.
//
// Cascade semantic — single source of truth lives in the per-instance
// flag; the master toggle is a fan-out command, not a separate gate.
// Effect:
//
//   - OFF→ON: flip every instance's Hooks[PreToolUse].Enabled = true,
//     then spawn one goroutine per provider that runs the capability
//     probe and persists the result. Provider whose probe fails has
//     its Enabled flipped back to false so the spawner won't install
//     a hook that wouldn't be honored.
//
//   - ON→OFF: flip every instance's Hooks[PreToolUse].Enabled = false.
//     Capability state stays so re-enabling later doesn't lose the
//     last probe result. Spawners see Enabled=false → no hook install.
//
// Effect is immediate — next spawn reads the live per-instance flag.
func toggleGate(c *tool.Ctx) {
	if !requireAdmin(c) {
		return
	}
	if globalConfigs == nil {
		c.Error(http.StatusServiceUnavailable, "configs service not wired")
		return
	}
	// PermissionMode=bypass strips the per-provider hook config at spawn
	// time, so enabling the master switch in that state silently no-ops.
	// Refuse the toggle and tell the operator to flip permission_mode
	// back to "on" first.
	before, _ := strconv.ParseBool(globalConfigs.GetOwned("agents", "gate_enabled"))
	if !before && bypassPermissionsEnabled() {
		c.Error(http.StatusConflict, "permission_mode is set to bypass — switch it to 'on' in agents settings before turning the gate on")
		return
	}
	next := !before

	if err := globalConfigs.SetOwned(c.Context(), "agents", "gate_enabled", strconv.FormatBool(next)); err != nil {
		log.Ctx(c.Context()).Error().Msgf("toggle gate: %s", err.Error())
		c.Error(http.StatusInternalServerError, err.Error())
		return
	}

	// Cascade into every configured instance + auto-seed default rows
	// where the user hasn't created an instance yet. Iterate over the
	// supported types so a fresh install (no user-saved instances)
	// still ends up with the default <type>/<type> entries materialised.
	all, _ := provider.Load()
	for _, ins := range all {
		_ = provider.SetHookEnabled(ins.Type, ins.Name, provider.HookEventPreToolUse, next)
	}

	// Background probe per provider when turning ON. Fire-and-forget
	// goroutines: the page redirects immediately; results show up on
	// the next render as the disk-persisted capability state.
	if next {
		go runBackgroundProbeAll()
	}

	c.Redirect(c.Base()+"/providers", http.StatusSeeOther)
}

// saveGateModes writes GateConfig.PermissionMode from the gate card form.
// Constrained to a known enum; unknown values fall back to "on" so a
// malformed POST never bricks the gate into an unknown state.
//
// AskUserMode is not surfaced in the UI — the policy is controlled via
// system prompt instead. The field remains on GateConfig and respects
// whatever the config layer has stored (default "on").
func saveGateModes(c *tool.Ctx) {
	if !requireAdmin(c) {
		return
	}
	if globalConfigs == nil {
		c.Error(http.StatusServiceUnavailable, "configs service not wired")
		return
	}
	perm := strings.TrimSpace(c.Form("permission_mode"))
	if perm != "bypass" {
		perm = "on"
	}
	if err := globalConfigs.SetOwned(c.Context(), "agents", "permission_mode", perm); err != nil {
		c.Error(http.StatusInternalServerError, err.Error())
		return
	}
	c.Redirect(c.Base()+"/providers", http.StatusSeeOther)
}

// runBackgroundProbeAll spawns one capability probe per configured
// instance, persists each result, and rolls back the Enabled flag for
// providers whose probe failed. Runs detached from the request so
// the user gets the page back immediately while probes finish in 5–30s
// each. New hooks added later (SessionStart etc.) plug in here without
// changing the toggle flow.
func runBackgroundProbeAll() {
	all, err := provider.Load()
	if err != nil {
		log.Warn().Err(err).Msg("agents.gate.toggle: load providers for probe")
		return
	}
	gateBin := GetGateStatus().Binary
	if gateBin == "" {
		log.Warn().Msg("agents.gate.toggle: gate binary unresolved, skipping background probe")
		return
	}
	for _, ins := range all {
		ins := ins
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
			defer cancel()
			res := capability.HookCapabilityCheck(ctx, capability.CheckInput{
				ProviderName: string(ins.Type),
				GateBinary:   gateBin + " --probe-deny --provider=" + string(ins.Type),
			})
			provider.MergeHookCapability(ins.Type, ins.Name, provider.HookEventPreToolUse, provider.HookCapability{
				Supported: res.HookSupported,
				Verified:  res.HookVerified,
				ProbedAt:  res.HookProbedAt,
				Error:     res.HookError,
				Scope:     res.InterceptScope,
			})
			// Roll back intent if the probe failed — leaving Enabled=true
			// for a broken provider would silently disable its tooling
			// (hook installed but provider ignores the deny envelope).
			if !res.HookVerified {
				_ = provider.SetHookEnabled(ins.Type, ins.Name, provider.HookEventPreToolUse, false)
			}
		}()
	}
}

// providerDetailPage renders the providers SPA thin-shell (detail route handled client-side).
func providerDetailPage(c *tool.Ctx) {
	if notReady(c) {
		return
	}
	// Shell only; the API behind it (apiProviderDetail) enforces the
	// per-instance manage grant and marks the payload read-only for
	// non-admins.
	if !requireProviderMenu(c) {
		return
	}
	c.HTML(view.ProvidersSPA(view.ProvidersSPAVM{
		Layout:   sidebarVM(c, "providers", ""),
		Base:     c.Base(),
		AssetURL: spaAssetURL("providers"),
	}))
}

// providerEditMu serialises the page's load-modify-save of one instance.
// The detail page saves each field on its own (an env row on blur, the
// simple fields on Save), often two requests at once; each read the
// instance, changed its own field and wrote the whole instance back, so
// the slower one restored what the faster one had just changed.
var providerEditMu sync.Mutex

// saveProviderDetail saves per-provider settings from the detail page.
func saveProviderDetail(c *tool.Ctx) {
	if notReady(c) {
		return
	}
	t := provider.Type(c.PathValue("type"))
	name := c.PathValue("name")
	if !requireProviderDo(c, t, name, ownerPermConfigure) {
		return
	}
	providerEditMu.Lock()
	defer providerEditMu.Unlock()
	ins, err := provider.Find(t, name)
	if err != nil {
		c.Error(http.StatusNotFound, "provider not found")
		return
	}
	// Host settings change only for whoever may edit them, each under its
	// own permission; anyone else's save keeps the stored value whatever
	// the form carried.
	// A field the form does not carry keeps its stored value. The detail
	// page's Save sends only the simple fields; env, extra_args and models
	// are kvlists saved on their own (saveProviderConfigKey), so reading
	// their absence as "empty" wiped them on every Save.
	_ = c.R.ParseForm()
	sent := func(k string) bool { _, ok := c.R.Form[k]; return ok }
	if sent("binary") && canProviderDo(c, t, name, ownerPermBinary) {
		ins.Binary = strings.TrimSpace(c.Form("binary"))
	}
	if sent("extra_args") && canProviderDo(c, t, name, ownerPermExtraArgs) {
		ins.ExtraArgs = splitFields(c.Form("extra_args"))
	}
	if sent("env") && canProviderDo(c, t, name, ownerPermEnv) {
		ins.Env = splitLines(c.Form("env"))
	}
	// Disabled has its own toggle (a per-key save); a form without it keeps
	// the stored state instead of re-enabling the instance on every save.
	if sent("disabled") {
		ins.Disabled = c.Form("disabled") == "on"
	}
	if sent("max_concurrent") {
		ins.MaxConcurrent = parseIntForm(c.Form("max_concurrent"))
	}
	// The account dir (opencode data dir / omp profile) decides whose login
	// runs: borrowing it is auth_from by another name.
	if canProviderDo(c, t, name, ownerPermAuthFrom) {
		if msg := applyAccountForm(&ins, c); msg != "" {
			c.Error(http.StatusBadRequest, msg)
			return
		}
	}
	// omp/opencode: extra MCP servers + opencode model/hosting. Validated
	// here so a bad JSON (or a plaintext secret) never reaches the file.
	if t == provider.TypeOMP || t == provider.TypeOpencode {
		keys := []string{"extra_mcp_servers"}
		if t == provider.TypeOpencode {
			keys = append(keys, "opencode_model", "opencode_allow_hosted", "load_external_skills")
		}
		if provider.SupportsServerMode(t) {
			keys = append(keys, "server_mode", "server_idle_minutes")
		}
		if provider.SupportsAutoRetryModel(t) {
			keys = append(keys, "auto_retry_model")
		}
		keys = append(keys, "auth_from")
		for _, k := range keys {
			if _, present := c.R.Form[k]; !present {
				continue
			}
			if !canProviderDo(c, t, name, providerKeyPerm(k)) {
				continue
			}
			if err := provider.ValidateInstanceConfigKey(k, c.Form(k)); err != nil {
				c.Error(http.StatusBadRequest, err.Error())
				return
			}
			provider.ApplyInstanceConfigKey(&ins, k, c.Form(k))
		}
	}
	// The codex sandbox decides what a session may do on the host: a host
	// setting. A form that does not carry the field keeps the stored mode.
	if _, sent := c.R.Form["sandbox_mode"]; t == provider.TypeCodex && sent && canProviderDo(c, t, name, ownerPermSandbox) {
		if ins.CodexConfig == nil {
			ins.CodexConfig = &provider.CodexConfig{}
		}
		ins.CodexConfig.SandboxMode = provider.CodexSandboxMode(strings.TrimSpace(c.Form("sandbox_mode")))
	}
	// strip_tags is a plain textarea on every type: the page sends it with
	// the other simple fields, so the detail save must read it too.
	if sent("strip_tags") && canProviderDo(c, t, name, providerKeyPerm("strip_tags")) {
		provider.ApplyInstanceConfigKey(&ins, "strip_tags", c.Form("strip_tags"))
	}
	// CLI model picker (claude/codex/gemini): toggle + curated model list.
	// Empty models → the per-type seed defaults are offered. Not applicable
	// to wick (uses WickModels). The FE toggle sends "true"/"false"; models
	// is a kvlist (JSON [{id,desc}]) so it's decoded via ApplyInstanceConfigKey
	// rather than splitLines.
	if t != provider.TypeWick && canProviderDo(c, t, name, ownerPermModels) {
		if sent("model_select") {
			ms := strings.TrimSpace(c.Form("model_select"))
			ins.ModelSelect = ms == "true" || ms == "on"
		}
		if sent("models") {
			provider.ApplyInstanceConfigKey(&ins, "models", c.Form("models"))
		}
	}
	// NOTE: the general detail save intentionally does NOT touch AI-router
	// settings — this form (binary/args/env/sandbox) carries no airouter fields,
	// so running applyAIRouterForm here would reset the toggle/provider/models/
	// raw-config on every save. AI-router config has its own dedicated save
	// (saveProviderAIRouter).
	if err := provider.Save(ins); err != nil {
		c.Redirect(c.Base()+"/providers/detail/"+string(t)+"/"+name+"?error="+err.Error(), http.StatusSeeOther)
		return
	}
	c.Redirect(c.Base()+"/providers/detail/"+string(t)+"/"+name+"?flash=saved", http.StatusSeeOther)
}

// saveProviderConfigKey handles per-key AJAX saves from ConfigsTable.
// POST /providers/detail/{type}/{name}/{key}  body: value=...
func saveProviderConfigKey(c *tool.Ctx) {
	if notReady(c) {
		return
	}
	t := provider.Type(c.PathValue("type"))
	name := c.PathValue("name")
	key := c.PathValue("key")
	// Idle compact is housekeeping on the account, not its configuration:
	// whoever may reconnect the instance may also tune it.
	if !(provider.IsIdleCompactKey(key) && canManageProvider(c, t, name)) && !requireProviderDo(c, t, name, providerKeyPerm(key)) {
		return
	}
	providerEditMu.Lock()
	defer providerEditMu.Unlock()
	ins, err := provider.Find(t, name)
	if err != nil {
		c.JSON(http.StatusNotFound, map[string]string{"error": "provider not found"})
		return
	}
	if err := provider.ValidateInstanceConfigKey(key, c.Form("value")); err != nil {
		c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	provider.ApplyInstanceConfigKey(&ins, key, c.Form("value"))
	if err := provider.Save(ins); err != nil {
		c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, map[string]string{"status": "ok"})
}

// applyAIRouterForm reads the AI-router fields from a create/detail form and
// merges them into ins, encrypting the API key. Toggle absent = off. The
// selected router arrives as airouter_provider; model slots arrive as
// airouter_model_<slot> fields; which slots exist is defined by the selected
// router's SpawnHook (provider.RouterSlots).
func applyAIRouterForm(ins *provider.Instance, c *tool.Ctx) {
	ins.UseAIRouter = c.Form("use_airouter") == "on" || c.Form("use_airouter") == "true"
	if p := strings.TrimSpace(c.Form("airouter_provider")); p != "" {
		ins.AIRouterProvider = p
	}
	models := map[string]string{}
	for _, slot := range provider.RouterSlots(ins.AIRouterProvider, ins.Type) {
		if v := strings.TrimSpace(c.Form("airouter_model_" + slot.Key)); v != "" {
			models[slot.Key] = v
		}
	}
	// Assign unconditionally — an empty map is a valid "all slots cleared"
	// state. Guarding on len>0 would make cleared slots un-removable (the old
	// stored selections would stick). Safe because applyAIRouterForm only runs
	// from the dedicated AI-router save + the create form, both of which always
	// submit the current slot values.
	ins.AIRouterModels = models
	// Empty or masked placeholder = leave the stored key untouched.
	if raw := strings.TrimSpace(c.Form("airouter_api_key")); raw != "" && !strings.ContainsRune(raw, '•') {
		ins.AIRouterAPIKey = encryptSecretValue(raw)
	}
	// Raw config is free-form (not a secret) — set directly so clearing it
	// persists. Normalised to \n line endings, outer whitespace trimmed.
	ins.AIRouterRawConfig = strings.TrimSpace(strings.ReplaceAll(c.Form("airouter_raw_config"), "\r\n", "\n"))
}

// providerAIRouterSlots returns the model slots a provider type exposes under
// the given router (?router=<id>, default resolves to 9router in the BE). The
// FE renders one model picker per slot and re-fetches when the router changes.
// GET /providers/airouter/slots/{type}
func providerAIRouterSlots(c *tool.Ctx) {
	// Static per-type data the AI Router card needs; the Providers menu
	// gate is enough.
	if !requireProviderMenu(c) {
		return
	}
	routerID := strings.TrimSpace(c.Query("router"))
	slots := provider.RouterSlots(routerID, provider.Type(c.PathValue("type")))
	if slots == nil {
		slots = []provider.RouterSlot{}
	}
	c.JSON(http.StatusOK, map[string]any{"slots": slots})
}

// saveProviderAIRouter persists the AI-router settings (toggle + selected
// router + per-slot models + optional key) for one instance in a single
// request.
// POST /providers/detail/{type}/{name}/airouter
func saveProviderAIRouter(c *tool.Ctx) {
	if notReady(c) {
		return
	}
	t := provider.Type(c.PathValue("type"))
	name := c.PathValue("name")
	if !requireProviderDo(c, t, name, ownerPermAIRouter) {
		return
	}
	ins, err := provider.Find(t, name)
	if err != nil {
		c.JSON(http.StatusNotFound, map[string]string{"error": "provider not found"})
		return
	}
	rawConfig := ins.AIRouterRawConfig
	applyAIRouterForm(&ins, c)
	// The raw config is env/args injected at spawn: its own permission.
	if !canProviderDo(c, t, name, ownerPermAIRouterRawConf) {
		ins.AIRouterRawConfig = rawConfig
	}
	if err := provider.Save(ins); err != nil {
		c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, map[string]string{"status": "ok"})
}

// saveProviderOwnerPerms stores what the owner of one instance may do to
// it. Admin-only: an owner cannot widen their own permissions. The body
// is a JSON map of permission name → allowed; an unknown name refuses the
// whole request so a typo never reads as saved. Names the body leaves out
// keep their stored value.
// POST /providers/detail/{type}/{name}/owner-perms
//
// No agents-manager check: this only edits the provider config file.
func saveProviderOwnerPerms(c *tool.Ctx) {
	if !requireProviderAdmin(c) {
		return
	}
	t := provider.Type(c.PathValue("type"))
	name := c.PathValue("name")
	var req map[string]bool
	if err := c.BindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	for k := range req {
		if !isOwnerPerm(k) {
			c.JSON(http.StatusBadRequest, map[string]string{"error": "unknown owner permission " + k})
			return
		}
	}
	ins, err := findProviderInstanceFn(t, name)
	if err != nil {
		c.JSON(http.StatusNotFound, map[string]string{"error": "provider not found"})
		return
	}
	perms := make(map[string]bool, len(ins.OwnerPerms)+len(req))
	for k, v := range ins.OwnerPerms {
		if isOwnerPerm(k) {
			perms[k] = v
		}
	}
	for k, v := range req {
		perms[k] = v
	}
	ins.OwnerPerms = perms
	if err := saveProviderInstanceFn(ins); err != nil {
		c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, map[string]any{"status": "ok", "owner_perms": effectiveOwnerPerms(perms)})
}

// findProviderInstanceFn and saveProviderInstanceFn read and persist an
// instance. Vars so tests can stand in for the provider config file.
var (
	findProviderInstanceFn = provider.Find
	saveProviderInstanceFn = provider.Save
)

// encryptSecretValue wraps a plaintext secret as a wick_cenc_ token via
// the configs service. Empty / already-token / masked values pass through
// unchanged. No-op (returns the input) when the configs service is unwired.
func encryptSecretValue(v string) string {
	v = strings.TrimSpace(v)
	if v == "" || strings.ContainsRune(v, '•') || globalConfigs == nil {
		return v
	}
	enc, err := globalConfigs.EncryptSecret(v)
	if err != nil {
		return v
	}
	return enc
}

// saveProviderInstance creates or updates one named runtime instance
// from form fields. Empty BinaryPath = LookPath the canonical type
// name on PATH.
func saveProviderInstance(c *tool.Ctx) {
	if notReady(c) {
		return
	}
	isAdmin := callerIsAdmin(c)
	if !isAdmin && !canCreateProvider(c) {
		c.JSON(http.StatusForbidden, map[string]string{"error": "no access: creating a provider is limited to admins and the provider_create_tag whitelist"})
		return
	}
	t := provider.Type(strings.TrimSpace(c.Form("type")))
	name := strings.TrimSpace(c.Form("name"))
	if name == "" {
		c.Error(http.StatusBadRequest, "instance name required")
		return
	}
	_, findErr := provider.Find(t, name)
	isNew := findErr != nil
	// This endpoint replaces an existing instance wholesale; only an admin
	// may do that. A whitelisted creator adds new instances only.
	if !isNew && !isAdmin {
		c.JSON(http.StatusConflict, map[string]string{"error": "an instance with that name already exists"})
		return
	}
	// A non-admin creator becomes the owner of an instance that stores no
	// owner permissions yet, so host and login settings follow the default
	// owner permissions. Anything not allowed is dropped, leaving the
	// built-in values.
	may := func(perm string) bool { return isAdmin || ownerPermDefaults[perm] }
	ins := provider.Instance{
		Type:     t,
		Name:     name,
		Disabled: c.Form("disabled") == "on" || c.Form("disabled") == "true",
	}
	if may(ownerPermBinary) {
		ins.Binary = strings.TrimSpace(c.Form("binary"))
	}
	if may(ownerPermExtraArgs) {
		ins.ExtraArgs = splitFields(c.Form("extra_args"))
	}
	if may(ownerPermEnv) {
		ins.Env = splitLines(c.Form("env"))
	}
	if t == provider.TypeCodex && may(ownerPermSandbox) {
		ins.CodexConfig = &provider.CodexConfig{
			SandboxMode: provider.CodexSandboxMode(strings.TrimSpace(c.Form("sandbox_mode"))),
		}
	}
	if may(ownerPermAuthFrom) {
		if msg := applyAccountForm(&ins, c); msg != "" {
			c.Error(http.StatusBadRequest, msg)
			return
		}
	}
	applyAIRouterForm(&ins, c)
	if !may(ownerPermAIRouterRawConf) {
		ins.AIRouterRawConfig = ""
	}
	// A new omp/opencode instance offers every model its CLI lists; the
	// operator narrows or turns that off in Detail afterwards.
	if isNew && (t == provider.TypeOMP || t == provider.TypeOpencode) {
		ins.LiveModels = true
		if t == provider.TypeOpencode {
			if ins.OpencodeConfig == nil {
				ins.OpencodeConfig = &provider.OpencodeConfig{}
			}
			ins.OpencodeConfig.AllowHosted = true
		}
	}
	// Storage writes credential backups to a path on the host, so it
	// follows the binary permission (what touches the host).
	if mode := strings.TrimSpace(c.Form("storage_mode")); mode != "" && may(ownerPermBinary) {
		ins.Storage = &provider.StorageConfig{
			Mode:            mode,
			SyncPath:        strings.TrimSpace(c.Form("storage_path")),
			IntervalSeconds: parseIntForm(c.Form("storage_interval")),
		}
	}
	if err := provider.Save(ins); err != nil {
		log.Ctx(c.Context()).Error().Msgf("save provider %s/%s: %s", t, name, err.Error())
		c.Error(http.StatusInternalServerError, err.Error())
		return
	}
	if isNew {
		tagProviderOwner(c, t, name)
	}
	c.Redirect(c.Base()+"/providers", http.StatusSeeOther)
}

// syncProviderStorage triggers an immediate backup of one instance's
// credential files to the DB.
//
// POST /providers/{type}/{name}/sync
func syncProviderStorage(c *tool.Ctx) {
	t := provider.Type(c.PathValue("type"))
	name := c.PathValue("name")
	if !requireProviderDo(c, t, name, ownerPermStorage) {
		return
	}
	if globalSyncMgr == nil {
		c.JSON(http.StatusServiceUnavailable, map[string]string{"error": "sync manager not ready"})
		return
	}
	ins, err := provider.Find(t, name)
	if err != nil {
		c.JSON(http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	if ins.Storage == nil {
		c.JSON(http.StatusBadRequest, map[string]string{"error": "storage not configured for this instance"})
		return
	}
	ctx, cancel := context.WithTimeout(c.Context(), 30*time.Second)
	defer cancel()
	if _, _, err := globalSyncMgr.SyncOne(ctx, ins); err != nil {
		log.Ctx(c.Context()).Error().Msgf("manual sync %s/%s: %s", t, name, err.Error())
		c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, map[string]string{"status": "synced"})
}

// buildMCPStatusVM collects per-client install status for the MCP Wick card.
func buildMCPStatusVM() view.MCPStatusVM {
	cwd, _ := os.Getwd()
	name := appname.Resolve()
	blocklist := mcpBlocklist()
	clients := mcpconfig.AllClients(cwd)
	rows := make([]view.MCPClientStatusVM, 0, len(clients))
	for _, c := range clients {
		if !isDirPresent(c.Path) {
			continue
		}
		_, installed := mcpconfig.IsInstalled(c, name)
		rows = append(rows, view.MCPClientStatusVM{
			ID:          c.ID,
			Label:       c.Label,
			Detected:    true,
			Installed:   installed,
			Blocklisted: blocklist[c.ID],
			ConfigPath:  c.Path,
		})
	}
	return view.MCPStatusVM{AppName: name, Clients: rows}
}

// mcpBlocklist returns the set of client IDs the user has manually
// uninstalled. Read from agents.mcp_uninstalled_clients (comma-separated).
func mcpBlocklist() map[string]bool {
	if globalConfigs == nil {
		return nil
	}
	raw := globalConfigs.GetOwned("agents", "mcp_uninstalled_clients")
	if raw == "" {
		return nil
	}
	m := make(map[string]bool)
	for _, id := range strings.Split(raw, ",") {
		id = strings.TrimSpace(id)
		if id != "" {
			m[id] = true
		}
	}
	return m
}

// mcpAddBlocklist appends a client ID to the persistent blocklist.
func mcpAddBlocklist(ctx context.Context, clientID string) {
	if globalConfigs == nil {
		return
	}
	raw := globalConfigs.GetOwned("agents", "mcp_uninstalled_clients")
	ids := make(map[string]bool)
	for _, id := range strings.Split(raw, ",") {
		id = strings.TrimSpace(id)
		if id != "" {
			ids[id] = true
		}
	}
	ids[clientID] = true
	parts := make([]string, 0, len(ids))
	for id := range ids {
		parts = append(parts, id)
	}
	err := globalConfigs.SetOwned(ctx, "agents", "mcp_uninstalled_clients", strings.Join(parts, ","))
	if err != nil {
		log.Ctx(ctx).Error().Msgf("mcp add blocklist: %s", err.Error())
	}
}

// mcpRemoveBlocklist removes a client ID from the persistent blocklist.
func mcpRemoveBlocklist(ctx context.Context, clientID string) {
	if globalConfigs == nil {
		return
	}
	raw := globalConfigs.GetOwned("agents", "mcp_uninstalled_clients")
	var parts []string
	for _, id := range strings.Split(raw, ",") {
		id = strings.TrimSpace(id)
		if id != "" && id != clientID {
			parts = append(parts, id)
		}
	}
	_ = globalConfigs.SetOwned(ctx, "agents", "mcp_uninstalled_clients", strings.Join(parts, ","))
}

// isDirPresent returns true when the file's parent directory exists —
// same heuristic mcpconfig.Detected uses internally.
func isDirPresent(path string) bool {
	dir := path[:max(strings.LastIndexAny(path, `/\`), 0)]
	if dir == "" {
		return false
	}
	info, err := os.Stat(dir)
	return err == nil && info.IsDir()
}

// AutoInstallMCP installs wick into every detected MCP client that doesn't
// have it yet, skipping blocklisted (manually-uninstalled) clients.
// Called once at server startup; the mcp_auto_installed flag prevents
// re-runs so page renders never trigger spurious re-installs.
func AutoInstallMCP() {
	autoInstallMCP(appname.Resolve())
}

func autoInstallMCP(name string) {
	if globalConfigs == nil {
		return
	}
	cwd, err := os.Getwd()
	if err != nil {
		return
	}
	entry, err := mcpconfig.SelfEntry()
	if err != nil {
		log.Warn().Err(err).Msg("mcp auto-install: SelfEntry failed")
		return
	}
	blocklist := mcpBlocklist()
	l := log.With().Str("func", "autoInstallMCP").Logger()
	l.Debug().Interface("blocklist", blocklist).Msg("start")
	for _, c := range mcpconfig.Detected(cwd) {
		cl := l.With().Str("client", c.ID).Logger()
		if blocklist[c.ID] {
			cl.Debug().Msg("skipped: blocklisted")
			continue
		}
		_, installed := mcpconfig.IsInstalled(c, name)
		if installed {
			cl.Debug().Msg("skipped: already installed")
			continue
		}
		if err := mcpconfig.Install(c, name, entry); err != nil {
			cl.Warn().Err(err).Msg("install failed")
		} else {
			cl.Info().Str("label", c.Label).Msg("installed")
		}
	}
}

// mcpInstallClient installs wick MCP entry into one client by ID and
// removes it from the blocklist so future auto-installs can reach it.
// POST /providers/mcp/{clientID}/install
func mcpInstallClient(c *tool.Ctx) {
	if !requireAdmin(c) {
		return
	}
	clientID := c.PathValue("clientID")
	cwd, _ := os.Getwd()
	cl, ok := mcpconfig.Find(cwd, clientID)
	if !ok {
		c.JSON(http.StatusNotFound, map[string]string{"error": "unknown client " + clientID})
		return
	}
	name := appname.Resolve()
	entry, err := mcpconfig.SelfEntry()
	if err != nil {
		c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if err := mcpconfig.Install(cl, name, entry); err != nil {
		log.Ctx(c.Context()).Error().Msgf("mcp install %s: %s", clientID, err.Error())
		c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	mcpRemoveBlocklist(c.Context(), clientID)
	c.Redirect(c.Base()+"/providers", http.StatusSeeOther)
}

// mcpUninstallClient removes wick MCP entry from one client by ID and
// adds it to the blocklist so auto-install never re-installs it.
// POST /providers/mcp/{clientID}/uninstall
func mcpUninstallClient(c *tool.Ctx) {
	if !requireAdmin(c) {
		return
	}
	clientID := c.PathValue("clientID")
	cwd, _ := os.Getwd()
	cl, ok := mcpconfig.Find(cwd, clientID)
	if !ok {
		c.JSON(http.StatusNotFound, map[string]string{"error": "unknown client " + clientID})
		return
	}
	name := appname.Resolve()
	if err := mcpconfig.Uninstall(cl, name); err != nil {
		log.Ctx(c.Context()).Error().Msgf("mcp uninstall %s: %s", clientID, err.Error())
		c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	mcpAddBlocklist(c.Context(), clientID)
	c.Redirect(c.Base()+"/providers", http.StatusSeeOther)
}

func parseIntForm(s string) int {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	n, _ := strconv.Atoi(s)
	return n
}

// deleteProviderInstance removes a named instance. Removing the last
// instance for a type is allowed — the next page load auto-seeds the
// canonical default.
func deleteProviderInstance(c *tool.Ctx) {
	if notReady(c) {
		return
	}
	t := provider.Type(c.PathValue("type"))
	name := c.PathValue("name")
	if !requireProviderDo(c, t, name, ownerPermDelete) {
		return
	}
	if err := provider.Delete(t, name); err != nil {
		c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	// A later instance with the same name must start clean: no access or
	// manage tags, and no owner left over from this one.
	if globalTagsSvc != nil {
		ctx := c.Context()
		if err := globalTagsSvc.ClearToolPaths(ctx, providerAccessPath(t, name), providerManagePath(t, name)); err != nil {
			log.Ctx(ctx).Warn().Err(err).Msgf("delete provider %s/%s: clear tags", t, name)
		}
		if err := globalTagsSvc.DeleteResourceOwnerTag(ctx, providerOwnerResource(t, name)); err != nil {
			log.Ctx(ctx).Warn().Err(err).Msgf("delete provider %s/%s: owner tag", t, name)
		}
	}
	c.JSON(http.StatusOK, map[string]string{"status": "deleted"})
}

// providerOwnerResource is the resource id behind a provider instance's
// owner tag ("owner:provider:<type>/<name>").
func providerOwnerResource(t provider.Type, name string) string {
	return "provider:" + string(t) + "/" + name
}

// tagProviderOwner gives a freshly created instance an owner tag on its
// ACCESS path, the way a new connector instance gets one: only its creator
// may pick it until an admin changes its access tags. Sole owner, so a tag
// left behind by an older instance of the same name changes hands instead
// of gaining a second holder. Best effort — the instance is already saved,
// so a tag-store hiccup is logged, not surfaced.
func tagProviderOwner(c *tool.Ctx, t provider.Type, name string) {
	if globalTagsSvc == nil {
		return
	}
	if err := globalTagsSvc.SetSoleOwner(c.Context(), providerOwnerResource(t, name), providerAccessPath(t, name), actorID(c)); err != nil {
		log.Ctx(c.Context()).Warn().Err(err).Msgf("owner tag for provider %s/%s", t, name)
	}
}

// renameProviderInstance changes one instance's name and re-points
// every project default that referenced the old "type/name" key to the
// new one. Live sessions keep the old key on purpose — a session can
// outlive any single project default and there may be many; the user
// re-selects the provider manually in those sessions. The JSON response
// reports how many project defaults were migrated so the UI can tell
// the user what changed.
//
// POST /providers/{type}/{name}/rename   body: new_name=...
func renameProviderInstance(c *tool.Ctx) {
	if notReady(c) {
		return
	}
	t := provider.Type(c.PathValue("type"))
	oldName := c.PathValue("name")
	newName := strings.TrimSpace(c.Form("new_name"))
	if t == "" || oldName == "" {
		c.JSON(http.StatusBadRequest, map[string]string{"error": "type and name required"})
		return
	}
	if !requireProviderDo(c, t, oldName, ownerPermRename) {
		return
	}
	if err := provider.ValidInstanceName(newName); err != nil {
		c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	// Tags hang off the instance's paths. Move them first, in one
	// transaction, and only then rename: a rename that lost its tags would
	// leave the instance open to everyone and its owner without rights.
	tagMoves := map[string]string{
		providerAccessPath(t, oldName): providerAccessPath(t, newName),
		providerManagePath(t, oldName): providerManagePath(t, newName),
	}
	oldOwner, newOwner := providerOwnerResource(t, oldName), providerOwnerResource(t, newName)
	if globalTagsSvc != nil {
		if err := globalTagsSvc.MoveResourceTags(c.Context(), tagMoves, oldOwner, newOwner); err != nil {
			c.JSON(http.StatusInternalServerError, map[string]string{"error": "rename aborted, tags could not be moved: " + err.Error()})
			return
		}
	}
	if err := provider.Rename(t, oldName, newName); err != nil {
		if globalTagsSvc != nil {
			back := make(map[string]string, len(tagMoves))
			for from, to := range tagMoves {
				back[to] = from
			}
			if rerr := globalTagsSvc.MoveResourceTags(c.Context(), back, newOwner, oldOwner); rerr != nil {
				log.Ctx(c.Context()).Error().Err(rerr).Msgf("rename %s/%s failed and its tags could not be moved back", t, oldName)
			}
		}
		c.JSON(http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	// Migrate project defaults: old/new keys are the "type/name" form
	// stored in Meta.Defaults.Provider.
	oldKey := string(t) + "/" + oldName
	newKey := string(t) + "/" + newName
	migrated, err := agentproject.RewriteProvider(globalLayout, oldKey, newKey)
	if err != nil {
		log.Ctx(c.Context()).Warn().Err(err).Str("old", oldKey).Str("new", newKey).Msg("rename: rewrite project defaults")
	}
	c.JSON(http.StatusOK, map[string]any{
		"status":            "renamed",
		"name":              newName,
		"projects_migrated": migrated,
	})
}

// providerCatalogJSON returns the curated env + args picker entries for
// one provider type, so the detail page can offer click-to-add known
// env vars (with the right value widget per entry) instead of making the
// operator memorise variable names. Type-only — no per-instance state.
//
// GET /providers/catalog/{type}
func providerCatalogJSON(c *tool.Ctx) {
	// Static env/flag catalog for the config editor; the Providers menu
	// gate is enough.
	if !requireProviderMenu(c) {
		return
	}
	t := provider.Type(c.PathValue("type"))
	if t == "" {
		c.JSON(http.StatusBadRequest, map[string]string{"error": "type required"})
		return
	}
	c.JSON(http.StatusOK, provider.CatalogFor(t))
}

// masterGateEnabled reads agents.gate_enabled from configs. Defaults
// to false so a fresh install with no row stays in the safest state
// (no hook installation until the operator opts in).
func masterGateEnabled() bool {
	if globalConfigs == nil {
		return false
	}
	b, _ := strconv.ParseBool(globalConfigs.GetOwned("agents", "gate_enabled"))
	return b
}

// bypassPermissionsEnabled reports whether the active permission
// policy is "bypass" — i.e. spawns run unguarded. Mirrors the legacy
// `agents.bypass_permissions` flag now that it lives under
// GateConfig.PermissionMode. Used by the UI lock + the toggleGate
// pre-check.
func bypassPermissionsEnabled() bool {
	return currentPermissionMode() == "bypass"
}

// autoRescanEnabled reads agents.auto_rescan from configs. Defaults
// to true when the row is empty so first-boot users get the standard
// "stale cache → background re-probe" behaviour without ceremony.
func autoRescanEnabled() bool {
	if globalConfigs == nil {
		return true
	}
	return globalConfigs.GetOwned("agents", "auto_rescan") != "false"
}

// rescanAllProviders forces a fresh path-scan + version probe for
// every configured instance, persisting results to the cache. Used
// by the "Rescan all" button on the Providers page when the user
// just installed a new CLI and doesn't want to wait for the 24h
// auto-refresh.
func rescanAllProviders(c *tool.Ctx) {
	if !requireProviderAdmin(c) {
		return
	}
	ctx, cancel := context.WithTimeout(c.Context(), 30*time.Second)
	defer cancel()
	provider.RescanAll(ctx)
	// A rescan is the natural moment to also pull the latest model catalog
	// from GitHub — the operator explicitly asked for fresh data. Best
	// effort: a rate-limited/offline remote keeps the embedded + cached list.
	if err := provider.RefreshRemoteModels(ctx); err != nil {
		log.Ctx(ctx).Debug().Msgf("rescan: model catalog refresh skipped: %s", err.Error())
	}
	c.Redirect(c.Base()+"/providers", http.StatusSeeOther)
}

// probeProviderGate runs the end-to-end gate-honor check on one
// provider instance: spawns claude with a force-deny PreToolUse
// hook, asks it to touch a sentinel, and reports whether the file
// got created. Used by the per-card "Test gate" button so the user
// can verify their installed claude actually honors the deny
// envelope before relying on the approval modal.
//
// Only meaningful for `claude` instances today — codex/gemini have
// different (or no) hook contracts. We still run the probe for
// non-claude rows so the UI can return a "not applicable" message
// in one place.
func probeProviderGate(c *tool.Ctx) {
	if notReady(c) {
		return
	}
	if !requireAdmin(c) {
		return
	}
	t := provider.Type(c.PathValue("type"))
	name := c.PathValue("name")
	if t == "" || name == "" {
		c.JSON(http.StatusBadRequest, map[string]string{"error": "type and name required"})
		return
	}
	if t != "claude" {
		c.JSON(http.StatusOK, gate.ProbeResult{
			Supported: false,
			Reason:    "gate probe only applies to `claude` instances",
		})
		return
	}

	ctx, cancel := context.WithTimeout(c.Context(), 60*time.Second)
	defer cancel()

	statuses, err := provider.LoadCached(ctx)
	if err != nil {
		c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	var claudeBin string
	for _, st := range statuses {
		if st.Instance.Type == t && st.Instance.Name == name {
			claudeBin = st.Path
			break
		}
	}
	if claudeBin == "" {
		c.JSON(http.StatusOK, gate.ProbeResult{
			Supported: false,
			Reason:    "claude binary not resolved on PATH for this instance",
		})
		return
	}

	gateBin := GetGateStatus().Binary
	res := gate.ProbeGateSupport(ctx, claudeBin, gateBin)
	c.JSON(http.StatusOK, res)
}

// enableProviderHook runs the capability probe for one hook event,
// and IF the probe verifies, flips the user's per-instance enable
// intent so subsequent spawns install the hook config. Single-click
// "enable" UX: user clicks Enable, wick probes + persists in one go;
// on failure the intent stays off and the error surfaces inline.
//
// Path: POST /agents/providers/{type}/{name}/hooks/{event}/enable
func enableProviderHook(c *tool.Ctx) {
	if notReady(c) {
		return
	}
	if !requireProviderAdmin(c) {
		return
	}
	t, name, event, ok := parseHookParams(c)
	if !ok {
		return
	}

	// Defensive: refuse per-provider Enable while master switch is off
	// or bypass mode is on. UI hides the button in either state, so
	// reaching here means a direct curl / stale tab — surface the
	// constraint as a 409 so the caller knows what's wrong.
	if bypassPermissionsEnabled() {
		c.JSON(http.StatusConflict, map[string]string{
			"error": "bypass permissions is on — disable it in agents settings before enabling per-provider gates",
		})
		return
	}
	if !masterGateEnabled() {
		c.JSON(http.StatusConflict, map[string]string{
			"error": "master gate is off — turn the global Command Gate on before enabling individual providers",
		})
		return
	}

	res, hookCap := runCapabilityProbe(c, t)

	// Persist capability snapshot regardless of outcome — UI badge
	// reflects the probe state even when the user can't enable yet.
	provider.MergeHookCapability(t, name, event, hookCap)

	// Only flip the user's intent when the probe verified. A failed
	// probe leaves intent off so a half-broken setup doesn't silently
	// gate every future spawn.
	if res.HookVerified {
		if err := provider.SetHookEnabled(t, name, event, true); err != nil {
			c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
	}

	c.JSON(http.StatusOK, map[string]any{
		"enabled":   res.HookVerified, // true iff probe passed AND intent persisted
		"verified":  res.HookVerified,
		"supported": res.HookSupported,
		"probed_at": res.HookProbedAt.Format(time.RFC3339),
		"error":     res.HookError,
		"scope":     res.InterceptScope,
		"event":     event,
	})
}

// disableProviderHook flips the user's per-instance enable intent off
// for one hook event. Does NOT re-probe — capability state untouched.
//
// Path: POST /agents/providers/{type}/{name}/hooks/{event}/disable
func disableProviderHook(c *tool.Ctx) {
	if notReady(c) {
		return
	}
	if !requireProviderAdmin(c) {
		return
	}
	t, name, event, ok := parseHookParams(c)
	if !ok {
		return
	}
	if err := provider.SetHookEnabled(t, name, event, false); err != nil {
		c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, map[string]any{"enabled": false, "event": event})
}

// parseHookParams extracts and defaults the {type, name, event} path
// params shared by all hook-capability handlers. Sends a 400 to the
// client and returns ok=false when required params are missing.
func parseHookParams(c *tool.Ctx) (t provider.Type, name, event string, ok bool) {
	t = provider.Type(c.PathValue("type"))
	name = c.PathValue("name")
	event = c.PathValue("event")
	if event == "" {
		event = provider.HookEventPreToolUse
	}
	if t == "" || name == "" {
		c.JSON(http.StatusBadRequest, map[string]string{"error": "type and name required"})
		return "", "", "", false
	}
	return t, name, event, true
}

// runCapabilityProbe is the shared probe path used by both /check and
// /enable. Returns the raw probe result plus a provider.HookCapability
// ready to feed into MergeHookCapability.
func runCapabilityProbe(c *tool.Ctx, t provider.Type) (capability.CheckResult, provider.HookCapability) {
	gateBin := GetGateStatus().Binary
	res := capability.CheckResult{}
	if gateBin != "" {
		ctx, cancel := context.WithTimeout(c.Context(), 60*time.Second)
		defer cancel()
		res = capability.HookCapabilityCheck(ctx, capability.CheckInput{
			ProviderName: string(t),
			GateBinary:   gateBin + " --probe-deny --provider=" + string(t),
		})
	} else {
		res.HookError = "gate binary not resolved — run `wick build`"
	}
	return res, provider.HookCapability{
		Supported: res.HookSupported,
		Verified:  res.HookVerified,
		ProbedAt:  res.HookProbedAt,
		Error:     res.HookError,
		Scope:     res.InterceptScope,
	}
}

// checkProviderHook runs the capability probe for one hook event on
// one provider instance. The handler is provider-agnostic — it looks
// up the registered Writer + Prober for the named provider, spawns
// the binary in a throwaway workspace with a force-deny hook, and
// reports whether the deny envelope was honored.
//
// Path: POST /agents/providers/{type}/{name}/hooks/{event}/check
//
// The result is merged into the persisted ProviderStatus so the next
// page render reflects the verified state without re-probing. Empty
// event defaults to PreToolUse (the command gate). The merge keeps
// version/path fields intact — see provider.MergeHookCapability.
// Unlike /enable, this handler does NOT change the user's intent
// flag — it's a pure "did we verify the deny?" probe.
func checkProviderHook(c *tool.Ctx) {
	if notReady(c) {
		return
	}
	if !requireAdmin(c) {
		return
	}
	t, name, event, ok := parseHookParams(c)
	if !ok {
		return
	}

	res, hookCap := runCapabilityProbe(c, t)
	provider.MergeHookCapability(t, name, event, hookCap)

	c.JSON(http.StatusOK, map[string]any{
		"supported": res.HookSupported,
		"verified":  res.HookVerified,
		"probed_at": res.HookProbedAt.Format(time.RFC3339),
		"error":     res.HookError,
		"scope":     res.InterceptScope,
		"event":     event,
	})
}

// rescanOneProvider re-probes a single instance. Used by the per-card
// Rescan button so the user can refresh just the row they care about.
func rescanOneProvider(c *tool.Ctx) {
	t := provider.Type(c.PathValue("type"))
	name := c.PathValue("name")
	if !requireProviderDo(c, t, name, ownerPermRescan) {
		return
	}
	if t == "" || name == "" {
		c.Error(http.StatusBadRequest, "type and name required")
		return
	}
	ctx, cancel := context.WithTimeout(c.Context(), 15*time.Second)
	defer cancel()
	provider.RescanOne(ctx, t, name)
	c.Redirect(c.Base()+"/providers", http.StatusSeeOther)
}

// toggleAutoRescan flips agents.auto_rescan in configs. When off, the
// background staleness re-probe stops; user must hit Rescan manually.
func toggleAutoRescan(c *tool.Ctx) {
	if !requireAdmin(c) {
		return
	}
	if globalConfigs == nil {
		c.Error(http.StatusServiceUnavailable, "configs service not wired")
		return
	}
	before, _ := strconv.ParseBool(globalConfigs.GetOwned("agents", "auto_rescan"))
	next := strconv.FormatBool(!before)
	if err := globalConfigs.SetOwned(c.Context(), "agents", "auto_rescan", next); err != nil {
		log.Ctx(c.Context()).Error().Msgf("toggle auto-rescan: %s", err.Error())
		c.Error(http.StatusInternalServerError, err.Error())
		return
	}
	c.Redirect(c.Base()+"/providers", http.StatusSeeOther)
}

// spawnsPerPage is the page size for the Recent Spawns table, shared by
// the list page and provider detail so both paginate identically.
const spawnsPerPage = 10

// matchesSpawnQuery reports whether a spawn matches a lowercased search
// query over its first message / session / pid / status.
func matchesSpawnQuery(s provider.SpawnLogFile, q string) bool {
	if q == "" {
		return true
	}
	status := s.ExitReason
	if status == "" {
		status = "running"
	}
	return strings.Contains(strings.ToLower(s.FirstUserMessage), q) ||
		strings.Contains(strings.ToLower(s.SessionID), q) ||
		strings.Contains(strconv.Itoa(s.PID), q) ||
		strings.Contains(strings.ToLower(status), q)
}

// apiSessionsList is the source for the per-session Recent Spawns list.
// Spawns are grouped by session id; each session collapses to its latest
// spawn's state (status, time, first message) plus a spawn count. Query:
// type/name scope to a provider, q searches, page paginates (spawnsPerPage).
func apiSessionsList(c *tool.Ctx) {
	pType := c.Query("type")
	pName := c.Query("name")
	// A provider's owner may list its sessions, scoped to that instance
	// and without the first message (someone else's prompt). Opening a
	// session or spawn stays admin-only.
	isAdmin := callerIsAdmin(c)
	if !isAdmin {
		if pType == "" || pName == "" {
			c.JSON(http.StatusForbidden, map[string]string{"error": "admin only"})
			return
		}
		if !requireProviderDo(c, provider.Type(pType), pName, ownerPermSessions) {
			return
		}
	}
	if globalSpawnLog == nil {
		c.JSON(http.StatusOK, SessionsListResponse{Sessions: []SessionSummaryDTO{}, Page: 1})
		return
	}
	q := strings.ToLower(strings.TrimSpace(c.Query("q")))
	if !isAdmin {
		q = "" // searching would probe message text the viewer cannot see
	}
	page := 1
	if v := c.Query("page"); v != "" {
		if n := parseInt(v); n > 0 {
			page = n
		}
	}

	raw, _ := globalSpawnLog.List(pType, pName, "")
	all := normalizeSpawnStatus(raw)

	// Group by session, preserving newest-first order (List already sorts
	// desc by StartedAt). The first spawn seen per session is its newest,
	// so it defines the collapsed row; later ones just bump the count.
	order := make([]string, 0)
	byID := make(map[string]*SessionSummaryDTO)
	for i := range all {
		s := all[i]
		// A session matches the search if ANY of its spawns match, so the
		// group isn't hidden just because the newest spawn's message differs.
		sum, ok := byID[s.SessionID]
		if !ok {
			sum = &SessionSummaryDTO{
				SessionID:    s.SessionID,
				ProviderType: s.ProviderType,
				ProviderName: s.ProviderName,
				LastStatus:   s.ExitReason,
				LastStarted:  s.StartedAt.UTC().Format(time.RFC3339),
				FirstMessage: s.FirstUserMessage,
				Origin:       s.Origin,
			}
			if !isAdmin {
				sum.FirstMessage = ""
			}
			byID[s.SessionID] = sum
			order = append(order, s.SessionID)
		}
		sum.SpawnCount++
	}

	// Filter groups by query (match if the session id / newest message /
	// status matches, or any spawn matched — checked via the group fields
	// plus a per-spawn scan for message/pid).
	sessions := make([]SessionSummaryDTO, 0, len(order))
	for _, id := range order {
		sum := byID[id]
		if q != "" && !sessionMatchesQuery(all, id, q) {
			continue
		}
		sessions = append(sessions, *sum)
	}

	total := len(sessions)
	start := (page - 1) * spawnsPerPage
	if start > total {
		start = total
	}
	end := start + spawnsPerPage
	if end > total {
		end = total
	}
	c.JSON(http.StatusOK, SessionsListResponse{
		Sessions: sessions[start:end],
		Page:     page,
		HasNext:  end < total,
		Total:    total,
	})
}

// sessionMatchesQuery reports whether any spawn of session id matches q.
func sessionMatchesQuery(all []provider.SpawnLogFile, id, q string) bool {
	if strings.Contains(strings.ToLower(id), q) {
		return true
	}
	for i := range all {
		if all[i].SessionID == id && matchesSpawnQuery(all[i], q) {
			return true
		}
	}
	return false
}

// apiSessionSpawns returns every spawn of one session, newest first — the
// session detail page. SpawnLogger.List's third arg filters by session id.
func apiSessionSpawns(c *tool.Ctx) {
	if !requireAdmin(c) {
		return
	}
	id := c.PathValue("id")
	if id == "" {
		c.Error(http.StatusBadRequest, "session id required")
		return
	}
	resp := SessionSpawnsResponse{SessionID: id, Spawns: []SpawnLogFileDTO{}}
	if globalSpawnLog != nil {
		raw, _ := globalSpawnLog.List("", "", id)
		all := normalizeSpawnStatus(raw)
		resp.Spawns = spawnLogFileDTOs(all)
		if len(all) > 0 {
			resp.ProviderType = all[0].ProviderType
			resp.ProviderName = all[0].ProviderName
		}
	}
	c.JSON(http.StatusOK, resp)
}

// apiSpawnsList is the single source for the Recent Spawns table. Query:
//
//	type, name  scope to one provider instance (both empty = all providers)
//	q           case-insensitive search over first message / session / pid / status
//	page        1-based; page size is spawnsPerPage
//
// Search + pagination are server-side so the list page and a provider
// detail page share one contract and one FE component.
func apiSpawnsList(c *tool.Ctx) {
	if !requireAdmin(c) {
		return
	}
	if globalSpawnLog == nil {
		c.JSON(http.StatusOK, SpawnsListResponse{Spawns: []SpawnLogFileDTO{}, Page: 1})
		return
	}
	pType := c.Query("type")
	pName := c.Query("name")
	q := strings.ToLower(strings.TrimSpace(c.Query("q")))
	page := 1
	if v := c.Query("page"); v != "" {
		if n := parseInt(v); n > 0 {
			page = n
		}
	}

	raw, _ := globalSpawnLog.List(pType, pName, "")
	all := normalizeSpawnStatus(raw)

	// Text filter (server-side) — same fields the FE used to match on.
	if q != "" {
		filtered := all[:0]
		for _, s := range all {
			if matchesSpawnQuery(s, q) {
				filtered = append(filtered, s)
			}
		}
		all = filtered
	}

	total := len(all)
	start := (page - 1) * spawnsPerPage
	if start > total {
		start = total
	}
	end := start + spawnsPerPage
	if end > total {
		end = total
	}
	c.JSON(http.StatusOK, SpawnsListResponse{
		Spawns:  spawnLogFileDTOs(all[start:end]),
		Page:    page,
		HasNext: end < total,
		Total:   total,
	})
}

// apiSpawnDetail returns the JSON detail for one spawn log: metadata, the full
// event timeline, a session-deleted flag, and the MASKED reproduce variants.
// Real secrets are only served by the separate reveal endpoint.
func apiSpawnDetail(c *tool.Ctx) {
	if !requireAdmin(c) {
		return
	}
	meta, ok := findSpawnFile(c, c.PathValue("file"))
	if !ok {
		return
	}
	events, err := globalSpawnLog.Read(meta.Path)
	if err != nil {
		c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	sessionDeleted := false
	if meta.SessionID != "" {
		if _, ok := globalMgr.Registry().Session(meta.SessionID); !ok {
			sessionDeleted = true
		}
	}
	eventDTOs := make([]SpawnEventDTO, 0, len(events))
	// endedAt is the exit-event time (clean end); zero when none recorded.
	// lastAt tracks the newest event so we can date an unclean death.
	var endedAt, lastAt time.Time
	haveExit := false
	for _, ev := range events {
		if ev.Type == "exit" {
			endedAt = ev.At
			haveExit = true
		}
		if ev.At.After(lastAt) {
			lastAt = ev.At
		}
		eventDTOs = append(eventDTOs, spawnEventDTO(ev))
	}
	// Unclean = no exit event but the process is gone (crash / OS-kill). Use
	// the last event's time as a best-effort end so the window isn't a
	// misleading "running". A running PID with no exit is genuinely running.
	unclean := false
	if !haveExit && meta.PID > 0 && !processctl.ProcessAlive(meta.PID) {
		unclean = true
		endedAt = lastAt // best-effort; may be zero if the file had no events
	}
	c.JSON(http.StatusOK, SpawnDetailResponse{
		File:           spawnLogFileDTO(meta),
		Events:         eventDTOs,
		SessionDeleted: sessionDeleted,
		// Rendered WITHOUT the prompt: that is the command as the spawn
		// ran it, and the Prompt control re-renders through apiSpawnRepro
		// when the operator wants one folded in.
		Repro:           view.BuildReproVariants(meta.ProviderType, meta.Binary, meta.Argv, meta.Env, ""),
		HasResume:       view.HasResumeArgv(meta.ProviderType, meta.Argv),
		PromptSupported: view.PromptSupported(meta.ProviderType),
		WickPrompt:      spawnPrompt(meta),
		Logs:            spawnLogsDTO(meta.Path, meta.StartedAt, endedAt, unclean),
	})
}

// findSpawnFile validates the filename param and resolves it to a spawn log
// file. On any failure it writes the HTTP error/404 and returns ok=false.
func findSpawnFile(c *tool.Ctx, name string) (provider.SpawnLogFile, bool) {
	if globalSpawnLog == nil {
		c.Error(http.StatusServiceUnavailable, "spawn logger not ready")
		return provider.SpawnLogFile{}, false
	}
	if name == "" || strings.ContainsAny(name, `/\`) || strings.Contains(name, "..") {
		c.Error(http.StatusBadRequest, "invalid spawn log filename")
		return provider.SpawnLogFile{}, false
	}
	all, err := globalSpawnLog.List("", "", "")
	if err != nil {
		c.Error(http.StatusInternalServerError, err.Error())
		return provider.SpawnLogFile{}, false
	}
	for _, f := range all {
		if filenameOf(f.Path) == name {
			return f, true
		}
	}
	c.NotFound()
	return provider.SpawnLogFile{}, false
}

// providerSpawnReveal returns the reproduce commands with UNMASKED secret env
// values, resolved live from config. Admin-gated (same as the detail page) —
// this is the only place the real secrets leave the server, and only on an
// explicit request, never embedded in the spawn-log page HTML.
func providerSpawnReveal(c *tool.Ctx) {
	if !requireAdmin(c) {
		return
	}
	meta, ok := findSpawnFile(c, c.PathValue("file"))
	if !ok {
		return
	}
	env := provider.UnmaskSpawnEnv(provider.Type(meta.ProviderType), meta.ProviderName, meta.Env)
	c.JSON(http.StatusOK, view.BuildReproVariants(meta.ProviderType, meta.Binary, meta.Argv, env, ""))
}

// spawnPrompt resolves the message this spawn was started to answer, for the
// Prompt=Wick option. The spawn log only keeps a 10-word preview
// (first_user_message) for the Recent Spawns table — feeding that to a CLI
// would reproduce a truncated turn — so the text comes from the session's
// conversation.jsonl, which holds what the user actually sent. The user turn
// nearest the spawn's start is the one that caused it: wick appends the turn
// and spawns for it in the same moment. Falls back to the preview when the
// conversation is gone (deleted session) or has no user turn.
func spawnPrompt(meta provider.SpawnLogFile) string {
	if meta.SessionID == "" {
		return meta.FirstUserMessage
	}
	turns, err := loadConversation(globalLayout, meta.SessionID)
	if err != nil {
		return meta.FirstUserMessage
	}
	best, bestDiff := "", time.Duration(0)
	for _, t := range turns {
		if t.Role != "user" || t.Text == "" {
			continue
		}
		d := t.Timestamp.Sub(meta.StartedAt)
		if d < 0 {
			d = -d
		}
		if best == "" || d < bestDiff {
			best, bestDiff = t.Text, d
		}
	}
	if best == "" {
		return meta.FirstUserMessage
	}
	return best
}

// apiSpawnRepro re-renders the reproduce variants with a prompt folded in —
// the message wick sent, or one the operator typed. It exists because the
// logged argv alone reproduces a SILENT process: wick hands claude/gemini the
// prompt over the stdin pipe (provider.Agent.Send), so a copied command with
// no stdin sits there with nothing to do — and with --resume, claude reports
// "No deferred tool marker found in the resumed session".
//
// POST (not GET) so a multi-KB prompt travels in a body. Admin-gated like the
// reveal endpoint it can stand in for: env "live" unmasks real secrets.
func apiSpawnRepro(c *tool.Ctx) {
	if !requireAdmin(c) {
		return
	}
	meta, ok := findSpawnFile(c, c.PathValue("file"))
	if !ok {
		return
	}
	var req SpawnReproRequest
	if err := c.BindJSON(&req); err != nil {
		c.Error(http.StatusBadRequest, "invalid body: "+err.Error())
		return
	}
	env := meta.Env
	if req.Env == "live" {
		env = provider.UnmaskSpawnEnv(provider.Type(meta.ProviderType), meta.ProviderName, meta.Env)
	}
	c.JSON(http.StatusOK, view.BuildReproVariants(meta.ProviderType, meta.Binary, meta.Argv, env, req.Prompt))
}

// poolMaxConcurrent surfaces the live MaxConcurrent slot count. The
// pool keeps it private; we read through PoolConfig accessors that
// the pool exposes for tests + UI.
func poolMaxConcurrent() int {
	if globalPool == nil {
		return 0
	}
	return globalPool.MaxConcurrent()
}

// activePerProvider counts running spawns (no exit event) per "type/name".
// normalizeSpawnStatus fixes stale "running" entries in spawnlog:
// if ExitReason=="" but PID is dead → mark as "unclean" so UI shows
// correct status instead of "running" for crashed/restarted processes.
func normalizeSpawnStatus(spawns []provider.SpawnLogFile) []provider.SpawnLogFile {
	for i := range spawns {
		if spawns[i].ExitReason == "" && spawns[i].PID > 0 {
			if !processctl.ProcessAlive(spawns[i].PID) {
				spawns[i].ExitReason = "unclean"
			}
		}
	}
	return spawns
}

// providerCapacities returns used + effective-max per "type/name" so the
// provider cards show "<used> / <provider cap>" (not the global cap).
// Effective max = the per-instance MaxConcurrent (0 → shown as global cap,
// since an unlimited provider is bounded only by global). Source of truth
// is the pool's capacity calc, so UI and spawn gate agree.
func providerCapacities() map[string]view.ProviderCapVM {
	out := map[string]view.ProviderCapVM{}
	if globalPool == nil {
		return out
	}
	globalMax := globalPool.MaxConcurrent()
	instances, _ := provider.Load()
	for _, ins := range instances {
		cap := globalPool.ProviderCapacity(string(ins.Type), ins.Name)
		// Effective finite cap: provider's own if set, else the global cap.
		// Unlimited only when BOTH provider and global are 0 — nothing
		// bounds it to a finite number.
		max := cap.Max
		if max <= 0 {
			max = globalMax
		}
		out[string(ins.Type)+"/"+ins.Name] = view.ProviderCapVM{
			Used:      cap.Used,
			Max:       max,
			Unlimited: cap.Max <= 0 && globalMax <= 0,
		}
	}
	return out
}

func liveProcessesVM() []view.LiveProcessVM {
	if globalPool == nil {
		return nil
	}
	entries := globalPool.ActiveSnapshot()
	out := make([]view.LiveProcessVM, 0, len(entries))
	for _, e := range entries {
		out = append(out, view.LiveProcessVM{
			SessionID: e.SessionID,
			AgentName: e.AgentName,
			PID:       e.PID,
			Lifecycle: e.Lifecycle,
			Substate:  e.Substate,
		})
	}
	return out
}

// providerChoicesFor is providerChoicesCached narrowed to the instances
// THIS caller may choose.
//
// This is where the access tags actually bite: the project defaults
// dropdown, the new-session composer, the channel provider field and the
// agent-profile picker all read their options from here (one endpoint,
// several SPAs), so tagging an instance removes it from every one of
// those lists at once. The workflow editor's provider list comes from the
// workflow catalog instead, which applies the same rule through
// workflowProviderChoices (and the run itself re-checks the OWNER via
// workflowProviderAccess). Untagged instances stay offered to
// everyone, which is the default every install starts with.
//
// It is NOT the Providers menu — that one is manage-only.
func providerChoicesFor(c *tool.Ctx) []view.ProviderChoiceVM {
	return visibleProviders(c, providerChoicesCached(c.Context()), func(p view.ProviderChoiceVM) (provider.Type, string) {
		return provider.Type(p.Type), p.Name
	})
}

// providerChoicesCached reads provider status from the persistent cache
// (no subprocess probe). Used by pages that only need the provider list
// for a form dropdown — accuracy of version/path is not critical there.
func providerChoicesCached(ctx context.Context) []view.ProviderChoiceVM {
	statuses, err := provider.LoadCached(ctx)
	if err != nil {
		return nil
	}
	out := make([]view.ProviderChoiceVM, 0, len(statuses))
	for _, st := range statuses {
		if st.Instance.Disabled || clearlyNotConnected(st.Instance) {
			continue
		}
		vm := view.ProviderChoiceVM{
			Type:         string(st.Instance.Type),
			Name:         st.Instance.Name,
			Version:      st.Version,
			Ready:        st.PathFound || st.Instance.Type.InProcess(),
			UsesAIRouter: st.Instance.UseAIRouter,
			Models:       modelChoicesForList(st.Instance),
		}
		if rows, at, src := liveModelChoices(ctx, st.Instance); rows != nil {
			vm.Models, vm.ModelsAt, vm.ModelsSource = rows, at, src
		}
		out = append(out, vm)
	}
	return out
}

// clearlyNotConnected is an instance the pickers hide: a CLI whose login
// is read from local files (no subprocess, so it is cheap here) and that
// reads as definitely signed out, with no API key or router to fall back
// on. An unreadable login (Unknown) stays listed.
func clearlyNotConnected(ins provider.Instance) bool {
	switch ins.Type {
	case provider.TypeClaude, provider.TypeCodex, provider.TypeGemini, provider.TypeAgy:
	default:
		return false
	}
	if ins.UseAIRouter {
		return false
	}
	env := provider.AccountEnv(ins)
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		if strings.HasSuffix(k, "API_KEY") && v != "" {
			return false
		}
	}
	acc := logintty.ReadAccount(ins.Type, env)
	return !acc.Connected && !acc.Unknown
}

// liveModelChoices is an omp/opencode instance's grouped first level (the
// rows the drill-in endpoint returns: provider → account → model), so the
// picker opens on its final shape instead of a flat list swapped a moment
// later. It only ever returns rows built earlier: building them can read
// omp's account pool (`omp usage`, up to 45s on a cold cache), and this
// feeds every provider list. A miss starts that build in the background —
// the next list has it — and returns nil (the flat list stays).
func liveModelChoices(_ context.Context, ins provider.Instance) ([]view.ModelChoiceVM, time.Time, string) {
	if !provider.LiveModelsEnabled(ins) || !ins.ModelSelect {
		return nil, time.Time{}, ""
	}
	sets, grouped := provider.ModelSetsFor(ins.Type)
	at, src := provider.CLIModelsInfo(ins)
	if !grouped || at.IsZero() {
		return nil, time.Time{}, ""
	}
	key := string(ins.Type) + "/" + ins.Name
	liveRowsMu.Lock()
	e, ok := liveRowsCache[key]
	stale := !ok || !e.listAt.Equal(at) || time.Since(e.builtAt) > liveRowsTTL
	building := liveRowsBuilding[key]
	if stale && !building {
		liveRowsBuilding[key] = true
	}
	liveRowsMu.Unlock()
	if stale && !building {
		go buildLiveRows(sets, ins, key, at)
	}
	// Rows built from an older list (a Refresh since) would show models that
	// may be gone under the new list's stamp: the flat list, which is the
	// new one, until the rebuild lands. Past the TTL alone the list is the
	// same, so the rows still describe it.
	if !ok || len(e.rows) <= 1 || !e.listAt.Equal(at) {
		return nil, time.Time{}, ""
	}
	return e.rows, at, src
}

// buildLiveRows computes ins's first level for liveModelChoices.
func buildLiveRows(sets provider.ModelSets, ins provider.Instance, key string, listAt time.Time) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	rows, err := sets.Sets(ctx, ins)
	liveRowsMu.Lock()
	defer liveRowsMu.Unlock()
	delete(liveRowsBuilding, key)
	if err != nil {
		return
	}
	out := make([]view.ModelChoiceVM, 0, len(rows))
	for _, m := range rows {
		out = append(out, view.ModelChoiceVM{ID: m.ID, Label: m.Label, Default: m.Default, Desc: m.Desc, Live: m.Live, Caps: m.Caps})
	}
	liveRowsCache[key] = liveRowsEntry{rows: out, listAt: listAt, builtAt: time.Now()}
}

type liveRowsEntry struct {
	rows    []view.ModelChoiceVM
	listAt  time.Time // the cached list they were built from
	builtAt time.Time
}

var (
	liveRowsMu       sync.Mutex
	liveRowsCache    = map[string]liveRowsEntry{}
	liveRowsBuilding = map[string]bool{}
)

// liveRowsTTL bounds how long the account part (labels, counts) is reused.
const liveRowsTTL = 5 * time.Minute

// modelChoicesForList is the top-level provider-list variant: it collapses a
// single-model instance to nil so the picker shows no needless drill arrow
// (one model = auto-selected). The explicit drill-in endpoint uses
// modelChoicesFor directly, which returns even a single model so it's still
// visible/pickable there.
func modelChoicesForList(ins provider.Instance) []view.ModelChoiceVM {
	out := modelChoicesFor(ins)
	if len(out) <= 1 {
		return nil
	}
	return out
}

// modelChoicesFor lists an instance's selectable models for the composer's
// 3rd picker level. wick uses its custom-model registry; CLI providers
// (claude/codex/gemini) use the per-instance model picker (EffectiveModels:
// curated Models, else the per-type seed) when ModelSelect is on. Returns
// nil when there's nothing worth a picker (0-1 entries) so the composer
// stays flat — the level only appears when there's a real choice.
func modelChoicesFor(ins provider.Instance) []view.ModelChoiceVM {
	var out []view.ModelChoiceVM
	if ins.Type == provider.TypeWick {
		for _, m := range ins.WickModels {
			if m.Disabled {
				continue
			}
			label := m.Label
			if label == "" {
				// A live set has no single model id; use a generic name (the
				// filter query is never surfaced to the UI).
				if m.LiveSet {
					label = "Live model set"
				} else {
					label = m.Model
				}
			}
			// A live set stays ONE expandable row here (Live=true); the picker
			// drills into it (a 4th level) by this row's ID — the filter query
			// stays server-side, never sent to the UI.
			out = append(out, view.ModelChoiceVM{ID: m.ID, Label: label, Default: m.Default, Live: m.LiveSet})
		}
		sort.SliceStable(out, func(i, j int) bool { return out[i].Default && !out[j].Default })
	} else {
		// CLI provider: the alias is both the id (passed to --model) and the
		// label; Desc comes from the seed. First entry is the default.
		for i, m := range ins.EffectiveModels() {
			out = append(out, view.ModelChoiceVM{ID: m.ID, Label: m.ID, Default: i == 0, Desc: m.Desc})
		}
	}
	// Return the full list — even a single model. The explicit drill-in
	// endpoint (providerOptionModelsJSON) must show it so the user can still
	// see/pick the one model; the top-level provider list applies its own
	// ">1 -> show the arrow" gate itself (see modelChoicesForList).
	return out
}

func supportedTypeKeys() []string {
	out := make([]string, 0, len(provider.SupportedTypes()))
	for _, t := range provider.SupportedTypes() {
		out = append(out, string(t))
	}
	return out
}

func splitFields(s string) []string {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	return strings.Fields(s)
}

func splitLines(s string) []string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	out := make([]string, 0)
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		out = append(out, line)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func filenameOf(p string) string {
	if i := strings.LastIndexAny(p, `/\`); i >= 0 {
		return p[i+1:]
	}
	return p
}

// applyAccountForm reads the optional account-store override for omp
// (`omp_profile`) and opencode (`opencode_data_dir`). Absent/empty = keep
// what the instance has (or the default for a new one) — the store is
// pinned at first save and must not silently follow a rename. Returns a
// user-facing error message, "" when fine.
func applyAccountForm(ins *provider.Instance, c *tool.Ctx) string {
	switch ins.Type {
	case provider.TypeOMP:
		if p := strings.TrimSpace(c.Form("omp_profile")); p != "" {
			if !provider.ValidOMPProfile(p) {
				return "omp profile must match ^[a-z0-9][a-z0-9._-]{0,63}$"
			}
			ins.OMPConfig = &provider.OMPConfig{Profile: p}
		}
	case provider.TypeOpencode:
		if d := strings.TrimSpace(c.Form("opencode_data_dir")); d != "" {
			if !filepath.IsAbs(d) {
				return "opencode data dir must be an absolute path"
			}
			// Only the data dir: Model / AllowHosted stay as saved.
			if ins.OpencodeConfig == nil {
				ins.OpencodeConfig = &provider.OpencodeConfig{}
			}
			ins.OpencodeConfig.DataDir = d
		}
	}
	return ""
}
