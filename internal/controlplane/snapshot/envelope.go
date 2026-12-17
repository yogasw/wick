// Package snapshot protects a bounded, already-consistent SQLite image before
// transport. It does not export a live database or hold a deployment key.
package snapshot

import (
	"bytes"
	"compress/gzip"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

const (
	marker   = "wick-snapshot-v1\x00"
	maxImage = 32 * 1024 * 1024
	// Deflate can expand incompressible input slightly. Reserve a bounded
	// overhead for its blocks, framing, nonce and tag.
	maxEnvelope = maxImage + 1024*1024
)

var sqliteHeader = []byte("SQLite format 3\x00")

// Scope is trusted destination context, not inferred from the stored payload.
type Scope struct {
	Workspace  string `json:"workspace"`
	Dataset    string `json:"dataset"`
	SourceNode string `json:"source_node"`
	Generation uint64 `json:"generation"`
	KeyVersion uint32 `json:"key_version"`
}

func associatedData(scope Scope) ([]byte, error) {
	for _, value := range []string{scope.Workspace, scope.Dataset, scope.SourceNode} {
		if !validIdentifier(value) {
			return nil, errors.New("invalid snapshot scope")
		}
	}
	if scope.Generation == 0 || scope.KeyVersion == 0 {
		return nil, errors.New("snapshot generation and key version must be positive")
	}
	body, err := json.Marshal(scope)
	if err != nil {
		return nil, fmt.Errorf("encode snapshot scope: %w", err)
	}
	return append([]byte(marker), body...), nil
}

func validIdentifier(value string) bool {
	if len(value) == 0 || len(value) > 128 || value == "." || value == ".." {
		return false
	}
	for _, ch := range value {
		if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '.' || ch == '-' || ch == '_') {
			return false
		}
	}
	return true
}

func cipherFor(key []byte) (cipher.AEAD, error) {
	if len(key) != 32 {
		return nil, errors.New("snapshot requires a separate 32-byte dataset key")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("load dataset key: %w", err)
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func verifyImage(image []byte) error {
	if len(image) < 100 || !bytes.HasPrefix(image, sqliteHeader) || len(image) > maxImage {
		return errors.New("invalid or oversized SQLite image")
	}
	return nil
}

// Seal compresses the image and encrypts it before any storage call. The
// caller must supply an image produced by a consistent snapshot mechanism.
func Seal(key []byte, scope Scope, image []byte) ([]byte, error) {
	aad, err := associatedData(scope)
	if err != nil {
		return nil, err
	}
	if err := verifyImage(image); err != nil {
		return nil, err
	}
	aead, err := cipherFor(key)
	if err != nil {
		return nil, err
	}
	var compressed bytes.Buffer
	w := gzip.NewWriter(&compressed)
	if _, err := w.Write(image); err != nil {
		return nil, fmt.Errorf("compress snapshot: %w", err)
	}
	if err := w.Close(); err != nil {
		return nil, fmt.Errorf("finish snapshot compression: %w", err)
	}
	defer clear(compressed.Bytes())
	return aead.Seal([]byte(marker), nil, compressed.Bytes(), aad), nil
}

// Open authenticates before decompression and enforces the plaintext cap.
// Callers still need to validate SQLite integrity in isolated staging.
func Open(key []byte, scope Scope, envelope []byte) ([]byte, error) {
	if len(envelope) > maxEnvelope {
		return nil, errors.New("snapshot envelope exceeds size limit")
	}
	body, ok := bytes.CutPrefix(envelope, []byte(marker))
	if !ok {
		return nil, errors.New("unsupported snapshot format")
	}
	aad, err := associatedData(scope)
	if err != nil {
		return nil, err
	}
	aead, err := cipherFor(key)
	if err != nil {
		return nil, err
	}
	compressed, err := aead.Open(nil, nil, body, aad)
	if err != nil {
		return nil, fmt.Errorf("authenticate snapshot: %w", err)
	}
	defer clear(compressed)
	remaining := bytes.NewReader(compressed)
	r, err := gzip.NewReader(remaining)
	if err != nil {
		return nil, fmt.Errorf("open snapshot compression: %w", err)
	}
	defer r.Close()
	r.Multistream(false)
	image, err := io.ReadAll(io.LimitReader(r, maxImage+1))
	if err != nil {
		clear(image)
		return nil, fmt.Errorf("decompress snapshot: %w", err)
	}
	if err := verifyImage(image); err != nil {
		clear(image)
		return nil, err
	}
	if remaining.Len() != 0 {
		clear(image)
		return nil, errors.New("trailing data in snapshot compression")
	}
	return image, nil
}

// Digest names an immutable object by SHA-256 of its encrypted bytes. Scope
// and generation still need a trusted manifest; digest does not grant access.
func Digest(envelope []byte) string {
	sum := sha256.Sum256(envelope)
	return hex.EncodeToString(sum[:])
}
