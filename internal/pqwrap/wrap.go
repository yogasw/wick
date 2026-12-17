// Package pqwrap protects a deployment key with hybrid HPKE. Each process
// unwraps it once, keeping the large KEM ciphertext out of tokens and cookies.
package pqwrap

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hpke"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"

	"github.com/yogasw/wick/internal/appname"
)

const (
	info   = "wick/deployment-key/v1"
	marker = "wick-pq-v1\x00"
)

// Protector adds an independent layer around existing authenticated ciphertext.
// The zero value reads and writes the original format only.
type Protector struct {
	aead cipher.AEAD
}

// Load returns the process-wide protector. Restart after changing key files.
func Load() (Protector, error) { return configured() }

var configured = sync.OnceValues(func() (Protector, error) {
	private, bundle := os.Getenv("WICK_PQ_PRIVATE_FILE"), os.Getenv("WICK_PQ_BUNDLE_FILE")
	if private != "" || bundle != "" {
		return FromFiles(private, bundle)
	}
	return Ensure(filepath.Join(dataDir(), "pq"))
})

// dataDir is the app data directory. A test binary without an explicit
// WICK_DATA_DIR gets a private temp dir so tests never create keys in the
// developer's real data directory.
func dataDir() string {
	if testing.Testing() && appname.DataDirOverride() == "" {
		dir, err := os.MkdirTemp("", "wick-pq-test-")
		if err == nil {
			return dir
		}
	}
	return appname.DataDir()
}

// FromFiles loads a private key and bundle for an isolated store such as a plugin vault.
func FromFiles(private, bundle string) (Protector, error) {
	if private == "" || bundle == "" {
		return Protector{}, errors.New("set both WICK_PQ_PRIVATE_FILE and WICK_PQ_BUNDLE_FILE")
	}
	key, err := privateKey(private)
	if err != nil {
		return Protector{}, err
	}
	data, err := readFile(bundle, false)
	if err != nil {
		return Protector{}, err
	}
	secret, err := hpke.Open(key, hpke.HKDFSHA256(), hpke.AES256GCM(), []byte(info), data)
	if err != nil || len(secret) != 32 {
		return Protector{}, errors.New("cannot open Wick PQ key bundle")
	}
	defer clear(secret)
	block, err := aes.NewCipher(secret)
	if err != nil {
		return Protector{}, err
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	return Protector{aead}, err
}

// Enabled reports whether a deployment key is configured.
func (p Protector) Enabled() bool { return p.aead != nil }

// Wrapped identifies the version prefix. Call Open to authenticate the body.
func Wrapped(data []byte) bool { return bytes.HasPrefix(data, []byte(marker)) }

// Seal binds the ciphertext to its use so it cannot cross storage domains.
func (p Protector) Seal(domain string, data []byte) []byte {
	if !p.Enabled() {
		return data
	}
	return p.aead.Seal([]byte(marker), nil, data, []byte(marker+domain))
}

// Open accepts legacy ciphertext only where the caller allows migration.
// The caller must still authenticate the original inner ciphertext.
func (p Protector) Open(domain string, data []byte, legacy bool) ([]byte, error) {
	body, wrapped := bytes.CutPrefix(data, []byte(marker))
	if !wrapped {
		if p.Enabled() && !legacy {
			return nil, errors.New("legacy ciphertext rejected")
		}
		return data, nil
	}
	if !p.Enabled() {
		return nil, errors.New("Wick PQ deployment key required")
	}
	return p.aead.Open(nil, nil, body, []byte(marker+domain))
}

func readFile(path string, private bool) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || st.Size() > 4096 {
		return nil, errors.New("expected a regular Wick PQ key file up to 4096 bytes")
	}
	if private && runtime.GOOS != "windows" && st.Mode().Perm()&0077 != 0 {
		return nil, errors.New("Wick PQ private key requires owner-only permissions")
	}
	return io.ReadAll(io.LimitReader(f, 4097))
}

func privateKey(path string) (hpke.PrivateKey, error) {
	raw, err := readFile(path, true)
	if err != nil {
		return nil, err
	}
	defer clear(raw)
	key, err := hpke.MLKEM768X25519().NewPrivateKey(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid Wick PQ private key: %w", err)
	}
	return key, nil
}

func generate(path string) error {
	key, err := hpke.MLKEM768X25519().GenerateKey()
	if err != nil {
		return err
	}
	raw, err := key.Bytes()
	if err != nil {
		return err
	}
	defer clear(raw)
	return writeNew(path, raw)
}

func exportPublic(private, public string) error {
	key, err := privateKey(private)
	if err != nil {
		return err
	}
	return writeNew(public, key.PublicKey().Bytes())
}

func createBundle(public, path string) error {
	raw, err := readFile(public, false)
	if err != nil {
		return err
	}
	key, err := hpke.MLKEM768X25519().NewPublicKey(raw)
	if err != nil {
		return fmt.Errorf("invalid Wick PQ public key: %w", err)
	}
	secret := make([]byte, 32)
	defer clear(secret)
	rand.Read(secret)
	body, err := hpke.Seal(key, hpke.HKDFSHA256(), hpke.AES256GCM(), []byte(info), secret)
	if err != nil {
		return fmt.Errorf("seal deployment key: %w", err)
	}
	return writeNew(path, body)
}

func writeNew(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, writeErr := f.Write(data)
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return errors.Join(fmt.Errorf("write output: %w", err), os.Remove(path))
	}
	return nil
}
