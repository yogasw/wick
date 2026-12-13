package main

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
)

var installLock sync.Mutex
var safeTag = regexp.MustCompile("^[[:alnum:]][[:alnum:]._-]{0,79}$")

const sizeLimit = 256 << 20

type releaseAsset struct {
	Name, Digest string
	URL          string `json:"browser_download_url"`
}
type clientRelease struct {
	Tag    string `json:"tag_name"`
	Assets []releaseAsset
}

func clientName(provider string) string {
	n := "tunnel-client"
	if provider == "cloudflare" {
		n = "cloudflared"
	}
	if runtime.GOOS == "windows" {
		n += ".exe"
	}
	return n
}
func managedBinary(dir, provider string) string {
	if provider != "cloudflare" && provider != "openai-mcp" {
		return ""
	}
	base := filepath.Join(dir, "bin", provider)
	b, e := os.ReadFile(filepath.Join(base, "current"))
	if e != nil || !safeTag.Match(b) {
		return ""
	}
	p := filepath.Join(base, string(b), clientName(provider))
	if s, e := os.Stat(p); e == nil && s.Mode().IsRegular() {
		return p
	}
	return ""
}
func releaseTarget(provider, tag string) (repo, name string, err error) {
	platform := runtime.GOOS + "-" + runtime.GOARCH
	switch provider {
	case "openai-mcp":
		return "openai/tunnel-client", "tunnel-client-" + tag + "-" + platform + ".zip", nil
	case "cloudflare":
		ext := ""
		switch runtime.GOOS {
		case "linux":
		case "windows":
			ext = ".exe"
		case "darwin":
			ext = ".tgz"
		default:
			return "", "", fmt.Errorf("no published Cloudflare binary for %s", platform)
		}
		return "cloudflare/cloudflared", "cloudflared-" + platform + ext, nil
	}
	return "", "", errors.New("unknown tunnel provider")
}

func fetchReleaseFile(ctx context.Context, u string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return nil, err
	}
	client := http.Client{Timeout: 4 * time.Minute, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		h := req.URL.Hostname()
		if len(via) > 6 || req.URL.Scheme != "https" || !(h == "github.com" || strings.HasSuffix(h, ".githubusercontent.com")) {
			return errors.New("unexpected release redirect")
		}
		return nil
	}}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != 200 {
		resp.Body.Close()
		return nil, fmt.Errorf("release server returned HTTP %d", resp.StatusCode)
	}
	return resp, nil
}

func installProviderClient(ctx context.Context, dir, provider string) (string, error) {
	installLock.Lock()
	defer installLock.Unlock()
	repo, _, err := releaseTarget(provider, "")
	if err != nil {
		return "", err
	}
	resp, err := fetchReleaseFile(ctx, "https://api.github.com/repos/"+repo+"/releases/latest")
	if err != nil {
		return "", err
	}
	var r clientRelease
	err = json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&r)
	resp.Body.Close()
	if err != nil {
		return "", err
	}
	if !safeTag.MatchString(r.Tag) {
		return "", errors.New("invalid release tag")
	}
	_, name, _ := releaseTarget(provider, r.Tag)
	for _, a := range r.Assets {
		if a.Name != name {
			continue
		}
		expected := "https://github.com/" + repo + "/releases/download/" + url.PathEscape(r.Tag) + "/" + name
		digest, err := hex.DecodeString(strings.TrimPrefix(a.Digest, "sha256:"))
		if err != nil || len(digest) != 32 || !strings.HasPrefix(a.Digest, "sha256:") || a.URL != expected {
			return "", errors.New("release asset identity or digest unavailable")
		}
		return installAsset(ctx, dir, provider, r.Tag, a)
	}
	return "", fmt.Errorf("official release %s has no %s asset for %s/%s", r.Tag, provider, runtime.GOOS, runtime.GOARCH)
}
func installAsset(ctx context.Context, dir, provider, tag string, a releaseAsset) (string, error) {
	base := filepath.Join(dir, "bin", provider)
	if err := os.MkdirAll(base, 0700); err != nil {
		return "", err
	}
	stage, err := os.MkdirTemp(base, ".install-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(stage)
	resp, err := fetchReleaseFile(ctx, a.URL)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	archive := filepath.Join(stage, "asset")
	f, err := os.Create(archive)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, sizeLimit+1))
	cerr := f.Close()
	if err != nil {
		return "", err
	}
	if cerr != nil {
		return "", cerr
	}
	if n > sizeLimit || fmt.Sprintf("sha256:%x", h.Sum(nil)) != a.Digest {
		return "", errors.New("release checksum or size mismatch")
	}
	target := clientName(provider)
	switch {
	case strings.HasSuffix(a.Name, ".zip"):
		z, err := zip.OpenReader(archive)
		if err != nil {
			return "", err
		}
		defer z.Close()
		for _, entry := range z.File {
			name := path.Base(entry.Name)
			if name != target && name != "cloudflared" && name != "cloudflared.exe" && name != "cloudflared-manifest.json" && name != "LICENSE" && name != "NOTICE" {
				continue
			}
			if !entry.Mode().IsRegular() {
				return "", errors.New("invalid release archive entry")
			}
			rc, err := entry.Open()
			if err != nil {
				return "", err
			}
			err = writeMember(stage, name, rc)
			rc.Close()
			if err != nil {
				return "", err
			}
		}
	case strings.HasSuffix(a.Name, ".tgz"):
		f, err := os.Open(archive)
		if err != nil {
			return "", err
		}
		defer f.Close()
		gz, err := gzip.NewReader(f)
		if err != nil {
			return "", err
		}
		defer gz.Close()
		tr := tar.NewReader(io.LimitReader(gz, sizeLimit+1))
		for {
			hdr, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				return "", err
			}
			if path.Base(hdr.Name) == target && hdr.Typeflag == tar.TypeReg {
				if err = writeMember(stage, target, tr); err != nil {
					return "", err
				}
				break
			}
		}
	default:
		if err = os.Rename(archive, filepath.Join(stage, target)); err != nil {
			return "", err
		}
	}
	os.Remove(archive)
	if err = os.Chmod(filepath.Join(stage, target), 0700); err != nil {
		return "", err
	}
	// Publish immutable installations and switch the pointer only after extraction.
	version := tag + "-" + strings.TrimPrefix(a.Digest, "sha256:")[:12]
	final := filepath.Join(base, version)
	if _, err = os.Stat(final); os.IsNotExist(err) {
		if err = os.Rename(stage, final); err != nil {
			return "", err
		}
	} else if err != nil {
		return "", err
	}
	p, err := os.CreateTemp(base, ".current-")
	if err != nil {
		return "", err
	}
	defer os.Remove(p.Name())
	_, err = p.WriteString(version)
	closeErr := p.Close()
	if err != nil {
		return "", err
	}
	if closeErr != nil {
		return "", closeErr
	}
	if err = os.Rename(p.Name(), filepath.Join(base, "current")); err != nil {
		return "", err
	}
	return filepath.Join(final, target), nil
}
func writeMember(dir, name string, in io.Reader) error {
	f, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0700)
	if err != nil {
		return err
	}
	n, err := io.Copy(f, io.LimitReader(in, sizeLimit+1))
	ce := f.Close()
	if err != nil {
		return err
	}
	if n > sizeLimit {
		return errors.New("archive member too large")
	}
	return ce
}
