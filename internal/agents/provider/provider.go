// Package runtime owns the per-AI-CLI runtime layer for agents:
//
//   - the supported-type list (claude / codex / gemini)
//   - per-instance config (named profile, binary override, extra args,
//     extra env) read from userconfig
//   - PATH detect + `--version` probes
//   - spawn-log files used by the Backends UI page
//
// "runtime" = how a single AI CLI invocation is configured + observed.
// A user can have multiple instances of the same type ("claude/work"
// + "claude/personal") so this package returns lists, not singletons.
//
// Why not in `agent/`: `agent/` drives one subprocess (stdin/stdout
// loop, idle timer). This package answers "which binary, with what
// flags + env, and is it healthy?" — orthogonal concerns kept apart
// so `agent/` stays CLI-agnostic.
package provider

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog/log"
	"golang.org/x/sync/singleflight"

	"github.com/yogasw/wick/internal/agents/provider/managedbin"
	"github.com/yogasw/wick/internal/userconfig"
	"github.com/yogasw/wick/pkg/safeexec"
)

// Type is the AI CLI kind. Adding a new type = add a constant here +
// teach Spawn how to wire its argv + auto-seed on bootstrap.
type Type string

const (
	TypeClaude Type = "claude"
	TypeCodex  Type = "codex"
	TypeGemini Type = "gemini"
	// TypeOMP is oh-my-pi (`omp`). One instance = one `--profile`, so
	// each instance holds exactly one account. See accounts.go.
	TypeOMP Type = "omp"
	// TypeOpencode is sst's opencode (`opencode`). One instance = one data
	// dir (XDG_DATA_HOME), which is where opencode keeps auth.json.
	TypeOpencode Type = "opencode"
	// TypeAgy is Google's Antigravity CLI (`agy`): driven over ACP (`agy
	// acp`), one persistent process per session, resume by session id.
	TypeAgy Type = "agy"
	// TypeWick is the built-in in-process provider (adk-go engine, no
	// external CLI). Single-instance: exactly one "wick/wick" — model
	// multiplicity lives in Instance.WickModels. See
	// internal/planning/in-progress/wick-provider/plan.md.
	TypeWick Type = "wick"
)

// SupportedTypes returns all CLI types the agents module knows how to
// spawn. Order is the UI display order.
func SupportedTypes() []Type {
	return []Type{TypeClaude, TypeCodex, TypeGemini, TypeOMP, TypeOpencode, TypeAgy, TypeWick}
}

// InProcess reports whether this provider type runs inside the wick
// process (no subprocess, no binary probe, no PID). Branch points that
// assume an external CLI (path scan, repro specs, gate hooks) use this
// instead of hardcoding TypeWick so future in-process types inherit
// the behavior.
func (t Type) InProcess() bool { return t == TypeWick }

// Instance is the in-memory view of one configured runtime instance —
// merged from userconfig + supported-type defaults. The Backends UI
// page renders one card per Instance.
type Instance struct {
	Type      Type
	Name      string
	Binary    string // override path; empty = use Type as PATH name
	ExtraArgs []string
	Env       []string
	Disabled  bool

	// ModelSelect + Models: the CLI model picker for claude/codex/gemini.
	// ModelSelect on exposes a model picker (Models, or the per-type seed
	// when empty) and passes the pick to the CLI via --model on spawn. See
	// modelseed.go + the cli-provider-model-picker plan. Ignored by wick.
	ModelSelect bool
	// DefaultModel / DefaultEffort apply when the session and its project
	// left model / effort unset (factory fallback). "" = the CLI's own.
	DefaultModel  string
	DefaultEffort string
	Models        []ModelEntry

	// LiveModels (omp/opencode only): offer the CLI's own model list,
	// cached ~10 min and narrowed by LiveModelFilter, in place of Models.
	// LiveModelDefault pins the default; empty/absent = first match. See
	// climodels_live.go.
	LiveModels       bool
	LiveModelFilter  string
	LiveModelDefault string

	// Server mode (opencode today; omp later): turns run on one shared
	// CLI server per instance instead of one process per turn. RunPerTurn
	// is the opt-out (zero value = server mode ON). ServerIdleMinutes is
	// the idle-kill window, <= 0 = the provider default — never "off".
	// LoadExternalSkills lets the CLI scan the host's Claude/Codex skill
	// dirs (~/.claude/skills, ~/.agents); off by default.
	RunPerTurn         bool
	ServerIdleMinutes  int
	LoadExternalSkills bool
	// AutoRetryModel (omp/opencode): a turn refused its model before the
	// agent produced anything runs again on the next usable model (see
	// modelretry.go). Off = the turn just fails, as before.
	AutoRetryModel bool

	// IdleCompact* (every type): send /compact to a session that has sat
	// idle past IdleCompactSeconds with its context past the threshold.
	// IdleCompactMinutes is the older setting, used while seconds is 0.
	// See idlecompact.go.
	IdleCompact          bool
	IdleCompactSeconds   int
	IdleCompactMinutes   int
	IdleCompactTrigger   string
	IdleCompactThreshold int
	IdleCompactScope     string
	IdleCompactMatch     string
	// UsageRecord* (types with a usage API): keep a history of the
	// account's rate-limit windows as JSON files. See usagerecord.go.
	UsageRecord        bool
	UsageRecordMinutes int
	// StripTags is the strip_tags setting as typed: extra harness context
	// tags, one per line, removed from assistant output on top of the
	// built-in ones. See StripTagList.
	StripTags string
	// AgyPrivateBrain (agy): this instance's brain stays in its own folder
	// instead of the brain shared by every agy instance (agyhome.go).
	AgyPrivateBrain bool
	// AuthFrom (omp/opencode/agy only) is the name of another instance of the
	// same type that owns the login this one uses; empty = its own login.
	// Profile, config, soul and sessions stay this instance's own. See
	// authshare.go.
	AuthFrom string

	// OwnerPerms is what the owner of this instance (the user carrying its
	// owner tag) may do to it, keyed by short permission name (configure,
	// binary, env, …). A key that is absent takes the default the agents
	// tool defines, so only an admin's explicit choice is stored.
	OwnerPerms map[string]bool

	// Hooks holds the user's enable/disable intent per hook event
	// (PreToolUse, SessionStart, …). Spawners read this on every
	// Spawn to decide whether to install / remove the per-workspace
	// hook config.
	Hooks map[string]HookInstanceConfig

	// Storage configures credential-file syncing for this instance.
	// nil = sync disabled.
	Storage *StorageConfig

	// MaxConcurrent caps parallel spawns for this instance. 0 = follows global pool cap.
	MaxConcurrent int

	// MemoryMaxMB caps this instance's agents in MB, counting the whole
	// process tree. 0 = follow the global AgentMemoryMaxMB.
	//
	// Unlike MaxConcurrent this MAY exceed the global value: a memory
	// ceiling is per-process, not a share of a pool, so the one instance
	// that drives a browser can be given more without making every other
	// agent fatter. See config.ResolveAgentLimitMB.
	MemoryMaxMB int

	// SendMode overrides the message-delivery mechanism. Empty = the type
	// default (claude → append, codex → queue). One of "", "append",
	// "queue", "spawn". See SendMode / SendModeFor.
	SendMode string

	// CodexConfig holds codex-specific spawn options. nil for non-codex instances.
	CodexConfig *CodexConfig

	// OMPConfig / OpencodeConfig pin the account store of an omp /
	// opencode instance. nil for other types. Always non-nil after Load
	// for those two types, with the value resolved (see accounts.go).
	OMPConfig      *OMPConfig
	OpencodeConfig *OpencodeConfig

	// ExtraMCPServers (omp/opencode) is the raw "extra MCP servers" JSON,
	// validated by ParseExtraMCP. See extramcp.go.
	ExtraMCPServers string

	// UseAIRouter routes this instance's CLI through an embedded AI router
	// proxy (9router / OmniRoute / …) instead of the provider's own
	// upstream. Only claude/codex.
	UseAIRouter bool

	// AIRouterProvider selects which registered router this instance routes
	// through ("9router", "omniroute", …). Empty falls back to the default
	// router (9router) so instances configured before this field existed
	// keep working.
	AIRouterProvider string

	// AIRouterModels maps a per-provider model slot (see RouterSlots) to the
	// concrete model id. Required (primary slot) when UseAIRouter is true.
	AIRouterModels map[string]string

	// AIRouterAPIKey is a custom router API key (encrypted at rest). Empty =
	// the router's default credential.
	AIRouterAPIKey string

	// AIRouterRawConfig is free-form extra config the user can add on top of
	// what the router hook injects, applied only when UseAIRouter is on. One
	// entry per line: for codex it's `-c` TOML overrides (e.g.
	// model_reasoning_effort="high"), for claude/gemini it's env vars
	// (KEY=VALUE). An escape hatch so the user can tweak router routing without
	// a code change.
	AIRouterRawConfig string

	// WickModels is the custom-model registry for the built-in wick
	// provider. nil for other types.
	WickModels []WickModel

	// WickConfig holds wick's instance-level settings (tools, context
	// budget, generation defaults). nil = defaults / other types.
	WickConfig *WickConfig

	// Failover is where a turn moves when this instance hits a usage
	// limit, an auth error or an outage. nil = never configured; read it
	// through EffectiveFailover. See failover_config.go.
	Failover *FailoverConfig
}

