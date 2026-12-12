package agy

import (
	"context"
	"fmt"
	"path"

	"github.com/yogasw/wick/internal/agents/provider/managedbin"
)

// release.go is agy's managed-binary source: GitHub
// google-antigravity/antigravity-cli, one archive per platform
// (agy_cli_<os>_<arch>[_musl].tar.gz, .zip on Windows) holding a single
// executable named "antigravity" (the official installer aliases it agy).

func init() {
	managedbin.Register("agy", releaseSource{})
}

type releaseSource struct{}

func (releaseSource) Binary() string { return "agy" }
func (releaseSource) Repo() string   { return "google-antigravity/antigravity-cli" }

func assetName(h managedbin.Host) (string, error) {
	if h.Arch != "x64" && h.Arch != "arm64" {
		return "", fmt.Errorf("agy publishes no build for %s", h.Arch)
	}
	switch h.OS {
	case "linux":
		name := "agy_cli_linux_" + h.Arch
		if h.Musl {
			name += "_musl"
		}
		return name + ".tar.gz", nil
	case "darwin":
		return "agy_cli_mac_" + h.Arch + ".tar.gz", nil
	case "windows":
		return "agy_cli_windows_" + h.Arch + ".zip", nil
	}
	return "", fmt.Errorf("managed agy is not supported on %s", h.OS)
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

// Unpack extracts the antigravity executable from the tar.gz / zip.
func (releaseSource) Unpack(downloaded, dest string) error {
	return managedbin.UnpackMember(downloaded, dest, isMember)
}

func isMember(name string) bool {
	b := path.Base(name)
	return b == "antigravity" || b == "antigravity.exe" || b == "agy" || b == "agy.exe"
}

// CrossCheck: the release ships no checksum file; the GitHub API digest
// managedbin already verifies is the only one published.
func (releaseSource) CrossCheck(context.Context, managedbin.Fetcher, managedbin.Release, managedbin.Asset, string) error {
	return nil
}

func (releaseSource) Contract() managedbin.VersionContract {
	return managedbin.VersionContract{Args: []string{"--version"}, Parse: managedbin.FirstSemver}
}
