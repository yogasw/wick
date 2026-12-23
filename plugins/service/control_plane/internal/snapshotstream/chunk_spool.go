package snapshotstream

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
)

// ChunkedBaselineSpoolBudget returns the conservative maximum ciphertext
// file size including the durable spool header, for a known plaintext bound.
// It rejects any limit which cannot fit within the independent bounded chunk
// transport cap; it does not change the legacy single-object adapter limit.
func ChunkedBaselineSpoolBudget(maxPlainBytes int64) (int64, error) {
	if maxPlainBytes <= 0 || maxPlainBytes > MaxSnapshotBytes || ciphertextBudget(maxPlainBytes) > chunkProviderHardLimit {
		return 0, errors.New("chunk baseline exceeds bounded transport budget")
	}
	return baselineHeaderBytes + ciphertextBudget(maxPlainBytes), nil
}

type verifiedChunkSpool struct {
	file     *os.File
	source   *io.SectionReader
	manifest ChunkManifest
	digest   string
}

// openVerifiedChunkSpool is shared by capture readback and delivery. The
// expected intent is always independently trusted (never inferred from the
// spool header). Inspect the actual ciphertext and exact size on every use.
func openVerifiedChunkSpool(ctx context.Context, path string, intent BaselineIntent) (out *verifiedChunkSpool, retErr error) {
	if !validBaseline(intent) {
		return nil, errors.New("invalid chunk spool intent")
	}
	if _, err := baselineDir(path); err != nil {
		return nil, err
	}
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm() != 0600 {
		return nil, errors.New("invalid chunk spool")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() {
		if retErr != nil {
			retErr = errors.Join(retErr, f.Close())
		}
	}()
	fst, err := f.Stat()
	if err != nil || !os.SameFile(st, fst) {
		return nil, errors.New("spool changed during open")
	}
	header := make([]byte, baselineHeaderBytes)
	if _, err := io.ReadFull(f, header); err != nil {
		return nil, err
	}
	raw := bytes.TrimRight(header, "\x00")
	var saved baselineHeader
	if err := json.Unmarshal(raw, &saved); err != nil {
		return nil, err
	}
	canonical, err := json.Marshal(saved)
	if err != nil || !bytes.Equal(canonical, raw) {
		return nil, errors.New("noncanonical chunk spool header")
	}
	m := saved.Manifest
	if saved.Intent != intent || m.Scope != intent.Scope || m.Format != Format || m.StorageRef != "" ||
		m.CipherBytes <= intent.Scope.PlainBytes || m.CipherBytes > ciphertextBudget(intent.Scope.PlainBytes) ||
		m.CipherBytes > chunkProviderHardLimit || fst.Size() != baselineHeaderBytes+m.CipherBytes {
		return nil, errors.New("invalid chunk spool manifest")
	}
	src := io.NewSectionReader(f, baselineHeaderBytes, m.CipherBytes)
	manifest, err := buildChunkManifest(ctx, intent, src, m.CipherBytes, m.Digest)
	if err != nil {
		return nil, err
	}
	digest, err := chunkManifestDigest(manifest)
	if err != nil {
		return nil, err
	}
	return &verifiedChunkSpool{file: f, source: src, manifest: manifest, digest: digest}, nil
}

// InspectChunkedBaseline returns only the authenticated-intent-bound
// canonical exact ciphertext chunk manifest and digest. It rehashes actual
// spool bytes and does not read plaintext, upload, delete or acknowledge.
// A receipt/authority is still required for remote publication.
func InspectChunkedBaseline(ctx context.Context, path string, intent BaselineIntent, authorize func(context.Context, BaselineIntent) error) (ChunkManifest, string, error) {
	if authorize == nil {
		return ChunkManifest{}, "", errors.New("missing local chunk baseline authorization")
	}
	if err := ctx.Err(); err != nil {
		return ChunkManifest{}, "", err
	}
	if err := authorize(ctx, intent); err != nil {
		return ChunkManifest{}, "", err
	}
	s, err := openVerifiedChunkSpool(ctx, path, intent)
	if err != nil {
		return ChunkManifest{}, "", err
	}
	if err := s.file.Close(); err != nil {
		return ChunkManifest{}, "", err
	}
	if err := ctx.Err(); err != nil {
		return ChunkManifest{}, "", err
	}
	if err := authorize(ctx, intent); err != nil {
		return ChunkManifest{}, "", err
	}
	return s.manifest, s.digest, nil
}