// WickModel mirrors userconfig.WickModel in-memory — one registered
// custom model on the wick provider.
type WickModel struct {
	ID              string
	Kind            string // google | openai | anthropic | openrouter | other
	Label           string
	Model           string
	APIKey          string // encrypted (wick_cenc_)
	BaseURL         string
	APIFormat       string // gemini | openai_chat | openai_responses | anthropic_messages
	MaxOutputTokens int
	Default         bool
	Disabled        bool
	GenConfig       *WickGenConfig
	RawConfig       string
	// Headers is per-model custom HTTP headers, one per line (see
	// userconfig.WickModel.Headers). Parsed + applied by the wick adapters.
	Headers string
	// LiveSet marks a LIVE model set (see userconfig.WickModel.LiveSet).
	// Independent of DiscoveryFilter so a live set can have an empty filter.
	LiveSet bool
	// DiscoveryFilter narrows a live set's fetched list; empty = match all.
	// Only meaningful when LiveSet (see userconfig.WickModel.DiscoveryFilter).
	DiscoveryFilter string
	// DefaultVendorModel is the sticky default vendor model id within a live
	// set (see userconfig.WickModel.DefaultVendorModel). Empty = top-of-list.
	DefaultVendorModel string
}

// WickConfig mirrors userconfig.WickConfig in-memory.
type WickConfig struct {
	ShellToolDisabled     bool
	HideCapabilities      bool
	StreamDisabled        bool
	CapabilityDisplayMode string
	Connectors            []string
	MaxContextTokens      int
	MaxTurns              int
	MaxConsecErrors       int
	MaxTurnMinutes        int
	MaxModelRetries       int
	ModelCallTimeoutSec   int
	GenConfig             *WickGenConfig
	RawConfig             string
}

// WickGenConfig mirrors userconfig.WickGenConfig in-memory.
type WickGenConfig struct {
	Temperature    *float64
	TopP           *float64
	ThinkingBudget *int
	// ReasoningEffort is the vendor-agnostic reasoning level ("low"|"medium"|
	// "high"). When set it takes precedence over ThinkingBudget for adapters
	// that speak an effort enum (OpenAI/OpenRouter reasoning:{effort},
	// Anthropic maps it to a budget). Empty = fall back to ThinkingBudget.
	ReasoningEffort string
	MaxOutputTokens int
}

// CodexSandboxMode maps to codex's --sandbox flag values.
type CodexSandboxMode string

const (
	CodexSandboxReadOnly       CodexSandboxMode = "read-only"
	CodexSandboxWorkspaceWrite CodexSandboxMode = "workspace-write"
	CodexSandboxFullAccess     CodexSandboxMode = "danger-full-access"
)

// CodexConfig holds codex-specific spawn configuration.
// Populated only when Instance.Type == TypeCodex.
type CodexConfig struct {
	// SandboxMode sets --sandbox. Empty = CodexSandboxFullAccess.
	SandboxMode CodexSandboxMode
}

// StorageConfig mirrors userconfig.StorageConfig in-memory.
type StorageConfig struct {
	Mode            string // "folder" | "single"
	SyncPath        string
	IntervalSeconds int
}

// HookInstanceConfig mirrors userconfig.HookInstanceConfig in-memory.
// Per-event user intent; not capability state (that lives on Status).
type HookInstanceConfig struct {
	Enabled bool
}

// HookEnabled reports whether the user has opted this instance into
// the named hook event. Missing key = false (default off).
func (i Instance) HookEnabled(event string) bool {
	if i.Hooks == nil {
		return false
	}
	return i.Hooks[event].Enabled
}

// Bin returns the binary the spawner should execute: override path
// when set, else the canonical type name (resolved later via PATH).
func (i Instance) Bin() string {
	if i.Binary != "" {
		return i.Binary
	}
	return string(i.Type)
}

