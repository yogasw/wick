//go:build linux && !android

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshot"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshotstream"
)

// Observations are not authorization. All evidence below is scoped to the
// independently anchored signed provisioning bundle. Journal entries are
// published atomically; reading them cannot consume sequence numbers, take
// the uploader's lock, access keys or access R2.
func observeLocalBaseline(o nodeOptions, dir *os.File, busy bool) localBaselineStatus {
	if _, err := os.Lstat(filepath.Join(o.state, productionBundleFile)); os.IsNotExist(err) {
		return localBaselineStatus{}
	}
	a, err := readBaselineRootAnchor(o)
	if err != nil {
		return unverifiedBaselineStatus("root anchor: " + provisioningReason(err))
	}
	return observeProvisionedBaseline(&baselineProvisionedSource{o: o, anchor: a}, dir, busy)
}

type baselineProvisioningReader interface {
	read() (verifiedBaselineProvisioning, error)
	readFacts() (verifiedBaselineProvisioning, error)
}

// unverifiedBaselineStatus always names why provisioning did not verify.
func unverifiedBaselineStatus(reason string) localBaselineStatus {
	if len(reason) > 240 {
		reason = reason[:240] + "..."
	}
	return localBaselineStatus{Status: "Review backup policy", Description: "Existing provisioning could not be verified (" + reason + "). Do not recreate the device or delete its backup."}
}

// observeProvisionedBaseline: an authentic bundle whose signed window only
// lapsed is reported as expired, not as unverifiable. Its facts (signatures,
// anchor, pins) still verify; it authorizes no new backup. A signed
// rebaseline is how the node receives a fresh bundle, so the status must not
// tell the operator to stop or recreate anything.
func observeProvisionedBaseline(src baselineProvisioningReader, dir *os.File, busy bool) localBaselineStatus {
	v, err := src.read()
	expiredNote := ""
	if errors.Is(err, errProvisioningExpired) {
		facts, ferr := src.readFacts()
		if ferr != nil {
			return unverifiedBaselineStatus(provisioningReason(ferr))
		}
		v, err = facts, nil
		expiredNote = " Signed backup policy expired at " + time.Unix(v.expiresAt(), 0).UTC().Format(time.RFC3339) +
			" (signatures, anchor and key pins still verify): new backups with this policy are refused; incremental sync and a signed rebaseline continue and install a fresh policy."
	}
	if err != nil {
		return unverifiedBaselineStatus(provisioningReason(err))
	}
	s := observeBaselineJournal(v, dir, busy)
	if expiredNote != "" && s.Status != "Review backup policy" {
		if s.Status != "Backup acknowledged" {
			s.Status = "Backup policy expired"
		}
		s.Description += expiredNote
	}
	return s
}

func observeBaselineJournal(v verifiedBaselineProvisioning, dir *os.File, busy bool) localBaselineStatus {
	j, err := baselineJournal(dir, v.policy)
	if err != nil {
		return unverifiedBaselineStatus("baseline journal unavailable")
	}
	var intent snapshotstream.BaselineIntent
	haveIntent, err := j.read("intent", &intent)
	if err != nil || haveIntent && !baselineIntentAllowed(v.policy, intent) {
		return unverifiedBaselineStatus("journal intent unreadable or not allowed by the signed policy")
	}
	var prepared snapshot.PreparedFullBaseline
	havePrepared, err := j.read("prepared", &prepared)
	if err != nil || havePrepared && (!haveIntent || !preparedBaselineAllowed(v.policy, intent, prepared)) {
		return unverifiedBaselineStatus("prepared snapshot record unreadable or not allowed by the signed policy")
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
		return unverifiedBaselineStatus("receipt record unreadable")
	}
	if haveAck {
		key, err := readPinnedBaselinePublic(v.trust.ReceiptPublicPath, v.policy.ReceiptFingerprint)
		if err != nil || !validBaselineAck(prepared, key, ack) {
			return unverifiedBaselineStatus("receipt does not verify with the pinned receipt key")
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
