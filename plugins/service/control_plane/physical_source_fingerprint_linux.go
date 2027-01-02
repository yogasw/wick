//go:build linux && !android

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// physicalSourceFingerprintFile is a local skip hint only, never authority:
// the stat stamp of the source database, its WAL, the local physical policy
// and the active rebaseline selector, taken BEFORE a cycle that then
// succeeded. While every stamp is unchanged there is nothing to capture, so
// the controller skips the whole sync cycle (no Gate/Durable Object calls).
// Any write, checkpoint, policy change, failure or Gate wake runs a real
// cycle; physicalUnchangedMaxSkip still forces one verification per day.
const (
	physicalSourceFingerprintFile = "physical-source-fingerprint.json"
	physicalUnchangedMaxSkip      = 24 * time.Hour
)

type physicalFileStamp struct {
	Name    string `json:"name"`
	Exists  bool   `json:"exists"`
	Size    int64  `json:"size,omitempty"`
	ModNano int64  `json:"modNano,omitempty"`
	Inode   uint64 `json:"inode,omitempty"`
	CtNano  int64  `json:"ctNano,omitempty"`
}

type physicalSourceFingerprint struct {
	Source   string              `json:"source"`
	Files    []physicalFileStamp `json:"files"`
	SyncedAt int64               `json:"syncedAt"`
}

func stampPhysicalSource(state, source string, now time.Time) (physicalSourceFingerprint, error) {
	fp := physicalSourceFingerprint{Source: source, SyncedAt: now.Unix()}
	for _, name := range []string{source, source + "-wal", filepath.Join(state, physicalLocalFile), filepath.Join(state, rebaselineActiveFile)} {
		st := physicalFileStamp{Name: name}
		info, e := os.Lstat(name)
		switch {
		case os.IsNotExist(e):
		case e != nil:
			return physicalSourceFingerprint{}, e
		default:
			st.Exists, st.Size, st.ModNano = true, info.Size(), info.ModTime().UnixNano()
			if sys, ok := info.Sys().(*syscall.Stat_t); ok {
				st.Inode, st.CtNano = sys.Ino, sys.Ctim.Nano()
			}
		}
		fp.Files = append(fp.Files, st)
	}
	return fp, nil
}

func recordPhysicalSourceFingerprint(state string, fp physicalSourceFingerprint) error {
	raw, e := json.Marshal(fp)
	if e != nil {
		return e
	}
	tmp := filepath.Join(state, physicalSourceFingerprintFile+".tmp")
	if e = os.WriteFile(tmp, raw, 0o600); e != nil {
		return e
	}
	return os.Rename(tmp, filepath.Join(state, physicalSourceFingerprintFile))
}

func clearPhysicalSourceFingerprint(state string) {
	_ = os.Remove(filepath.Join(state, physicalSourceFingerprintFile))
}

// physicalSourceUnchanged: true only when the last successful cycle's stamp
// exists, is younger than physicalUnchangedMaxSkip and every file still has
// exactly the same stamp. Any read/parse/stat doubt runs the cycle.
func physicalSourceUnchanged(state string, now time.Time) bool {
	raw, e := os.ReadFile(filepath.Join(state, physicalSourceFingerprintFile))
	if e != nil || len(raw) > 8192 {
		return false
	}
	var prev physicalSourceFingerprint
	if json.Unmarshal(raw, &prev) != nil || prev.Source == "" || len(prev.Files) != 4 ||
		now.Sub(time.Unix(prev.SyncedAt, 0)) >= physicalUnchangedMaxSkip || now.Unix() < prev.SyncedAt {
		return false
	}
	cur, e := stampPhysicalSource(state, prev.Source, now)
	return e == nil && physicalStampsEqual(prev, cur)
}

func physicalStampsEqual(a, b physicalSourceFingerprint) bool {
	if a.Source != b.Source || len(a.Files) != len(b.Files) {
		return false
	}
	for i := range a.Files {
		if a.Files[i] != b.Files[i] {
			return false
		}
	}
	return true
}
