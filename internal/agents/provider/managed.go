package provider

import (
	"path/filepath"

	"github.com/yogasw/wick/internal/agents/provider/managedbin"
	"github.com/yogasw/wick/internal/userconfig"
)

// managed.go connects the provider layer to wick-managed binaries
// (managedbin). Resolution order for an instance:
//
//  1. its Binary override — manual mode, never managed;
//  2. the managed `current` version, when the type is managed and enabled;
//  3. PATH, then the per-OS known install locations.
//
// Spawns go through the same resolver, and MemGuard.Wrap wraps whatever
// path it returns, so a managed binary runs inside the agent memory scope
// exactly like one on PATH. wick never writes to PATH.

func init() {
	managedbin.Default.Root = ManagedBinRoot
	managedbin.Default.KeepVersions = managedKeepVersions
	managedbin.Default.Enabled = func(t string) bool { return ManagedEnabled(Type(t)) }
	managedbin.Default.AutoUpdate = func(t string) bool { return ManagedAutoUpdate(Type(t)) }
}

// ManagedAutoUpdate reports providers.managed_binaries.<t>.auto_update.
func ManagedAutoUpdate(t Type) bool {
	if c := managedConfig(); c != nil {
		if tc, ok := c.Types[string(t)]; ok && tc.AutoUpdate != nil {
			return *tc.AutoUpdate
		}
	}
	return false
}

// SetManagedAutoUpdate saves providers.managed_binaries.<t>.auto_update.
func SetManagedAutoUpdate(t Type, on bool) error {
	configMu.Lock()
	defer configMu.Unlock()
	cfg, err := userconfig.Load(AppName())
	if err != nil {
		return err
	}
	mb := cfg.Providers.ManagedBinaries
	if mb == nil {
		mb = &userconfig.ManagedBinariesConfig{}
	}
	if mb.Types == nil {
		mb.Types = map[string]userconfig.ManagedBinaryType{}
	}
	tc := mb.Types[string(t)]
	tc.AutoUpdate = &on
	mb.Types[string(t)] = tc
	cfg.Providers.ManagedBinaries = mb
	return userconfig.SaveProviders(AppName(), cfg.Providers)
}

// ManagedBinRoot is <wick data dir>/providers/bin, "" when the data dir
// cannot be resolved.
func ManagedBinRoot() string {
	d, err := userconfig.Dir(AppName())
	if err != nil {
		return ""
	}
	return filepath.Join(d, "providers", "bin")
}

func managedConfig() *userconfig.ManagedBinariesConfig {
	cfg, err := userconfig.Load(AppName())
	if err != nil {
		return nil
	}
	return cfg.Providers.ManagedBinaries
}

func managedKeepVersions() int {
	if c := managedConfig(); c != nil && c.KeepVersions != 0 {
		if c.KeepVersions < 0 {
			return 0
		}
		return c.KeepVersions
	}
	return 2
}

// ManagedEnabled reports whether wick manages t's binary: a source is
// registered for it and providers.managed_binaries.<t>.enabled is not false.
func ManagedEnabled(t Type) bool {
	if _, ok := managedbin.Lookup(string(t)); !ok {
		return false
	}
	if c := managedConfig(); c != nil {
		if tc, ok := c.Types[string(t)]; ok && tc.Enabled != nil {
			return *tc.Enabled
		}
	}
	return true
}

// ManagedTypes lists the types wick currently manages (registered + enabled).
func ManagedTypes() []Type {
	var out []Type
	for _, s := range managedbin.Types() {
		if t := Type(s); isSupported(t) && ManagedEnabled(t) {
			out = append(out, t)
		}
	}
	return out
}

// managedPath is the managed binary an instance without override would
// run, when there is one.
func managedPath(ins Instance) (string, bool) {
	if ins.Binary != "" || !ManagedEnabled(ins.Type) {
		return "", false
	}
	p, _, ok := managedbin.Default.CurrentPath(string(ins.Type))
	return p, ok
}

// Binary sources reported by ResolveBinarySource / Status.Source.
const (
	BinSourceOverride = "registry" // instance Binary override (manual path)
	BinSourceManaged  = "managed"  // wick-managed current version
	BinSourcePath     = "path"
	BinSourceScan     = "scan"
	BinSourceMiss     = "miss"
)

// SpawnBinary is the binary a spawner runs now: fn's answer when it has
// one (the current wick-managed version), else the path fixed at build.
func SpawnBinary(fixed string, fn func() string) string {
	if fn != nil {
		if p := fn(); p != "" {
			return p
		}
	}
	return fixed
}
