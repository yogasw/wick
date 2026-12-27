package snapshotstream

import (
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
)

// WithVerifiedHistoricalChunkSpool decodes only an independently approved,
// retained, acknowledged local baseline. It never makes a remote request,
// advances a checkpoint, or returns the temporary plaintext path. The
// caller must serialize the exact local spool and provide current policy.
func (c *Codec) WithVerifiedHistoricalChunkSpool(ctx context.Context, spool, scratch string, intent BaselineIntent, manifest ChunkManifest, manifestSHA, receiptSHA string, receipt *ChunkReceipt, authority *ecdsa.PublicKey, authorize func(context.Context) error, use func(context.Context, string) error) (retErr error) {
	bad := errors.New("historical baseline spool verification failed")
	if c == nil || intent.Generation != 1 || authorize == nil || use == nil || receipt == nil || !validChunkDigest(receiptSHA) || !validChunkDigest(manifestSHA) {
		return AtRecoveryStage("historical-receipt", bad)
	}
	manifest.ChunkSHA256s = append([]string(nil), manifest.ChunkSHA256s...)
	raw, err := json.Marshal(receipt)
	if err != nil || len(raw) == 0 || len(raw) > 8192 {
		return AtRecoveryStage("historical-receipt", bad)
	}
	var stable ChunkReceipt
	if json.Unmarshal(raw, &stable) != nil {
		return AtRecoveryStage("historical-receipt", bad)
	}
	digest := sha256.Sum256(raw)
	if hex.EncodeToString(digest[:]) != receiptSHA {
		return AtRecoveryStage("historical-receipt", bad)
	}
	check := func() error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if VerifyHistoricalChunkReceipt(authority, intent, manifest, manifestSHA, &stable) != nil {
			return AtRecoveryStage("historical-receipt", bad)
		}
		if authorize(ctx) != nil {
			return AtRecoveryStage("authorization", bad)
		}
		return nil
	}
	if err := check(); err != nil {
		return err
	}
	if _, err := baselineDir(filepath.Join(scratch, ".check")); err != nil {
		return AtRecoveryStage("scratch", bad)
	}
	if err := checkTransferScratch(scratch); err != nil {
		return AtRecoveryStage("scratch", bad)
	}
	s, err := openVerifiedChunkSpool(ctx, spool, intent)
	if err != nil {
		return AtRecoveryStage("retained-spool", bad)
	}
	defer func() { retErr = errors.Join(retErr, s.file.Close()) }()
	if s.digest != manifestSHA || s.manifest.CipherSHA256 != manifest.CipherSHA256 || s.manifest.CipherBytes != manifest.CipherBytes {
		return AtRecoveryStage("spool-integrity", bad)
	}
	if _, err = s.source.Seek(0, io.SeekStart); err != nil {
		return AtRecoveryStage("retained-spool", bad)
	}
	if err = check(); err != nil {
		return err
	}
	hasher := sha256.New()
	path, err := c.DecodeToStaging(ctx, scratch, io.TeeReader(s.source, hasher), intent.Scope)
	if err != nil {
		return AtRecoveryStage("spool-decode", bad)
	}
	defer func() { retErr = errors.Join(retErr, os.Remove(path)) }()
	pos, err := s.source.Seek(0, io.SeekCurrent)
	if err != nil || pos != manifest.CipherBytes || hex.EncodeToString(hasher.Sum(nil)) != manifest.CipherSHA256 {
		return AtRecoveryStage("spool-integrity", bad)
	}
	if err = check(); err != nil {
		return err
	}
	if err = use(ctx, path); err != nil {
		return err
	}
	return check()
}