// ResolveBin turns an instance into an executable path, trying every place a
// CLI runtime is actually installed:
//
//  1. the configured Binary override, when set;
//  2. PATH;
//  3. the per-OS install locations scanKnownLocations knows about.
//
// Step 3 is the one that matters in practice. The npm and curl installers drop
// these CLIs outside PATH (claude lands in ~/.local/bin), and a server started
// from a tray icon or a service manager inherits a PATH that never had the
// user's shell additions. A caller that stops at step 2 therefore works from a
// terminal and fails in production on the same machine — which is exactly how
// the AI paste parser came to report `exec: "claude": not found` while agent
// spawns, which already scanned, kept working.
//
// Deliberately does NOT run --version: this is on the call path, and liveness
// is the caller's problem. Probe covers that.
func ResolveBin(ins Instance) (string, error) {
	if ins.Binary != "" {
		return safeexec.ResolveBin(ins.Binary)
	}
	if p, ok := managedPath(ins); ok {
		return p, nil
	}
	name := string(ins.Type)
	if p, err := safeexec.LookPath(name); err == nil {
		return p, nil
	}
	if p, ok := scanKnownLocations(ins.Type); ok {
		return p, nil
	}
	// Report the PATH error, not a scan error: PATH is what the operator can
	// fix, and naming the binary keeps the message actionable.
	return safeexec.LookPath(name)
}

// Status is the live health of one instance, as shown in the UI.
//
// Hooks is per-hook-event capability info, keyed by event name
// ("PreToolUse" for the command gate; more events join the map
// later without struct churn). Empty map = never probed; UI shows
// a "Click Test" prompt.
type Status struct {
	Instance   Instance
	ResolvedAt time.Time
	Path       string // result of LookPath / override
	PathFound  bool
	Version    string // first line of `<bin> --version`
	VersionErr string // error message when version probe failed
	// SemVer is Version read through the type's version contract
	// ("omp/18.4.3" → "18.4.3"); "" when the output did not parse.
	SemVer string
	// Source is where Path came from: BinSourceOverride / Managed / Path /
	// Scan / Miss.
	Source string

	Hooks map[string]HookCapability

	// Probing is a render-time hint set by the HTTP layer when a
	// capability probe is currently in flight for this instance. UI
	// disables the Test / Enable buttons so the user can't double-fire.
	// Not persisted — pure in-memory state.
	Probing bool
}

// HookCapability is the in-memory mirror of userconfig.HookCapability
// — same fields, ProbedAt parsed as time.Time so handlers don't have
// to re-parse on every render.
type HookCapability struct {
	Supported bool
	Verified  bool
	ProbedAt  time.Time
	Error     string
	Scope     string
}

// HookEventPreToolUse is the well-known event key for the command gate.
// Hard-coded here so callers don't have to spell the string. New event
// keys are added as constants alongside this one as wick learns to
// intercept additional lifecycle hooks.
const HookEventPreToolUse = "PreToolUse"

// ── Config helpers ────────────────────────────────────────────────────

// appName is the userconfig project name the agents module reads/writes
// under. Wired by the bootstrap: a server with APP_NAME=foo stores its
// agents config in ~/.foo/config.json.
//
// Guarded by appNameMu: Save spawns a background rescan goroutine that
// reads it, and tests swap it under t.Cleanup — the two race without a
// lock (caught by -race). Access only via AppName / SetAppName.
var (
	appNameMu sync.RWMutex
	appName   = ""
)

// AppName returns the current userconfig project name.
func AppName() string {
	appNameMu.RLock()
	defer appNameMu.RUnlock()
	return appName
}

// SetAppName wires the userconfig project name. Called once by the
// bootstrap, and by tests (under t.Cleanup) to isolate config.
func SetAppName(name string) {
	appNameMu.Lock()
	defer appNameMu.Unlock()
	appName = name
}

// instanceCache holds the resolved per-instance config in memory so
// every spawn doesn't hit the userconfig file. Invalidated on Save /
// Delete / SetHookEnabled. Read by Find via FindCached.
var (
	instanceCacheMu sync.RWMutex
	instanceCache   map[string][]Instance // keyed by AppName; nil = uncached
)

var rescanGroup singleflight.Group

// bgRescans tracks Save's fire-and-forget probe goroutines so callers
// can wait for them to finish. In production nobody waits (the whole
// point is to persist the fresh probe off the request path); tests use
// waitBackgroundRescans to drain them before tearing down a temp home,
// otherwise the goroutine's userconfig.Save races t.TempDir() cleanup.
var bgRescans sync.WaitGroup

// waitBackgroundRescans blocks until every in-flight Save background
// rescan has returned. Test-only helper.
func waitBackgroundRescans() { bgRescans.Wait() }

// WaitBackgroundRescans is waitBackgroundRescans for tests outside this
// package that Save instances into a temp home.
func WaitBackgroundRescans() { bgRescans.Wait() }

// reloadInstanceCache pulls a fresh snapshot from userconfig under the
// caller-supplied lock contract. Called by FindCached on a miss and
// by mutating ops (Save/Delete/SetHookEnabled) after writing.
func reloadInstanceCacheLocked() {
	cfg, err := userconfig.Load(AppName())
	if err != nil {
		// Fail-soft: leave cache as-is. Callers will fall back to the
		// uncached Load path on miss.
		log.Warn().Err(err).Msg("agents.instance-cache: reload failed")
		return
	}
	if instanceCache == nil {
		instanceCache = map[string][]Instance{}
	}
	instanceCache[AppName()] = mergeWithDefaults(cfg.Providers)
}

// invalidateInstanceCache forces the next FindCached / LoadCachedInstances
// to re-read userconfig. Triggered by mutating ops.
func invalidateInstanceCache() {
	instanceCacheMu.Lock()
	defer instanceCacheMu.Unlock()
	delete(instanceCache, AppName())
}

// Load returns every configured instance across all supported types,
// auto-seeding the per-type default entry when its list is empty so
// the UI always has at least one row per supported runtime.
func Load() ([]Instance, error) {
	cfg, err := userconfig.Load(AppName())
	if err != nil {
		return nil, err
	}
	return mergeWithDefaults(cfg.Providers), nil
}

// DropdownOptions returns the configured provider instances formatted as
// admin-dropdown options ("key::key" pipe-joined), where key is the bare
// type when name==type, else "type/name". This is the live source for the
// default_provider config dropdown — instances, not a hardcoded list.
// Disabled instances are skipped. Returns "" when nothing loads, which a
// dropdown renders as just the "— select —" placeholder (never "true").
func DropdownOptions() string {
	insts, err := Load()
	if err != nil {
		return ""
	}
	var parts []string
	for _, ins := range insts {
		if ins.Disabled {
			continue
		}
		key := string(ins.Type)
		if ins.Name != "" && ins.Name != string(ins.Type) {
			key = string(ins.Type) + "/" + ins.Name
		}
		parts = append(parts, key+"::"+key)
	}
	return strings.Join(parts, "|")
}

