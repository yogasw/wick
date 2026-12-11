package agy

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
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

// member is the executable's name inside the archive.
func member(h managedbin.Host) string {
	if h.OS == "windows" {
		return "antigravity.exe"
	}
	return "antigravity"
}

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
	f, err := os.Open(downloaded)
	if err != nil {
		return err
	}
	defer f.Close()
	var head [2]byte
	if _, err := io.ReadFull(f, head[:]); err != nil {
		return err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if head[0] == 0x1f && head[1] == 0x8b {
		return untarMember(f, dest)
	}
	if head[0] == 'P' && head[1] == 'K' {
		st, err := f.Stat()
		if err != nil {
			return err
		}
		return unzipMember(f, st.Size(), dest)
	}
	return errors.New("unknown archive format")
}

func isMember(name string) bool {
	b := path.Base(name)
	return b == "antigravity" || b == "antigravity.exe" || b == "agy" || b == "agy.exe"
}

func writeMember(r io.Reader, dest string) error {
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o700)
	if err != nil {
		return err
	}
	n, err := io.Copy(out, io.LimitReader(r, managedbin.MaxDownloadBytes+1))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil && n > managedbin.MaxDownloadBytes {
		err = errors.New("archive member exceeds the size limit")
	}
	return err
}

func untarMember(r io.Reader, dest string) error {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return errors.New("archive has no antigravity executable")
		}
		if err != nil {
			return err
		}
		if hdr.Typeflag == tar.TypeReg && isMember(hdr.Name) {
			return writeMember(tr, dest)
		}
	}
}

func unzipMember(r io.ReaderAt, size int64, dest string) error {
	zr, err := zip.NewReader(r, size)
	if err != nil {
		return err
	}
	for _, zf := range zr.File {
		if !zf.FileInfo().IsDir() && isMember(zf.Name) {
			rc, err := zf.Open()
			if err != nil {
				return err
			}
			defer rc.Close()
			return writeMember(rc, dest)
		}
	}
	return errors.New("archive has no antigravity executable")
}

// CrossCheck: the release ships no checksum file; the GitHub API digest
// managedbin already verifies is the only one published.
func (releaseSource) CrossCheck(context.Context, managedbin.Fetcher, managedbin.Release, managedbin.Asset, string) error {
	return nil
}

func (releaseSource) Contract() managedbin.VersionContract {
	return managedbin.VersionContract{Args: []string{"--version"}, Parse: managedbin.FirstSemver}
}
