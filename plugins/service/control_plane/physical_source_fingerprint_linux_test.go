//go:build linux && !android

package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPhysicalSourceUnchangedSkipsOnlyWhileEveryStampMatches(t *testing.T) {
	root := t.TempDir()
	state := filepath.Join(root, "state")
	if e := os.Mkdir(state, 0o700); e != nil {
		t.Fatal(e)
	}
	src := filepath.Join(root, "app.db")
	for _, f := range []string{src, src + "-wal", filepath.Join(state, physicalLocalFile)} {
		if e := os.WriteFile(f, []byte("x"), 0o600); e != nil {
			t.Fatal(e)
		}
	}
	now := time.Now()
	if physicalSourceUnchanged(state, now) {
		t.Fatal("no recorded stamp must run the cycle")
	}
	fp, e := stampPhysicalSource(state, src, now)
	if e != nil || recordPhysicalSourceFingerprint(state, fp) != nil {
		t.Fatal(e)
	}
	if !physicalSourceUnchanged(state, now.Add(time.Minute)) {
		t.Fatal("identical stamps must skip")
	}
	if physicalSourceUnchanged(state, now.Add(physicalUnchangedMaxSkip)) {
		t.Fatal("one verification per day is still forced")
	}
	// A WAL write (or checkpoint) changes the stamp.
	if e = os.WriteFile(src+"-wal", []byte("xy"), 0o600); e != nil {
		t.Fatal(e)
	}
	if physicalSourceUnchanged(state, now.Add(time.Minute)) {
		t.Fatal("WAL change must run the cycle")
	}
	fp, _ = stampPhysicalSource(state, src, now)
	_ = recordPhysicalSourceFingerprint(state, fp)
	// An activation selector appearing (policy/rebaseline change) runs it too.
	if e = os.WriteFile(filepath.Join(state, rebaselineActiveFile), []byte("{}"), 0o600); e != nil {
		t.Fatal(e)
	}
	if physicalSourceUnchanged(state, now.Add(time.Minute)) {
		t.Fatal("selector change must run the cycle")
	}
	fp, _ = stampPhysicalSource(state, src, now)
	_ = recordPhysicalSourceFingerprint(state, fp)
	clearPhysicalSourceFingerprint(state)
	if physicalSourceUnchanged(state, now.Add(time.Minute)) {
		t.Fatal("a cleared stamp (failed or running cycle) must run the cycle")
	}
}
