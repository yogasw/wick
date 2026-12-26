package snapshotstream

import (
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"time"
)

// VerifyPreparedChunkManifest checks the exact independently expected intent
// and canonical digest of the ciphertext manifest. It does not assert that
// a local spool or remote committed object exists.
func VerifyPreparedChunkManifest(intent BaselineIntent, m ChunkManifest, digest string) error {
	if !restoreManifestMatches(m, intent) {
		return errors.New("invalid prepared chunk intent")
	}
	got, err := chunkManifestDigest(m)
	if err != nil || digest != got {
		return errors.New("invalid prepared chunk manifest digest")
	}
	return nil
}

// VerifyHistoricalChunkReceipt is for checking a durably recorded prior
// acknowledgement only. The signature and exact canonical claims must match
// the independently approved manifest. Receipt age is NOT live authorization:
// callers must obtain a fresh renewal before making any recipient read.
func VerifyHistoricalChunkReceipt(key *ecdsa.PublicKey, intent BaselineIntent, m ChunkManifest, digest string, r *ChunkReceipt) error {
	if err := VerifyPreparedChunkManifest(intent, m, digest); err != nil {
		return err
	}
	if r == nil || len(r.Claims) != 16 {
		return errors.New("invalid recorded chunk receipt")
	}
	var issued int64
	if json.Unmarshal(r.Claims[14], &issued) != nil || issued <= 0 || issued > time.Now().Unix() {
		return errors.New("invalid recorded chunk receipt")
	}
	return verifyChunkReceipt(time.Unix(issued, 0), key, m, digest, r)
}
