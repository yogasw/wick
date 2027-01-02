package main

import (
	"regexp"
	"runtime/debug"
	"strings"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
)

// pluginCommit may be set at build time:
//
//	go build -ldflags "-X main.pluginCommit=$(git rev-parse HEAD)"
//
// Without it the Go toolchain's VCS stamp (vcs.revision) is used.
var pluginCommit string

// repairCapability tells Gate this plugin build handles the "repair" owner
// request; Gate never sends it to a device that does not report it.
const repairCapability = "repair"

var commitPattern = regexp.MustCompile(`^[0-9a-f]{7,40}$`)

// commitInVersion finds a commit in a version label such as
// "0.1.771+3f2a9c1", "v0.1.771-4-g3f2a9c1d" or "0.1.771 (3f2a9c1)".
var commitInVersion = regexp.MustCompile(`(?:\+|-g|\(|\s|commit[ =:])([0-9a-f]{7,40})\b`)

func readPluginCommit(stamped string, info *debug.BuildInfo) string {
	if c := strings.ToLower(strings.TrimSpace(stamped)); commitPattern.MatchString(c) {
		return c
	}
	if info == nil {
		return ""
	}
	var rev string
	var dirty bool
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = strings.ToLower(strings.TrimSpace(s.Value))
		case "vcs.modified":
			dirty = s.Value == "true"
		}
	}
	if !commitPattern.MatchString(rev) {
		return ""
	}
	if dirty {
		return rev + "-dirty"
	}
	return rev
}

// pluginBuildCommit is the commit this plugin binary was built from, or "".
func pluginBuildCommit() string {
	info, _ := debug.ReadBuildInfo()
	return readPluginCommit(pluginCommit, info)
}

// coreCommitFromVersion extracts a commit from the core version label, or "".
func coreCommitFromVersion(version string) string {
	if m := commitInVersion.FindStringSubmatch(strings.ToLower(version)); m != nil {
		return m[1]
	}
	return ""
}

// deviceBuild is the advisory build report sent with the heartbeat.
func deviceBuild(coreVersion string) nodeclient.DeviceBuild {
	return nodeclient.DeviceBuild{
		CoreVersion:  strings.TrimSpace(coreVersion),
		CoreCommit:   coreCommitFromVersion(coreVersion),
		PluginCommit: pluginBuildCommit(),
		Capabilities: []string{repairCapability},
	}
}

// versionMatches reports whether a reported version/commit satisfies a
// target ref: a commit (prefix match either way) or a version tag
// (leading "v" ignored). An empty target always matches.
func versionMatches(target, version, commit string) bool {
	target = strings.ToLower(strings.TrimSpace(target))
	if target == "" {
		return true
	}
	commit = strings.TrimSuffix(strings.ToLower(commit), "-dirty")
	if commitPattern.MatchString(target) && commit != "" {
		return strings.HasPrefix(commit, target) || strings.HasPrefix(target, commit)
	}
	v := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(version)), "v")
	t := strings.TrimPrefix(target, "v")
	return v != "" && (v == t || strings.HasPrefix(v, t+"+"))
}
