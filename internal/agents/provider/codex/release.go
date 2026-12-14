package codex

import (
	"context"
	"fmt"
	"path"
	"strings"

	"github.com/yogasw/wick/internal/agents/provider/managedbin"
)

// release.go is codex's managed-binary source: GitHub openai/codex
// (tags "rust-v<semver>"), one archive per target triple
// (codex-<x86_64|aarch64>-unknown-linux-musl.tar.gz, -apple-darwin.tar.gz,
// -pc-windows-msvc.exe.zip) holding an executable named after the triple.

func init() {
	managedbin.Register("codex", releaseSource{})
}

type releaseSource struct{}

func (releaseSource) Binary() string { return "codex" }
func (releaseSource) Repo() string   { return "openai/codex" }

func triple(h managedbin.Host) (string, error) {
	arch := map[string]string{"x64": "x86_64", "arm64": "aarch64"}[h.Arch]
	if arch == "" {
		return "", fmt.Errorf("codex publishes no build for %s", h.Arch)
	}
	switch h.OS {
	case "linux":
		return arch + "-unknown-linux-musl", nil
	case "darwin":
		return arch + "-apple-darwin", nil
	case "windows":
		return arch + "-pc-windows-msvc", nil
	}
	return "", fmt.Errorf("managed codex is not supported on %s", h.OS)
}

func (releaseSource) PickAsset(h managedbin.Host, assets []managedbin.Asset) (managedbin.Asset, error) {
	t, err := triple(h)
	if err != nil {
		return managedbin.Asset{}, err
	}
	want := "codex-" + t + ".tar.gz"
	if h.OS == "windows" {
		want = "codex-" + t + ".exe.zip"
	}
	for _, a := range assets {
		if a.Name == want {
			return a, nil
		}
	}
	return managedbin.Asset{}, fmt.Errorf("release has no %s asset", want)
}

func (releaseSource) Unpack(downloaded, dest string) error {
	return managedbin.UnpackMember(downloaded, dest, func(name string) bool {
		b := path.Base(name)
		return b == "codex" || b == "codex.exe" ||
			(strings.HasPrefix(b, "codex-") && !containsAny(b, "app-server", "exec", "responses", "command", "sandbox", "code-mode"))
	})
}

func containsAny(s string, subs ...string) bool {
	for _, x := range subs {
		if strings.Contains(s, x) {
			return true
		}
	}
	return false
}

// CrossCheck: the GitHub API digest managedbin verifies is enough here.
func (releaseSource) CrossCheck(context.Context, managedbin.Fetcher, managedbin.Release, managedbin.Asset, string) error {
	return nil
}

func (releaseSource) Contract() managedbin.VersionContract {
	return managedbin.VersionContract{Args: []string{"--version"}, Parse: managedbin.FirstSemver}
}
