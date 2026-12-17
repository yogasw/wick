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
	var total migrationStats
	defer func() { total.log("PQ migration of files finished") }()
	if err := s.upgradeFile(root, "config.json", &total); err != nil {
		return err
	}
	if err := s.walkSecrets(root, filepath.Join("providers", "configs"), false, &total); err != nil {
		return err
	}
	return s.walkSecrets(root, filepath.Join("agents", "sessions"), true, &total)
}

func (s *Service) walkSecrets(root *os.Root, dir string, sessions bool, total *migrationStats) error {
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
			if err := s.upgradeFile(root, filepath.Join(path, "workspace.json"), total); err != nil {
				return err
			}
			if err := s.walkSecrets(root, filepath.Join(path, "subagents"), true, total); err != nil {
				return err
			}
		} else if !sessions && entry.Type().IsRegular() && strings.HasSuffix(path, ".json") {
			if err := s.upgradeFile(root, path, total); err != nil {
				return err
			}
		}
	}
	return nil
}

// upgradeFile rewrites one file. Only a broken key stops boot; a file that
// is not a regular file, is unreadable, or changes while being rewritten
// (a live process saving it) is skipped with a warning and retried on the
// next start, so one odd session never blocks the server or an MCP spawn.
func (s *Service) upgradeFile(root *os.Root, path string, total *migrationStats) error {
	err := s.upgradeOneFile(root, path, total)
	if err == nil || errors.Is(err, errVerify) {
		return err
	}
	if errors.Is(err, errFileChanged) {
		total.conflicts++
	} else {
		total.unverified++
	}
	log.Warn().Err(err).Str("file", path).Msg("PQ file migration skipped, retry on next boot")
	return nil
}

var errFileChanged = errors.New("file changed during PQ migration")

func (s *Service) upgradeOneFile(root *os.Root, path string, total *migrationStats) error {
	st, err := root.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return fmt.Errorf("not a regular file (symlinks are never followed)")
	}
	before, err := root.ReadFile(path)
	if err != nil {
		return err
	}
	skipped := 0
	next, err := s.upgradeText(string(before), "", &skipped)
	total.unverified += skipped
	if err != nil || next == string(before) {
		return err
	}
	if filepath.Base(path) == "workspace.json" {
		next, err = s.updateLockSeals(before, next)
		if err != nil {
			return err
		}
	}
	if err := replaceSecretFile(root, path, before, next); err != nil {
		return err
	}
	total.updated++
	return nil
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
		return errFileChanged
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
			// upgradeText sealed every token with a fresh random nonce, so the
			// target is unique in the document. Refuse anything else rather
			// than rewrite a second field that happens to hold the same text.
			target := `"` + current.Seals[key] + `"`
			if current.Seals[key] == "" || strings.Count(next, target) != 1 {
				return "", errors.New("session seal is missing or not unique during migration")
			}
			next = strings.Replace(next, target, `"`+replacement+`"`, 1)
		}
	}
	return next, nil
}