// Find resolves an instance by {type, name}. Empty name resolves to
// the per-type default whose Name equals the type itself. Uses the
// in-memory cache so the hot Spawn path doesn't re-read userconfig.
func Find(t Type, name string) (Instance, error) {
	if name == "" {
		name = string(t)
	}
	instanceCacheMu.RLock()
	cached, ok := instanceCache[AppName()]
	instanceCacheMu.RUnlock()
	if !ok {
		instanceCacheMu.Lock()
		if _, stillMiss := instanceCache[AppName()]; stillMiss {
			reloadInstanceCacheLocked()
		}
		cached = instanceCache[AppName()]
		instanceCacheMu.Unlock()
	}
	for _, ins := range cached {
		if ins.Type == t && ins.Name == name {
			return ins, nil
		}
	}
	// Cache miss after reload — fall through to the uncached path for
	// the error message. Should never happen in practice but keeps
	// behavior identical to the old API.
	all, err := Load()
	if err != nil {
		return Instance{}, err
	}
	for _, ins := range all {
		if ins.Type == t && ins.Name == name {
			return ins, nil
		}
	}
	return Instance{}, fmt.Errorf("runtime %s/%s not configured", t, name)
}

// ValidInstanceName reports whether name is a legal instance name.
// Names become the second half of the "type/name" provider key, which
// is parsed by splitting on "/" — so a name may not be empty and may
// only contain [A-Za-z0-9_]. "_" is the single word separator (e.g.
// "abc_a"); spaces, slashes, and other punctuation are rejected so the
// key round-trips cleanly through agents.json, project defaults, and
// the spawn path.
func ValidInstanceName(name string) error {
	if name == "" {
		return errors.New("instance name required")
	}
	for _, r := range name {
		ok := (r >= 'a' && r <= 'z') ||
			(r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') ||
			r == '_'
		if !ok {
			return fmt.Errorf("invalid instance name %q: use letters, digits or '_' only", name)
		}
	}
	return nil
}

// Save persists a new or updated instance. Empty Name is rejected.
// Replaces any existing entry with the same {Type, Name}.
func Save(ins Instance) error {
	if err := ValidInstanceName(ins.Name); err != nil {
		return err
	}
	if !isSupported(ins.Type) {
		return fmt.Errorf("unsupported runtime type %q", ins.Type)
	}
	// Single-instance rule: wick cannot be duplicated — exactly one
	// "wick/wick". Model multiplicity lives in WickModels, not in
	// extra instances. Enforced at the data layer so a direct API call
	// can't bypass the (Phase 1) UI guards.
	if ins.Type == TypeWick && ins.Name != string(TypeWick) {
		return fmt.Errorf("wick is single-instance: instance name must be %q (models are added on the instance, not as new instances)", TypeWick)
	}
	configMu.Lock()
	defer configMu.Unlock()
	cfg, err := userconfig.Load(AppName())
	if err != nil {
		return err
	}
	list := pickList(&cfg.Providers, ins.Type)
	prevAuthFrom := ""
	for _, raw := range *list {
		if raw.Name == ins.Name {
			prevAuthFrom = raw.AuthFrom
		}
	}
	if err := applyAuthFromChange(mergeWithDefaults(cfg.Providers), ins, prevAuthFrom); err != nil {
		return err
	}
	updated := false
	for i := range *list {
		if (*list)[i].Name == ins.Name {
			(*list)[i] = toUserInstance(ins)
			updated = true
			break
		}
	}
	if !updated {
		*list = append(*list, toUserInstance(ins))
	}
	if err := userconfig.SaveProviders(AppName(), cfg.Providers); err != nil {
		return err
	}
	invalidateInstanceCache()
	InvalidateProbeCache(ins.Type, ins.Name)
	// Persist a fresh probe in the background — user just changed
	// Binary/ExtraArgs, the previous cached Status is now stale.
	// singleflight deduplicates concurrent Update calls for the same instance.
	bgRescans.Add(1)
	go func() {
		defer bgRescans.Done()
		key := string(ins.Type) + "/" + ins.Name
		rescanGroup.Do(key, func() (any, error) { //nolint:unparam
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			RescanOne(ctx, ins.Type, ins.Name)
			return nil, nil
		})
	}()
	return nil
}

// Rename changes an instance's Name from oldName to newName within the
// same type, persisting through userconfig. The new name is validated
// and must not collide with an existing instance of the same type.
//
// Rename only touches the provider store — it does NOT rewrite the
// "type/name" provider keys already persisted in project defaults or
// session agents.json. Callers that want project defaults to follow a
// rename must do that separately (see project.RewriteProvider); live
// sessions keep the old key and must be re-pointed by the user.
//
// Renaming a not-yet-materialized default instance (Name == type, only
// living in memory) is supported: the new row is created on save.
func Rename(t Type, oldName, newName string) error {
	if err := ValidInstanceName(newName); err != nil {
		return err
	}
	if oldName == "" {
		return errors.New("current instance name required")
	}
	if oldName == newName {
		return nil
	}
	if !isSupported(t) {
		return fmt.Errorf("unsupported runtime type %q", t)
	}
	// Single-instance rule: the wick instance is not renamable — its
	// key is always "wick/wick" (see Save).
	if t == TypeWick {
		return fmt.Errorf("wick is single-instance and cannot be renamed")
	}
	configMu.Lock()
	defer configMu.Unlock()
	cfg, err := userconfig.Load(AppName())
	if err != nil {
		return err
	}
	list := pickList(&cfg.Providers, t)
	if list == nil {
		return fmt.Errorf("unsupported runtime type %q", t)
	}
	// Reject collision with an existing persisted instance.
	for i := range *list {
		if (*list)[i].Name == newName {
			return fmt.Errorf("instance %s/%s already exists", t, newName)
		}
	}
	for i := range *list {
		if (*list)[i].Name == oldName {
			(*list)[i].Name = newName
			// Instances using its login follow the new name.
			for j := range *list {
				if (*list)[j].AuthFrom == oldName {
					(*list)[j].AuthFrom = newName
				}
			}
			// So do failover chains pointing at it, on every type.
			renameFailoverTargets(&cfg.Providers, InstanceTag(t, oldName), InstanceTag(t, newName))
			if err := userconfig.SaveProviders(AppName(), cfg.Providers); err != nil {
				return err
			}
			invalidateInstanceCache()
			InvalidateProbeCache(t, oldName)
			InvalidateProbeCache(t, newName)
			return nil
		}
	}
	// Not persisted yet — auto-seeded default (Name == type) only lives
	// in memory. Materialize it under the new name so the rename sticks.
	if oldName == string(t) {
		seeded := userconfig.ProviderInstance{Name: newName}
		// Keep the account the seeded default was already using.
		if t.accountIsolated() {
			ins := Instance{Type: t, Name: oldName}
			applyAccountConfig(&ins, "", "")
			seeded.OMPProfile, seeded.OpencodeDataDir = accountConfigToUser(ins)
		}
		*list = append(*list, seeded)
		renameFailoverTargets(&cfg.Providers, InstanceTag(t, oldName), InstanceTag(t, newName))
		if err := userconfig.SaveProviders(AppName(), cfg.Providers); err != nil {
			return err
		}
		invalidateInstanceCache()
		InvalidateProbeCache(t, newName)
		return nil
	}
	return fmt.Errorf("instance %s/%s not found", t, oldName)
}

// SetHookEnabled flips the user's enable/disable intent for one hook
// event on one instance, persisting through userconfig. Used by the
// per-card Enable/Disable button on the Providers page after a
// successful (or failed) capability probe.
func SetHookEnabled(t Type, name, event string, enabled bool) error {
	if name == "" || event == "" {
		return errors.New("instance name and event required")
	}
	configMu.Lock()
	defer configMu.Unlock()
	cfg, err := userconfig.Load(AppName())
	if err != nil {
		return err
	}
	list := pickList(&cfg.Providers, t)
	if list == nil {
		return fmt.Errorf("unsupported runtime type %q", t)
	}
	for i := range *list {
		if (*list)[i].Name != name {
			continue
		}
		if (*list)[i].Hooks == nil {
			(*list)[i].Hooks = map[string]userconfig.HookInstanceConfig{}
		}
		(*list)[i].Hooks[event] = userconfig.HookInstanceConfig{Enabled: enabled}
		if err := userconfig.SaveProviders(AppName(), cfg.Providers); err != nil {
			return err
		}
		invalidateInstanceCache()
		InvalidateProbeCache(t, name)
		return nil
	}

	// Instance not persisted yet — auto-seeded defaults (Name == type
	// string) only live in memory until the user explicitly edits or
	// (here) toggles a hook flag. Materialize the default row so the
	// intent has somewhere to land.
	if name == string(t) {
		*list = append(*list, userconfig.ProviderInstance{
			Name:  name,
			Hooks: map[string]userconfig.HookInstanceConfig{event: {Enabled: enabled}},
		})
		if err := userconfig.SaveProviders(AppName(), cfg.Providers); err != nil {
			return err
		}
		invalidateInstanceCache()
		InvalidateProbeCache(t, name)
		return nil
	}
	return fmt.Errorf("instance %s/%s not found", t, name)
}

// Delete removes an instance. Removing the last instance for a type
// is allowed — Load will auto-seed the default again on the next read.
func Delete(t Type, name string) error {
	if name == "" {
		return errors.New("instance name required")
	}
	configMu.Lock()
	defer configMu.Unlock()
	cfg, err := userconfig.Load(AppName())
	if err != nil {
		return err
	}
	list := pickList(&cfg.Providers, t)
	for _, raw := range *list {
		if raw.AuthFrom == name {
			return fmt.Errorf("instance %s/%s uses the login of %s — clear its \"Use login of\" first", t, raw.Name, name)
		}
	}
	for i := range *list {
		if (*list)[i].Name == name {
			*list = append((*list)[:i], (*list)[i+1:]...)
			// Chains pointing at it, on every type, lose that target.
			pruneFailoverTargets(&cfg.Providers, InstanceTag(t, name))
			if err := userconfig.SaveProviders(AppName(), cfg.Providers); err != nil {
				return err
			}
			invalidateInstanceCache()
			InvalidateProbeCache(t, name)
			return nil
		}
	}
	return nil
}

// ── Detect / version probing ──────────────────────────────────────────

// ResolveBinary resolves the executable an instance would spawn,
// without running it: explicit Binary override, then PATH lookup by
// type name, then the per-OS known install locations. The returned
// path is non-empty even for a missing override so the UI can show
// what wick would have run.
func ResolveBinary(ins Instance) (path string, found bool) {
	p, src := ResolveBinarySource(ins)
	return p, src != BinSourceMiss && !(src == BinSourceOverride && !overrideFound(ins))
}

// ResolveBinarySource is ResolveBinary plus where the path came from
// (BinSource*): override → managed current → PATH → known locations.
func ResolveBinarySource(ins Instance) (path, source string) {
	if ins.Binary != "" {
		return ins.Binary, BinSourceOverride
	}
	if p, ok := managedPath(ins); ok {
		return p, BinSourceManaged
	}
	if p, err := safeexec.LookPath(string(ins.Type)); err == nil {
		return p, BinSourcePath
	}
	if p, ok := scanKnownLocations(ins.Type); ok {
		return p, BinSourceScan
	}
	return "", BinSourceMiss
}

func overrideFound(ins Instance) bool {
	_, err := safeexec.LookPath(ins.Binary)
	return err == nil
}

// Probe resolves the binary path and runs `--version` for one
// instance. Disabled instances skip the spawn but still report the
// resolved path so the UI can show what wick would have run.
//
// ctx bounds the version probe; HTTP handlers should pass a 3s timeout.
func Probe(ctx context.Context, ins Instance) Status {
	st := Status{Instance: ins, ResolvedAt: time.Now()}
	// In-process providers have no binary: no PATH lookup, no --version
	// subprocess. Report a synthetic "found" so the UI never shows a
	// bogus "binary not found" for something that cannot have one.
	if ins.Type.InProcess() {
		st.Path = "(built-in)"
		st.PathFound = true
		st.Version = "built-in"
		return st
	}
	// Override → managed current → PATH → per-OS install locations (a
	// PATH miss is normal for npm/curl installers that drop the binary
	// outside PATH). Same order spawn uses.
	path, source := ResolveBinarySource(ins)
	st.Path, st.Source = path, source
	switch source {
	case BinSourceOverride:
		st.PathFound = overrideFound(ins)
	case BinSourceMiss:
	default:
		st.PathFound = true
	}
	log.Debug().
		Str("type", string(ins.Type)).
		Str("name", ins.Name).
		Str("path", st.Path).
		Str("source", source).
		Bool("found", st.PathFound).
		Msg("agents.probe: resolve")
	if !st.PathFound {
		return st
	}
	if ins.Disabled {
		return st
	}
	// The type's version contract (registered by its package) says which
	// argv to run and how to read it — the same one the managed installer
	// verifies downloads with.
	args := []string{"--version"}
	contract, hasContract := managedbin.ContractFor(string(ins.Type))
	if hasContract && len(contract.Args) > 0 {
		args = contract.Args
	}
	// An omp/opencode probe is a full bun process (~300 MB): one at a
	// time across all instances, on the same slot model listings take
	// (a boot or "Rescan all" probes every instance at once otherwise).
	// claude/codex/gemini probes are light and stay parallel.
	if heavyProbe(ins.Type) {
		free, err := AcquireHelperSlot(ctx)
		defer free()
		if err != nil {
			st.VersionErr = err.Error()
			return st
		}
	}
	// Inside the memory guard like an agent spawn ("<type>-version"
	// scope, the instance's own limit).
	cmd, release := HelperCommand(ctx, &ins, HelperLabel(ins.Type, "version"), st.Path, args...)
	defer release()
	if ins.Type == TypeOpencode {
		// Never let a probe trigger opencode's self-update (cli/upgrade.ts).
		cmd.Env = append(os.Environ(), "OPENCODE_DISABLE_AUTOUPDATE=true")
	}
	hideConsole(cmd)
	out, err := cmd.CombinedOutput()
	if err != nil {
		st.VersionErr = err.Error()
		log.Warn().
			Str("type", string(ins.Type)).
			Str("name", ins.Name).
			Str("path", st.Path).
			Err(err).
			Msg("agents.probe: --version failed")
		return st
	}
	st.Version = firstLine(strings.TrimSpace(string(out)))
	if hasContract && contract.Parse != nil {
		if v, ok := contract.Parse(string(out)); ok {
			st.SemVer = v
		}
	}
	log.Debug().
		Str("type", string(ins.Type)).
		Str("name", ins.Name).
		Str("version", st.Version).
		Msg("agents.probe: ok")
	return st
}

// ProbeAll runs Probe on every configured instance in parallel,
// honouring ctx as the total timeout (per-probe is bounded by ctx).
// heavyProbe reports a type whose --version probe boots a full runtime
// (bun): omp and opencode.
func heavyProbe(t Type) bool { return t == TypeOMP || t == TypeOpencode }

func ProbeAll(ctx context.Context) ([]Status, error) {
	all, err := Load()
	if err != nil {
		return nil, err
	}
	out := make([]Status, len(all))
	var wg sync.WaitGroup
	for i := range all {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			out[i] = Probe(ctx, all[i])
		}()
	}
	wg.Wait()
	return out, nil
}

