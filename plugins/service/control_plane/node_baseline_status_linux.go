//go:build linux && !android

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshot"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshotstream"
)

// Observations are not authorization. All evidence below is scoped to the
// independently anchored, currently valid signed provisioning bundle.
// Journal entries are published atomically; reading them cannot consume
// sequence numbers, take the uploader's lock, access keys or access R2.
func observeLocalBaseline(o nodeOptions, dir *os.File, busy bool) localBaselineStatus {
	if _, err := os.Lstat(filepath.Join(o.state, productionBundleFile)); os.IsNotExist(err) {
		return localBaselineStatus{}
	}
	unknown := localBaselineStatus{Status: "Review backup policy", Description: "Existing provisioning could not be verified. Do not recreate the device or delete its backup."}
	a, err := readBaselineRootAnchor(o)
	if err != nil {
		return unknown
	}
	v, err := (&baselineProvisionedSource{o: o, anchor: a}).read()
	if err != nil {
		return unknown
	}
	j, err := baselineJournal(dir, v.policy)
	if err != nil {
		return unknown
	}
	var intent snapshotstream.BaselineIntent
	haveIntent, err := j.read("intent", &intent)
	if err != nil || haveIntent && !baselineIntentAllowed(v.policy, intent) {
		return unknown
	}
	var prepared snapshot.PreparedFullBaseline
	havePrepared, err := j.read("prepared", &prepared)
	if err != nil || havePrepared && (!haveIntent || !preparedBaselineAllowed(v.policy, intent, prepared)) {
		return unknown
	}
	if !havePrepared {
		if busy {
			return localBaselineStatus{Status: "Preparing backup / protected operation", Description: "Signed backup policy verified. Waiting for the encrypted SQLite snapshot to be prepared."}
		}
		return localBaselineStatus{Status: "Policy verified", Description: "Signed backup policy verified; no prepared snapshot has been recorded."}
	}
	s := localBaselineStatus{Status: "Awaiting receipt", Description: "Encrypted SQLite snapshot prepared. Remote receipt not yet verified; existing ciphertext retained for retry.", TotalChunks: len(prepared.Manifest.ChunkSHA256s), CipherBytes: prepared.Manifest.CipherBytes}
	if busy {
		s.Status = "Backup in progress"
		s.Description = "Encrypted SQLite snapshot prepared; protected operation running. A signed remote receipt is still pending."
	}
	var ack nodeBaselineAck
	haveAck, err := j.read("receipt", &ack)
	if err != nil {
		return unknown
	}
	if haveAck {
		key, err := readPinnedBaselinePublic(v.trust.ReceiptPublicPath, v.policy.ReceiptFingerprint)
		if err != nil || !validBaselineAck(prepared, key, ack) {
			return unknown
		}
		s.Status = "Backup acknowledged"
		s.Description = "Signed remote receipt verified locally for this exact encrypted snapshot. This does not verify current storage availability or a restore."
		s.ProgressKnown = true
		s.VerifiedChunks = s.TotalChunks
		s.VerifiedBytes = s.CipherBytes
		return s
	}
	var pr baselineTransferProgress
	if ok, err := j.read("progress", &pr); err == nil && ok && pr.ManifestSHA256 == prepared.ManifestSHA256 && pr.Verified >= 0 && pr.Verified <= s.TotalChunks && pr.StartedAt > 0 && pr.UpdatedAt >= pr.StartedAt && pr.UpdatedAt <= time.Now().Unix() {
		s.ProgressKnown = true
		s.VerifiedChunks = pr.Verified
		s.VerifiedBytes = min(int64(pr.Verified)*snapshotstream.ChunkBytes, s.CipherBytes)
		s.Updated = time.Unix(pr.UpdatedAt, 0).UTC().Format(time.RFC3339)
		if busy && pr.Verified < s.TotalChunks && time.Now().Unix()-pr.UpdatedAt < 120 && pr.BitsPerSecond > 0 && pr.BitsPerSecond <= 100_000_000_000 {
			s.Speed = formatBackupSpeed(pr.BitsPerSecond)
			seconds := (s.CipherBytes - s.VerifiedBytes) * 8 / pr.BitsPerSecond
			s.Estimate = fmt.Sprintf("~%d min", max(1, (seconds+59)/60))
		}
	}
	return s
}

type baselineTransferProgress struct {
	ManifestSHA256 string `json:"manifest_sha256"`
	Verified       int    `json:"verified"`
	StartedAt      int64  `json:"started_at"`
	UpdatedAt      int64  `json:"updated_at"`
	BitsPerSecond  int64  `json:"bits_per_second,omitempty"`
}

// Only the lock holder writes this best-effort, advisory status. It is
// deliberately separate from the immutable intent/prepared/receipt journal.
func (j nodeBaselineJournal) publishProgress(pr baselineTransferProgress) {
	raw, err := json.Marshal(pr)
	if err != nil {
		return
	}
	f, err := os.CreateTemp(j.dir.Name(), ".baseline-progress-")
	if err != nil {
		return
	}
	name := f.Name()
	defer os.Remove(name)
	_, err = f.Write(raw)
	if err != nil {
		f.Close()
		return
	}
	if err = f.Close(); err != nil {
		return
	}
	_ = os.Rename(name, filepath.Join(j.dir.Name(), j.name("progress")))
}

func formatBackupSpeed(bits int64) string {
	if bits <= 0 {
		return ""
	}
	if bits >= 1_000_000 {
		return fmt.Sprintf("%.2f Mbps", float64(bits)/1_000_000)
	}
	return fmt.Sprintf("%.1f Kbps", float64(bits)/1_000)
}
