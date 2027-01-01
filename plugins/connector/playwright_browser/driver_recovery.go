package main

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/playwright-community/playwright-go"
	"github.com/yogasw/wick/pkg/safeexec"
)

// The old upstream driver ZIP CDN was retired. Assemble the exact driver
// version required by playwright-go from the official npm package instead.
// Never replace a user-supplied driver directory automatically.
func ensureDriverBundleLocked() error {
	d, err := playwright.NewDriver()
	if err != nil {
		return err
	}
	if driverVersionOK(d.Command("--version"), d.Version) {
		return nil
	}
	if os.Getenv("PLAYWRIGHT_DRIVER_PATH") != "" || os.Getenv("PLAYWRIGHT_DOWNLOAD_HOST") != "" {
		return playwright.Install(&playwright.RunOptions{SkipInstallBrowsers: true})
	}
	dir, err := driverCacheDir(d.Version)
	if err != nil {
		return err
	}
	if err := repairDriverBundle(dir, d.Version); err != nil {
		return fmt.Errorf("repair Playwright driver %s: %w", d.Version, err)
	}
	if !driverVersionOK(d.Command("--version"), d.Version) {
		return fmt.Errorf("repaired Playwright driver %s failed version validation", d.Version)
	}
	log.Printf("playwright: recovered driver %s from npm", d.Version)
	return nil
}

func driverVersionOK(cmd *exec.Cmd, version string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	probe := safeexec.CommandContext(ctx, cmd.Path, cmd.Args[1:]...)
	probe.Env = probe.Environ()
	out, err := probe.Output()
	return err == nil && strings.TrimSpace(string(out)) == "Version "+version
}

func driverCacheDir(version string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	var cache string
	switch runtime.GOOS {
	case "linux":
		cache = filepath.Join(home, ".cache")
	case "darwin":
		cache = filepath.Join(home, "Library", "Caches")
	case "windows":
		cache = filepath.Join(home, "AppData", "Local")
	default:
		return "", fmt.Errorf("unsupported Playwright driver OS %s", runtime.GOOS)
	}
	return filepath.Join(cache, "ms-playwright-go", version), nil
}

func repairDriverBundle(dir, version string) error {
	nodeName := "node"
	if runtime.GOOS == "windows" {
		nodeName = "node.exe"
	}
	node := os.Getenv("PLAYWRIGHT_NODEJS_PATH")
	if node == "" {
		var err error
		node, err = safeexec.LookPath(nodeName)
		if err != nil {
			node = filepath.Join(dir, nodeName)
		}
	}
	node, err := filepath.Abs(node)
	if err != nil {
		return err
	}
	if _, err := os.Stat(node); err != nil {
		return fmt.Errorf("Node.js is required for npm driver recovery; install Node.js or set PLAYWRIGHT_NODEJS_PATH: %w", err)
	}
	parent := filepath.Dir(dir)
	if err := os.MkdirAll(parent, 0755); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(parent, ".driver-repair-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	// Copy rather than link: the cache must remain valid even if the system
	// Node path changes, or the old bundled driver is replaced.
	if os.Getenv("PLAYWRIGHT_NODEJS_PATH") == "" {
		if err := copyDriverNode(node, filepath.Join(stage, nodeName)); err != nil {
			return err
		}
		node = filepath.Join(stage, nodeName)
	}
	url := "https://registry.npmjs.org/playwright-core/-/playwright-core-" + version + ".tgz"
	client := &http.Client{Timeout: 45 * time.Second}
	var downloadErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt) * time.Second)
		}
		// Remove only our private staging directory's package, never a live cache.
		if err := os.RemoveAll(filepath.Join(stage, "package")); err != nil {
			return err
		}
		downloadErr = downloadDriverPackage(client, url, stage)
		if downloadErr == nil {
			break
		}
	}
	if downloadErr != nil {
		return downloadErr
	}
	verify := safeexec.Command(node, filepath.Join(stage, "package", "cli.js"), "--version")
	verify.Env = verify.Environ()
	if !driverVersionOK(verify, version) {
		return fmt.Errorf("npm package or Node.js failed exact driver version validation")
	}

	// Keep the old cache intact until the new bundle is validated. If the
	// publish fails, restore the old cache. Never delete other driver versions.
	backup, err := os.MkdirTemp(parent, ".driver-backup-")
	if err != nil {
		return err
	}
	defer os.Remove(backup)
	old := filepath.Join(backup, "previous")
	if err := os.Rename(dir, old); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := os.Rename(stage, dir); err != nil {
		if _, statErr := os.Stat(old); statErr == nil {
			if restoreErr := os.Rename(old, dir); restoreErr != nil {
				return errors.Join(err, fmt.Errorf("restore driver backup at %s: %w", old, restoreErr))
			}
		}
		return err
	}
	return os.RemoveAll(old)
}

func copyDriverNode(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0755)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	return errors.Join(copyErr, out.Close())
}

func downloadDriverPackage(client *http.Client, url, dir string) error {
	resp, err := client.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("npm driver download: HTTP %d", resp.StatusCode)
	}
	gz, err := gzip.NewReader(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return err
	}
	defer gz.Close()
	return extractDriverPackage(gz, dir)
}

// Only regular files and directories inside package/ are accepted. Bound
// unpacked bytes so a damaged response cannot consume an unlimited disk.
func extractDriverPackage(r io.Reader, dir string) error {
	tr := tar.NewReader(r)
	var total int64
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		name := strings.TrimSuffix(h.Name, "/")
		if !filepath.IsLocal(filepath.FromSlash(name)) || strings.Contains(name, "\\") ||
			(name != "package" && !strings.HasPrefix(name, "package/")) ||
			filepath.ToSlash(filepath.Clean(filepath.FromSlash(name))) != name {
			return fmt.Errorf("unsafe npm driver entry %q", h.Name)
		}
		dst := filepath.Join(dir, filepath.FromSlash(name))
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(dst, 0755); err != nil {
				return err
			}
		case tar.TypeReg:
			if h.Size < 0 || h.Size > (128<<20)-total {
				return fmt.Errorf("npm driver exceeds extraction size limit")
			}
			total += h.Size
			if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
				return err
			}
			f, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
			if err != nil {
				return err
			}
			_, err = io.CopyN(f, tr, h.Size)
			if err := errors.Join(err, f.Close()); err != nil {
				return err
			}
		default:
			return fmt.Errorf("unsupported npm driver entry %q", h.Name)
		}
	}
}