// ── Cached probes ─────────────────────────────────────────────────────
//
// Why cache: `<bin> --version` on Windows .cmd shims (npm-installed
// codex/gemini) cold-starts Node and can take 1–3s each. Without a
// cache, every Providers page reload re-spawns 3 probes serially in
// the user's perception, blocking render. The Status payload only
// changes when the user edits a binary or installs a new CLI, so a
// short TTL (30s) gives instant reloads while still picking up
// install/edit changes within the next interval.
//
// Mutating ops (Save, Delete) call InvalidateProbeCache to drop the
// stale entry so the next render re-probes immediately.

const probeCacheTTL = 30 * time.Second

type probeCacheEntry struct {
	status Status
	at     time.Time
}

var (
	probeCacheMu sync.RWMutex
	probeCache   = map[string]probeCacheEntry{}
)

func probeCacheKey(t Type, name string) string { return string(t) + "/" + name }

// ProbeAllCached returns Status per configured instance, serving from
// an in-memory cache when the entry is younger than probeCacheTTL.
// Stale or missing entries are re-probed in parallel under ctx.
func ProbeAllCached(ctx context.Context) ([]Status, error) {
	all, err := Load()
	if err != nil {
		return nil, err
	}
	persisted := loadAll()
	out := make([]Status, len(all))
	var wg sync.WaitGroup
	now := time.Now()
	for i := range all {
		i := i
		key := probeCacheKey(all[i].Type, all[i].Name)
		probeCacheMu.RLock()
		entry, ok := probeCache[key]
		probeCacheMu.RUnlock()
		if ok && now.Sub(entry.at) < probeCacheTTL {
			out[i] = entry.status
			continue
		}
		// The persisted probe of an unchanged binary answers without a
		// spawn (fingerprint; see probeStillFresh).
		if ps, ok := persisted[cacheKey(all[i].Type, all[i].Name)]; ok && probeStillFresh(all[i], ps, now) {
			st := statusFromPersisted(all[i], ps)
			probeCacheMu.Lock()
			probeCache[key] = probeCacheEntry{status: st, at: now}
			probeCacheMu.Unlock()
			out[i] = st
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			st := Probe(ctx, all[i])
			probeCacheMu.Lock()
			probeCache[key] = probeCacheEntry{status: st, at: time.Now()}
			probeCacheMu.Unlock()
			out[i] = st
		}()
	}
	wg.Wait()
	return out, nil
}

