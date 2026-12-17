package enc

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/rs/zerolog/log"
)

// MigrateFiles visits only Wick-managed configuration and workspace files.
// Exclude user projects, arbitrary uploads, symlinks and conversation text.
func (s *Service) MigrateFiles(dir string) error {
	if s.disabled {
		return nil
	}
	root, err := os.OpenRoot(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	if err := s.upgradeFile(root, "config.json"); err != nil {
		return err
	}
	if err := s.walkSecrets(root, filepath.Join("providers", "configs"), false); err != nil {
		return err
	}
	return s.walkSecrets(root, filepath.Join("agents", "sessions"), true)
}

func (s *Service) walkSecrets(root *os.Root, dir string, sessions bool) error {
	f, err := root.Open(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	entries, err := f.ReadDir(-1)
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		if sessions && entry.IsDir() {
			if err := s.upgradeFile(root, filepath.Join(path, "workspace.json")); err != nil {
				return err
			}
			if err := s.walkSecrets(root, filepath.Join(path, "subagents"), true); err != nil {
				return err
			}
		} else if !sessions && entry.Type().IsRegular() && strings.HasSuffix(path, ".json") {
			if err := s.upgradeFile(root, path); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Service) upgradeFile(root *os.Root, path string) error {
	st, err := root.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || !st.Mode().IsRegular() {
		return fmt.Errorf("invalid Wick configuration file %s", path)
	}
	before, err := root.ReadFile(path)
	if err != nil {
		return err
	}
	skipped := 0
	next, err := s.upgradeText(string(before), "", &skipped)
	if skipped != 0 {
		log.Warn().Int("unverified", skipped).Msg("PQ file migration left unverified token candidates unchanged")
	}
	if err != nil || next == string(before) {
		return err
	}
	if filepath.Base(path) == "workspace.json" {
		next, err = s.updateLockSeals(before, next)
		if err != nil {
			return err
		}
	}
	return replaceSecretFile(root, path, before, next)
}

// Stage beside the original and refuse to replace a file changed during boot.
func replaceSecretFile(root *os.Root, path string, before []byte, next string) error {
	tmp := path + ".pq-" + rand.Text()
	f, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer root.Remove(tmp)
	_, err = f.WriteString(next)
	if err := errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	current, err := root.ReadFile(path)
	if err != nil || !bytes.Equal(before, current) {
		return fmt.Errorf("Wick configuration changed during PQ migration: %s", path)
	}
	return root.Rename(tmp, path)
}

type workspaceSecrets struct {
	Instances []struct {
		ID     string            `json:"id"`
		Config map[string]string `json:"config"`
		Seals  map[string]string `json:"lock_seals"`
	} `json:"instances"`
}

// A session lock authenticates the exact stored value, including its old
// ciphertext. Never authorize a different instance, key or unverified value.
func (s *Service) updateLockSeals(before []byte, next string) (string, error) {
	var old, updated workspaceSecrets
	if err := json.Unmarshal(before, &old); err != nil {
		return "", err
	}
	if err := json.Unmarshal([]byte(next), &updated); err != nil {
		return "", err
	}
	if len(old.Instances) != len(updated.Instances) {
		return "", errors.New("workspace instance count changed during migration")
	}
	for i, inst := range old.Instances {
		current := updated.Instances[i]
		for key, seal := range inst.Seals {
			original, ok := inst.Config[key]
			value, present := current.Config[key]
			if !ok || !present || original == value || inst.ID != current.ID {
				continue
			}
			prefix := "wick-session-lock\x00" + inst.ID + "\x00" + key + "\x00"
			if plain, err := s.DecryptMaster(seal); err != nil || plain != prefix+original {
				continue
			}
			replacement, err := s.EncryptMaster(prefix + value)
			if err != nil {
				return "", err
			}
			target := current.Seals[key]
			if target == "" || !strings.Contains(next, `"`+target+`"`) {
				return "", errors.New("missing session seal during migration")
			}
			next = strings.ReplaceAll(next, `"`+target+`"`, `"`+replacement+`"`)
		}
	}
	return next, nil
}
