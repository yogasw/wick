package main

import (
	"runtime/debug"
	"testing"
)

func TestReadPluginCommit(t *testing.T) {
	info := &debug.BuildInfo{Settings: []debug.BuildSetting{{Key: "vcs.revision", Value: "ABCDEF1234567"}, {Key: "vcs.modified", Value: "true"}}}
	if got := readPluginCommit("", info); got != "abcdef1234567-dirty" {
		t.Fatalf("vcs commit = %q", got)
	}
	if got := readPluginCommit("1234567", info); got != "1234567" {
		t.Fatalf("ldflags commit = %q", got)
	}
	if got := readPluginCommit("not-a-sha", nil); got != "" {
		t.Fatalf("invalid stamp accepted: %q", got)
	}
	if got := readPluginCommit("", &debug.BuildInfo{Settings: []debug.BuildSetting{{Key: "vcs.revision", Value: "$(id)"}}}); got != "" {
		t.Fatalf("invalid revision accepted: %q", got)
	}
}

func TestCoreCommitFromVersion(t *testing.T) {
	for v, want := range map[string]string{"0.1.771+3f2a9c1": "3f2a9c1", "v0.1.771-4-g3f2a9c1d": "3f2a9c1d", "0.1.771 (3f2a9c1)": "3f2a9c1", "0.1.771": "", "": ""} {
		if got := coreCommitFromVersion(v); got != want {
			t.Errorf("%q -> %q want %q", v, got, want)
		}
	}
}

func TestVersionMatches(t *testing.T) {
	cases := []struct {
		target, version, commit string
		want                    bool
	}{
		{"", "0.1.1", "", true},
		{"v0.1.771", "0.1.771", "", true},
		{"0.1.771", "0.1.771+abc1234", "abc1234", true},
		{"0.1.772", "0.1.771", "", false},
		{"abc1234", "0.1.771", "abc1234def", true},
		{"abc1234def0", "0.1.771", "abc1234-dirty", true},
		{"abc1234", "0.1.771", "", false},
		{"fff0000", "0.1.771", "abc1234", false},
	}
	for _, c := range cases {
		if got := versionMatches(c.target, c.version, c.commit); got != c.want {
			t.Errorf("%+v -> %v", c, got)
		}
	}
	b := deviceBuild("0.1.9+abc1234")
	if b.CoreCommit != "abc1234" || len(b.Capabilities) != 1 || b.Capabilities[0] != repairCapability {
		t.Fatalf("build = %+v", b)
	}
}