// InvalidateProbeCache drops the cached Status for one instance.
// Empty type or name drops the whole cache (useful on bulk ops).
func InvalidateProbeCache(t Type, name string) {
	probeCacheMu.Lock()
	defer probeCacheMu.Unlock()
	if t == "" || name == "" {
		probeCache = map[string]probeCacheEntry{}
		return
	}
	delete(probeCache, probeCacheKey(t, name))
}

// ── internal ──────────────────────────────────────────────────────────

func mergeWithDefaults(c userconfig.ProvidersConfig) []Instance {
	out := make([]Instance, 0, 3)
	for _, t := range SupportedTypes() {
		list := readList(c, t)
		if len(list) == 0 {
			// omp/opencode are opt-in CLIs: only offer the default row
			// when the binary is actually installed, so a host without
			// them does not grow two broken cards.
			if t.accountIsolated() && !binaryOnPath(string(t)) {
				continue
			}
			ins := Instance{Type: t, Name: string(t)}
			applyAccountConfig(&ins, "", "")
			out = append(out, ins)
			continue
		}
		for _, raw := range list {
			ins := Instance{
				Type:              t,
				Name:              raw.Name,
				Binary:            raw.BinaryPath,
				ExtraArgs:         raw.ExtraArgs,
				Env:               raw.Env,
				Disabled:          raw.Disabled,
				ModelSelect:       raw.ModelSelect,
				DefaultModel:      raw.DefaultModel,
				DefaultEffort:     raw.DefaultEffort,
				Models:            modelsFromUser(raw.Models),
				Hooks:             hooksFromUser(raw.Hooks),
				Storage:           storageFromUser(raw.Storage),
				MaxConcurrent:     raw.MaxConcurrent,
				MemoryMaxMB:       raw.MemoryMaxMB,
				SendMode:          raw.SendMode,
				UseAIRouter:       raw.UseAIRouter,
				AIRouterProvider:  raw.AIRouterProvider,
				AIRouterModels:    raw.AIRouterModels,
				AIRouterAPIKey:    raw.AIRouterAPIKey,
				AIRouterRawConfig: raw.AIRouterRawConfig,
			}
			if t == TypeCodex {
				ins.CodexConfig = &CodexConfig{
					SandboxMode: CodexSandboxMode(raw.SandboxMode),
				}
			}
			applyAccountConfig(&ins, raw.OMPProfile, raw.OpencodeDataDir)
			ins.ExtraMCPServers = raw.ExtraMCPServers
			ins.LiveModels, ins.LiveModelFilter, ins.LiveModelDefault = boolOr(raw.LiveModels, true), raw.LiveModelFilter, raw.LiveModelDefault
			ins.RunPerTurn, ins.ServerIdleMinutes, ins.LoadExternalSkills = raw.RunPerTurn, raw.ServerIdleMinutes, raw.LoadExternalSkills
			ins.AutoRetryModel = raw.AutoRetryModel
			ins.IdleCompact, ins.IdleCompactMinutes = raw.IdleCompact, raw.IdleCompactMinutes
			ins.IdleCompactSeconds = raw.IdleCompactSeconds
			ins.IdleCompactTrigger, ins.IdleCompactThreshold = raw.IdleCompactTrigger, raw.IdleCompactThreshold
			ins.IdleCompactScope = raw.IdleCompactScope
			ins.IdleCompactMatch = raw.IdleCompactMatch
			ins.UsageRecord, ins.UsageRecordMinutes = raw.UsageRecord, raw.UsageRecordMinutes
			ins.StripTags = raw.StripTags
			ins.AuthFrom = raw.AuthFrom
			ins.AgyPrivateBrain = raw.AgyPrivateBrain
			ins.OwnerPerms = raw.OwnerPerms
			ins.Failover = failoverFromUser(raw.Failover)
			if t == TypeOpencode && ins.OpencodeConfig == nil {
				ins.OpencodeConfig = &OpencodeConfig{}
			}
			if ins.OpencodeConfig != nil {
				ins.OpencodeConfig.Model = raw.OpencodeModel
				ins.OpencodeConfig.AllowHosted = boolOr(raw.OpencodeAllowHosted, true)
			}
			if t == TypeWick {
				ins.WickModels = wickModelsFromUser(raw.WickModels)
				ins.WickConfig = wickConfigFromUser(raw.WickConfig)
			}
			out = append(out, ins)
		}
	}
	return out
}

