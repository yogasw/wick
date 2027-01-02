//go:build linux && !android

package snapshotstream

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"

	"golang.org/x/sys/unix"
)

// JoinChunkCache retains only verified ciphertext chunks for one independently
// authorized immutable manifest. The caller must provide a dedicated private
// persistent directory, serialize the job, enforce its storage quota and
// independently authorize every read and final import.
type JoinChunkCache struct {
	dir      string
	manifest ChunkManifest
	digest   string
}

func NewJoinChunkCache(dir string, intent BaselineIntent, manifest ChunkManifest, expectedDigest string) (*JoinChunkCache, error) {
	if err := VerifyPreparedChunkManifest(intent, manifest, expectedDigest); err != nil {
		return nil, err
	}
	if _, err := baselineDir(filepath.Join(dir, ".check")); err != nil {
		return nil, err
	}
	var st unix.Stat_t
	if unix.Lstat(dir, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFDIR || st.Uid != uint32(os.Geteuid()) || st.Mode&0777 != 0700 {
		return nil, errors.New("unprotected Join cache")
	}
	manifest.ChunkSHA256s = append([]string(nil), manifest.ChunkSHA256s...)
	return &JoinChunkCache{dir: dir, manifest: manifest, digest: expectedDigest}, nil
}
func (c *JoinChunkCache) request(index int) (ImmutableChunkRequest, error) {
	if c == nil || index < 0 || index >= len(c.manifest.ChunkSHA256s) {
		return ImmutableChunkRequest{}, errors.New("invalid Join chunk index")
	}
	return immutableChunkRequest(c.manifest, c.digest, index)
}

// Request returns the exact manifest-pinned request for one chunk, so a bulk
// reader can ask for a range and still verify each chunk locally.
func (c *JoinChunkCache) Request(index int) (ImmutableChunkRequest, error) { return c.request(index) }
func (c *JoinChunkCache) path(index int) string {
	return filepath.Join(c.dir, c.digest+"-"+strconv.Itoa(index)+".cipher")
}
func (c *JoinChunkCache) read(ctx context.Context, e ImmutableChunkRequest) ([]byte, error) {
	fd, err := unix.Open(c.path(e.Index), unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), "join-cipher")
	defer f.Close()
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Mode&0777 != 0600 || st.Uid != uint32(os.Geteuid()) || st.Nlink != 1 || st.Size != e.Bytes {
		return nil, errors.New("invalid cached Join chunk")
	}
	data, err := io.ReadAll(io.LimitReader(cancelReader{ctx, f}, e.Bytes+1))
	if err != nil || int64(len(data)) != e.Bytes {
		return nil, errors.New("short Join chunk")
	}
	h := sha256.Sum256(data)
	if hex.EncodeToString(h[:]) != e.SHA256 {
		return nil, errors.New("cached Join chunk digest mismatch")
	}
	return data, nil
}

// Step stores one exact missing chunk atomically, or verifies the existing
// cached ciphertext without contacting storage again. Corrupted existing
// files fail closed and are not overwritten.
func (c *JoinChunkCache) Step(ctx context.Context, index int, authorize func(context.Context) error, open OpenImmutableChunk) (created bool, err error) {
	e, err := c.request(index)
	if err != nil || authorize == nil || open == nil {
		return false, errors.New("invalid Join cache dependencies")
	}
	if err = authorize(ctx); err != nil {
		return false, err
	}
	if _, err = c.read(ctx, e); err == nil {
		return false, authorize(ctx)
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	r, err := open(ctx, e)
	if err != nil {
		return false, err
	}
	if r == nil {
		return false, errors.New("Join chunk unavailable")
	}
	data, readErr := io.ReadAll(io.LimitReader(cancelReader{ctx, r}, e.Bytes+1))
	if err = errors.Join(readErr, r.Close()); err != nil {
		return false, err
	}
	h := sha256.Sum256(data)
	if int64(len(data)) != e.Bytes || hex.EncodeToString(h[:]) != e.SHA256 {
		return false, errors.New("Join chunk digest mismatch")
	}
	if err = authorize(ctx); err != nil {
		return false, err
	}
	f, err := os.CreateTemp(c.dir, ".join-cipher-")
	if err != nil {
		return false, err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if err = f.Chmod(0600); err != nil {
		return false, err
	}
	if n, e := f.Write(data); e != nil || n != len(data) {
		return false, errors.New("Join cache write failed")
	}
	if err = f.Sync(); err != nil {
		return false, err
	}
	if err = f.Close(); err != nil {
		return false, err
	}
	if err = ctx.Err(); err != nil {
		return false, err
	}
	if err = authorize(ctx); err != nil {
		return false, err
	}
	if err = unix.Renameat2(unix.AT_FDCWD, f.Name(), unix.AT_FDCWD, c.path(index), unix.RENAME_NOREPLACE); err != nil {
		return false, err
	}
	d, err := os.Open(c.dir)
	if err != nil {
		return false, err
	}
	defer d.Close()
	if err = d.Sync(); err != nil {
		return false, err
	}
	return true, nil
}

// Open implements the local-only verified chunk reader for the subsequent
// full manifest, AEAD and SQLite integrity validation. It cannot open any
// path supplied by a caller or different manifest.
func (c *JoinChunkCache) Open(ctx context.Context, e ImmutableChunkRequest) (io.ReadCloser, error) {
	expected, err := c.request(e.Index)
	if err != nil || expected != e {
		return nil, errors.New("Join cached scope mismatch")
	}
	data, err := c.read(ctx, e)
	if err != nil {
		return nil, err
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}
func (c *JoinChunkCache) Progress(ctx context.Context) (count int, verifiedBytes int64, err error) {
	count, verifiedBytes, _, err = c.Scan(ctx)
	return
}

// Scan hashes every retained chunk once and returns exact missing indices.
// Callers still use Step for each missing chunk and Open for final restore,
// both of which revalidate content and authorization.
func (c *JoinChunkCache) Scan(ctx context.Context) (count int, verifiedBytes int64, missing []int, err error) {
	if c == nil {
		return 0, 0, nil, errors.New("Join cache unavailable")
	}
	for i := range c.manifest.ChunkSHA256s {
		e, err := c.request(i)
		if err != nil {
			return count, verifiedBytes, missing, err
		}
		_, err = c.read(ctx, e)
		if errors.Is(err, os.ErrNotExist) {
			missing = append(missing, i)
			continue
		}
		if err != nil {
			return count, verifiedBytes, missing, err
		}
		count++
		verifiedBytes += e.Bytes
	}
	return
}
