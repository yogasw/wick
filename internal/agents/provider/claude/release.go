package claude

import (
	"context"
	"fmt"
	"path"

	"github.com/yogasw/wick/internal/agents/provider/managedbin"
)

// release.go is claude's managed-binary source: GitHub
// anthropics/claude-code, one archive per platform
// (claude-<linux|darwin|win32>-<x64|arm64>[-musl].tar.gz, .zip on Windows)
// holding the native `claude` executable.

func init() {
	managedbin.Register("claude", releaseSource{})
}

type releaseSource struct{}

func (releaseSource) Binary() string { return "claude" }
func (releaseSource) Repo() string   { return "anthropics/claude-code" }

func assetName(h managedbin.Host) (string, error) {
	if h.Arch != "x64" && h.Arch != "arm64" {
		return "", fmt.Errorf("claude publishes no build for %s", h.Arch)
	}
	switch h.OS {
	case "linux":
		name := "claude-linux-" + h.Arch
		if h.Musl {
			name += "-musl"
		}
		return name + ".tar.gz", nil
	case "darwin":
		return "claude-darwin-" + h.Arch + ".tar.gz", nil
	case "windows":
		return "claude-win32-" + h.Arch + ".zip", nil
	}
	return "", fmt.Errorf("managed claude is not supported on %s", h.OS)
}

func (releaseSource) PickAsset(h managedbin.Host, assets []managedbin.Asset) (managedbin.Asset, error) {
	want, err := assetName(h)
	if err != nil {
		return managedbin.Asset{}, err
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
		return b == "claude" || b == "claude.exe"
	})
}

// CrossCheck: the GitHub API digest managedbin verifies is enough here.
func (releaseSource) CrossCheck(context.Context, managedbin.Fetcher, managedbin.Release, managedbin.Asset, string) error {
	return nil
}

func (releaseSource) Contract() managedbin.VersionContract {
	return managedbin.VersionContract{Args: []string{"--version"}, Parse: managedbin.FirstSemver}
}