func readList(c userconfig.ProvidersConfig, t Type) []userconfig.ProviderInstance {
	switch t {
	case TypeClaude:
		return c.Claude
	case TypeCodex:
		return c.Codex
	case TypeGemini:
		return c.Gemini
	case TypeOMP:
		return c.OMP
	case TypeOpencode:
		return c.Opencode
	case TypeAgy:
		return c.Agy
	case TypeWick:
		return c.Wick
	}
	return nil
}

func pickList(c *userconfig.ProvidersConfig, t Type) *[]userconfig.ProviderInstance {
	switch t {
	case TypeClaude:
		return &c.Claude
	case TypeCodex:
		return &c.Codex
	case TypeGemini:
		return &c.Gemini
	case TypeOMP:
		return &c.OMP
	case TypeOpencode:
		return &c.Opencode
	case TypeAgy:
		return &c.Agy
	case TypeWick:
		return &c.Wick
	}
	return nil
}

func toUserInstance(ins Instance) userconfig.ProviderInstance {
	raw := userconfig.ProviderInstance{
		Name:              ins.Name,
		BinaryPath:        ins.Binary,
		Disabled:          ins.Disabled,
		ExtraArgs:         ins.ExtraArgs,
		Env:               ins.Env,
		ModelSelect:       ins.ModelSelect,
		DefaultModel:      ins.DefaultModel,
		DefaultEffort:     ins.DefaultEffort,
		Models:            modelsToUser(ins.Models),
		Hooks:             hooksToUser(ins.Hooks),
		Storage:           storageToUser(ins.Storage),
		MaxConcurrent:     ins.MaxConcurrent,
		MemoryMaxMB:       ins.MemoryMaxMB,
		SendMode:          ins.SendMode,
		UseAIRouter:       ins.UseAIRouter,
		AIRouterProvider:  ins.AIRouterProvider,
		AIRouterModels:    ins.AIRouterModels,
		AIRouterAPIKey:    ins.AIRouterAPIKey,
		AIRouterRawConfig: ins.AIRouterRawConfig,
	}
	if ins.CodexConfig != nil {
		raw.SandboxMode = string(ins.CodexConfig.SandboxMode)
	}
	// Persist the RESOLVED account store, never the empty "use default":
	// the default derives from the name, and a rename must not move the
	// instance onto a different (logged-out) account.
	raw.OMPProfile, raw.OpencodeDataDir = accountConfigToUser(ins)
	raw.ExtraMCPServers = ins.ExtraMCPServers
	raw.LiveModels, raw.LiveModelFilter, raw.LiveModelDefault = boolPtr(ins.LiveModels), ins.LiveModelFilter, ins.LiveModelDefault
	raw.RunPerTurn, raw.ServerIdleMinutes, raw.LoadExternalSkills = ins.RunPerTurn, ins.ServerIdleMinutes, ins.LoadExternalSkills
	raw.AutoRetryModel = ins.AutoRetryModel
	raw.IdleCompact, raw.IdleCompactMinutes = ins.IdleCompact, ins.IdleCompactMinutes
	raw.IdleCompactSeconds = ins.IdleCompactSeconds
	raw.IdleCompactTrigger, raw.IdleCompactThreshold = ins.IdleCompactTrigger, ins.IdleCompactThreshold
	raw.IdleCompactScope = ins.IdleCompactScope
	raw.IdleCompactMatch = ins.IdleCompactMatch
	raw.UsageRecord, raw.UsageRecordMinutes = ins.UsageRecord, ins.UsageRecordMinutes
	raw.StripTags = ins.StripTags
	raw.AuthFrom = ins.AuthFrom
	raw.AgyPrivateBrain = ins.AgyPrivateBrain
	raw.OwnerPerms = ins.OwnerPerms
	raw.Failover = failoverToUser(ins.Failover)
	if ins.OpencodeConfig != nil {
		raw.OpencodeModel = ins.OpencodeConfig.Model
		raw.OpencodeAllowHosted = boolPtr(ins.OpencodeConfig.AllowHosted)
	}
	if ins.Type == TypeWick {
		raw.WickModels = wickModelsToUser(ins.WickModels)
		raw.WickConfig = wickConfigToUser(ins.WickConfig)
	}
	return raw
}

// ── CLI model-picker converters ───────────────────────────────────────
//
// Mirror the persisted []userconfig.UserModelEntry to the in-memory
// []ModelEntry. nil-in → nil-out so an unconfigured instance keeps the zero
// value (empty Models → per-type catalog seed).

func modelsFromUser(in []userconfig.UserModelEntry) []ModelEntry {
	if len(in) == 0 {
		return nil
	}
	out := make([]ModelEntry, len(in))
	for i, m := range in {
		out[i] = ModelEntry{ID: m.ID, Desc: m.Desc}
	}
	return out
}

func modelsToUser(in []ModelEntry) []userconfig.UserModelEntry {
	if len(in) == 0 {
		return nil
	}
	out := make([]userconfig.UserModelEntry, len(in))
	for i, m := range in {
		out[i] = userconfig.UserModelEntry{ID: m.ID, Desc: m.Desc}
	}
	return out
}

