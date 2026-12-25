package pqwrap

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// keyFiles are published in this order. private.key is the exclusive claim:
// whoever links it first owns the key set, the others wait for its bundle.
var keyFiles = []string{"private.key", "public.key", "bundle"}

// Ensure publishes a complete key directory atomically. Concurrent starters
// must all read the same winning key. Never repair a partially lost key set.
// An existing but EMPTY directory (a container volume mount point, or one an
// operator created ahead of time) is provisioned in place. A database bound
// to another key still refuses it, see pqstore.Bind.
func Ensure(dir string) (Protector, error) {
	if RemoteRequired() {
		return Protector{}, ErrRemoteLocked
	}
	st, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		if err := provision(dir); err != nil {
			return Protector{}, err
		}
		st, err = os.Lstat(dir)
	} else if err == nil && st.IsDir() {
		state, stateErr := inspectDir(dir)
		if stateErr != nil {
			return Protector{}, stateErr
		}
		switch state {
		case dirEmpty:
			if err := provisionInto(dir); err != nil {
				return Protector{}, err
			}
			st, err = os.Lstat(dir)
		case dirPublishing:
			if err := waitForBundle(dir); err != nil {
				return Protector{}, err
			}
		}
	}
	if err != nil {
		return Protector{}, err
	}
	if !st.IsDir() || (runtime.GOOS != "windows" && st.Mode().Perm()&0077 != 0) {
		return Protector{}, errors.New("Wick PQ requires an owner-only directory")
	}
	return FromFiles(filepath.Join(dir, "private.key"), filepath.Join(dir, "bundle"))
}

func provision(dir string) (err error) {
	parent := filepath.Dir(dir)
	if err := os.MkdirAll(parent, 0700); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(parent, ".pq-")
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, os.RemoveAll(tmp))
	}()
	if err := generateSet(tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, dir); err != nil {
		if _, statErr := os.Lstat(dir); statErr != nil {
			return fmt.Errorf("publish Wick PQ keys: %w", err)
		}
	}
	return nil
}

func generateSet(dir string) error {
	private := filepath.Join(dir, "private.key")
	public := filepath.Join(dir, "public.key")
	if err := generate(private); err != nil {
		return err
	}
	if err := exportPublic(private, public); err != nil {
		return err
	}
	return createBundle(public, filepath.Join(dir, "bundle"))
}

type dirState int

const (
	dirInUse      dirState = iota // holds a key set (complete or not): load it as is
	dirEmpty                      // nothing but our own staging leftovers: provision
	dirPublishing                 // another starter linked private.key, bundle pending
)

// inspectDir classifies an existing key directory. Entries starting with
// ".pq-" are private staging directories of a concurrent or crashed starter.
func inspectDir(dir string) (dirState, error) {
	f, err := os.Open(dir)
	if err != nil {
		return dirInUse, err
	}
	names, err := f.Readdirnames(-1)
	if err := errors.Join(err, f.Close()); err != nil {
		return dirInUse, err
	}
	var staging, key, bundle, other bool
	for _, name := range names {
		switch {
		case strings.HasPrefix(name, ".pq-"):
			staging = true
		case name == "private.key":
			key = true
		case name == "bundle":
			bundle = true
		default:
			other = true
		}
	}
	switch {
	case !key && !bundle && !other:
		return dirEmpty, nil
	case key && !bundle && staging:
		return dirPublishing, nil
	}
	return dirInUse, nil
}

// provisionInto fills an existing empty directory. The directory cannot be
// replaced by rename (it may be a mount point), so each file is hard-linked
// in from a private staging directory inside it. Linking never overwrites:
// the process that links private.key first wins, everyone else waits for
// the winner's bundle and then loads the same key set.
func provisionInto(dir string) (err error) {
	if runtime.GOOS != "windows" {
		// A fresh mount point is often 0755. Tighten it before any key lands.
		if err := os.Chmod(dir, 0700); err != nil {
			return fmt.Errorf("restrict Wick PQ directory: %w", err)
		}
	}
	tmp, err := os.MkdirTemp(dir, ".pq-")
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, os.RemoveAll(tmp))
	}()
	if err := generateSet(tmp); err != nil {
		return err
	}
	if err := os.Link(filepath.Join(tmp, keyFiles[0]), filepath.Join(dir, keyFiles[0])); err != nil {
		if errors.Is(err, os.ErrExist) {
			return waitForBundle(dir)
		}
		return fmt.Errorf("publish Wick PQ keys: %w", err)
	}
	for _, name := range keyFiles[1:] {
		if err := os.Link(filepath.Join(tmp, name), filepath.Join(dir, name)); err != nil {
			return fmt.Errorf("publish Wick PQ keys: %w", err)
		}
	}
	return nil
}

// waitForBundle gives a concurrent winner a short time to finish publishing.
// A key set that stays incomplete is reported, never repaired.
func waitForBundle(dir string) error {
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Lstat(filepath.Join(dir, "bundle")); err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return errors.New("Wick PQ key directory is incomplete: restore the original private.key and bundle")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
