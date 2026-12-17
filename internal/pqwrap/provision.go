package pqwrap

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
)

// Ensure publishes a complete key directory atomically. Concurrent starters
// must all read the same winning key. Never repair a partially lost key set.
func Ensure(dir string) (Protector, error) {
	st, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		if err := provision(dir); err != nil {
			return Protector{}, err
		}
		st, err = os.Lstat(dir)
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
	private := filepath.Join(tmp, "private.key")
	public := filepath.Join(tmp, "public.key")
	if err := generate(private); err != nil {
		return err
	}
	if err := exportPublic(private, public); err != nil {
		return err
	}
	if err := createBundle(public, filepath.Join(tmp, "bundle")); err != nil {
		return err
	}
	if err := os.Rename(tmp, dir); err != nil {
		if _, statErr := os.Lstat(dir); statErr != nil {
			return fmt.Errorf("publish Wick PQ keys: %w", err)
		}
	}
	return nil
}