// ── Wick converters ───────────────────────────────────────────────────
//
// Same persisted↔in-memory mirroring pattern as hooksFromUser /
// storageFromUser: nil-in → nil-out so a fresh instance and an
// unconfigured one share the zero value.

func wickModelsFromUser(in []userconfig.WickModel) []WickModel {
	if len(in) == 0 {
		return nil
	}
	out := make([]WickModel, len(in))
	for i, m := range in {
		out[i] = WickModel{
			ID:                 m.ID,
			Kind:               m.Kind,
			Label:              m.Label,
			Model:              m.Model,
			APIKey:             m.APIKey,
			BaseURL:            m.BaseURL,
			APIFormat:          m.APIFormat,
			MaxOutputTokens:    m.MaxOutputTokens,
			Default:            m.Default,
			Disabled:           m.Disabled,
			GenConfig:          wickGenFromUser(m.GenConfig),
			RawConfig:          m.RawConfig,
			Headers:            m.Headers,
			LiveSet:            m.LiveSet,
			DiscoveryFilter:    m.DiscoveryFilter,
			DefaultVendorModel: m.DefaultVendorModel,
		}
		// Back-compat: entries saved before the LiveSet flag existed marked a
		// live set by a non-empty DiscoveryFilter. Treat those as live so an
		// existing live set doesn't silently degrade into a broken plain model
		// (empty Model). New entries always set LiveSet explicitly.
		if !out[i].LiveSet && out[i].DiscoveryFilter != "" {
			out[i].LiveSet = true
		}
	}
	return out
}

func wickModelsToUser(in []WickModel) []userconfig.WickModel {
	if len(in) == 0 {
		return nil
	}
	out := make([]userconfig.WickModel, len(in))
	for i, m := range in {
		out[i] = userconfig.WickModel{
			ID:                 m.ID,
			Kind:               m.Kind,
			Label:              m.Label,
			Model:              m.Model,
			APIKey:             m.APIKey,
			BaseURL:            m.BaseURL,
			APIFormat:          m.APIFormat,
			MaxOutputTokens:    m.MaxOutputTokens,
			Default:            m.Default,
			Disabled:           m.Disabled,
			GenConfig:          wickGenToUser(m.GenConfig),
			RawConfig:          m.RawConfig,
			Headers:            m.Headers,
			LiveSet:            m.LiveSet,
			DiscoveryFilter:    m.DiscoveryFilter,
			DefaultVendorModel: m.DefaultVendorModel,
		}
	}
	return out
}

func wickConfigFromUser(in *userconfig.WickConfig) *WickConfig {
	if in == nil {
		return nil
	}
	return &WickConfig{
		ShellToolDisabled:     in.ShellToolDisabled,
		HideCapabilities:      in.HideCapabilities,
		StreamDisabled:        in.StreamDisabled,
		CapabilityDisplayMode: in.CapabilityDisplayMode,
		Connectors:            in.Connectors,
		MaxContextTokens:      in.MaxContextTokens,
		MaxTurns:              in.MaxTurns,
		MaxConsecErrors:       in.MaxConsecErrors,
		MaxTurnMinutes:        in.MaxTurnMinutes,
		MaxModelRetries:       in.MaxModelRetries,
		ModelCallTimeoutSec:   in.ModelCallTimeoutSec,
		GenConfig:             wickGenFromUser(in.GenConfig),
		RawConfig:             in.RawConfig,
	}
}

func wickConfigToUser(in *WickConfig) *userconfig.WickConfig {
	if in == nil {
		return nil
	}
	return &userconfig.WickConfig{
		ShellToolDisabled:     in.ShellToolDisabled,
		HideCapabilities:      in.HideCapabilities,
		StreamDisabled:        in.StreamDisabled,
		CapabilityDisplayMode: in.CapabilityDisplayMode,
		Connectors:            in.Connectors,
		MaxContextTokens:      in.MaxContextTokens,
		MaxTurns:              in.MaxTurns,
		MaxConsecErrors:       in.MaxConsecErrors,
		MaxTurnMinutes:        in.MaxTurnMinutes,
		MaxModelRetries:       in.MaxModelRetries,
		ModelCallTimeoutSec:   in.ModelCallTimeoutSec,
		GenConfig:             wickGenToUser(in.GenConfig),
		RawConfig:             in.RawConfig,
	}
}

func wickGenFromUser(in *userconfig.WickGenConfig) *WickGenConfig {
	if in == nil {
		return nil
	}
	return &WickGenConfig{
		Temperature:     in.Temperature,
		TopP:            in.TopP,
		ThinkingBudget:  in.ThinkingBudget,
		ReasoningEffort: in.ReasoningEffort,
		MaxOutputTokens: in.MaxOutputTokens,
	}
}

func wickGenToUser(in *WickGenConfig) *userconfig.WickGenConfig {
	if in == nil {
		return nil
	}
	return &userconfig.WickGenConfig{
		Temperature:     in.Temperature,
		TopP:            in.TopP,
		ThinkingBudget:  in.ThinkingBudget,
		ReasoningEffort: in.ReasoningEffort,
		MaxOutputTokens: in.MaxOutputTokens,
	}
}

// hooksFromUser converts the persisted shape into the in-memory map.
// Nil-in → nil-out so callers see "no hook intent recorded" via the
// same zero value pattern as a fresh Instance.
func hooksFromUser(in map[string]userconfig.HookInstanceConfig) map[string]HookInstanceConfig {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]HookInstanceConfig, len(in))
	for k, v := range in {
		out[k] = HookInstanceConfig{Enabled: v.Enabled}
	}
	return out
}

func storageFromUser(in *userconfig.StorageConfig) *StorageConfig {
	if in == nil {
		return nil
	}
	return &StorageConfig{
		Mode:            in.Mode,
		SyncPath:        in.SyncPath,
		IntervalSeconds: in.IntervalSeconds,
	}
}

func storageToUser(in *StorageConfig) *userconfig.StorageConfig {
	if in == nil {
		return nil
	}
	return &userconfig.StorageConfig{
		Mode:            in.Mode,
		SyncPath:        in.SyncPath,
		IntervalSeconds: in.IntervalSeconds,
	}
}

func hooksToUser(in map[string]HookInstanceConfig) map[string]userconfig.HookInstanceConfig {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]userconfig.HookInstanceConfig, len(in))
	for k, v := range in {
		out[k] = userconfig.HookInstanceConfig{Enabled: v.Enabled}
	}
	return out
}

func isSupported(t Type) bool {
	for _, s := range SupportedTypes() {
		if s == t {
			return true
		}
	}
	return false
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// boolOr reads an optional stored flag: nil (never set) is def.
func boolOr(p *bool, def bool) bool {
	if p == nil {
		return def
	}
	return *p
}

// boolPtr stores a flag explicitly, so an operator's "off" survives a
// default that is "on".
func boolPtr(b bool) *bool { return &b }
