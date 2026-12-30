//go:build linux && !android

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
)

func TestRebaselineProposalReferenceAckPublication(t *testing.T) {
	path := t.TempDir()
	if e := os.Chmod(path, 0700); e != nil {
		t.Fatal(e)
	}
	dir, lock, e := nodeState(path)
	if e != nil {
		t.Fatal(e)
	}
	defer dir.Close()
	defer lock.Close()
	ref := nodeclient.RebaselineSourceProposalResult{ProposalSHA256: strings.Repeat("a", 64), Status: "awaiting-owner"}
	if retainRebaselineProposalReference(dir, ref) != nil {
		t.Fatal("publish exact ref")
	}
	got, e := readRebaselineSourceReference(dir)
	if e != nil || got != ref {
		t.Fatal("readback")
	}
	before, e := os.ReadFile(filepath.Join(path, rebaselineSourceProposalFile))
	if e != nil {
		t.Fatal(e)
	}
	if retainRebaselineProposalReference(dir, nodeclient.RebaselineSourceProposalResult{ProposalSHA256: strings.Repeat("b", 64), Status: "awaiting-owner"}) == nil {
		t.Fatal("overwrote retained ref")
	}
	after, e := os.ReadFile(filepath.Join(path, rebaselineSourceProposalFile))
	if e != nil || !bytes.Equal(before, after) {
		t.Fatal("reference changed")
	}
	// A directory at the exact filename prevents publication; no fallback.
	blocked := filepath.Join(path, "blocked")
	if e = os.Mkdir(blocked, 0700); e != nil {
		t.Fatal(e)
	}
	other, e := openNodeStateDirectory(blocked)
	if e != nil {
		t.Fatal(e)
	}
	defer other.Close()
	if e = os.Mkdir(filepath.Join(blocked, rebaselineSourceProposalFile), 0700); e != nil {
		t.Fatal(e)
	}
	if retainRebaselineProposalReference(other, ref) == nil {
		t.Fatal("accepted blocked path")
	}
	c := newPairingController(func(k string) string {
		if k == cfgPhysicalRuntime {
			return "true"
		}
		return ""
	}, nil)
	c.setPhysical("Review baseline layout", "pending")
	var out bytes.Buffer
	observeRebaselineProposalAck(&out, "local-reference-publish")
	sink := physicalProgressSink{controller: c}
	sink.Write(out.Bytes())
	_, progress := c.physicalObservation()
	if progress != rebaselineProposalAckProgressPrefix+"local-reference-publish" {
		t.Fatal("missing fixed observation")
	}
	out.Reset()
	observeRebaselineProposalAck(&out, "raw secret-like provider error")
	if out.Len() != 0 {
		t.Fatal("unallowlisted message emitted")
	}
	sink.Write([]byte(rebaselineProposalAckProgressPrefix + "raw secret-like provider error"))
	_, afterProgress := c.physicalObservation()
	if afterProgress != progress {
		t.Fatal("unallowlisted message displayed")
	}
}
