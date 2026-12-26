package main

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"errors"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/yogasw/wick/internal/pqstore"
	"github.com/yogasw/wick/internal/pqwrap"
)

type envelopeCipher struct {
	a  cipher.AEAD
	pq pqwrap.Protector
}

func newCipher(master string) (*envelopeCipher, error) {
	a, err := (keys{Read: master}).cipher()
	if err != nil {
		return nil, err
	}
	return &envelopeCipher{a: a}, nil
}

func (c *envelopeCipher) EncryptMaster(plain string) (string, error) {
	b := c.a.Seal(nil, nil, []byte(plain), []byte(key))
	return base64.RawStdEncoding.EncodeToString(c.pq.Seal("secure_exchange", b)), nil
}

func (c *envelopeCipher) DecryptMaster(token string) (string, error) {
	b, err := base64.RawStdEncoding.DecodeString(token)
	if err != nil {
		return "", err
	}
	b, err = c.pq.Open("secure_exchange", b, true)
	if err != nil {
		return "", err
	}
	p, err := c.a.Open(nil, nil, b, []byte(key))
	return string(p), err
}

// Only the small key envelope changes. Bulk payloads and grants stay intact.
// An envelope that cannot be decoded or authenticated (corrupt row, written
// under another key) is counted and left untouched, like the core migration
// does, so one bad record never keeps the whole vault from opening. Only a
// freshly sealed value that fails to open back stops the boot: that means
// the key material itself is broken.
func (c *envelopeCipher) upgradeEnvelope(token string, skipped *int) (string, error) {
	raw, err := base64.RawStdEncoding.DecodeString(token)
	if err != nil {
		(*skipped)++
		return token, nil
	}
	if pqwrap.Wrapped(raw) {
		return token, nil
	}
	plain, err := c.DecryptMaster(token)
	if err != nil {
		(*skipped)++
		return token, nil
	}
	next := base64.RawStdEncoding.EncodeToString(c.pq.Seal("secure_exchange", raw))
	if got, err := c.DecryptMaster(next); err != nil || got != plain {
		return "", errors.New("transfer envelope migration verification failed")
	}
	return next, nil
}

func masterKey(dir string) (string, error) {
	if pqwrap.RemoteRequired() {
		return "", pqwrap.ErrRemoteLocked
	}
	path := filepath.Join(dir, "master.key")
	data, err := os.ReadFile(path)
	if err == nil {
		st, e := os.Lstat(path)
		if e != nil || !st.Mode().IsRegular() || (runtime.GOOS != "windows" && st.Mode().Perm()&0077 != 0) {
			return "", errors.New("master.key requires owner-only permissions")
		}
		return string(data), nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if _, err := os.Stat(filepath.Join(dir, "exchange.db")); !errors.Is(err, os.ErrNotExist) {
		return "", errors.New("missing master.key for existing store")
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", err
	}
	seed := random()
	_, err = f.WriteString(seed)
	closeErr := f.Close()
	return seed, errors.Join(err, closeErr)
}

// Only the standard host layout can opt into a shared recipient.
// A broken shared bundle must never fall back to the old vault key.
func vaultProtector(folder string) (pqwrap.Protector, error) {
	if pqwrap.RemoteRequired() {
		return pqwrap.Protector{}, pqwrap.ErrRemoteLocked
	}
	dir := filepath.Join(folder, "pq")
	bundle := filepath.Join(dir, "core.bundle")
	st, err := os.Lstat(bundle)
	if errors.Is(err, os.ErrNotExist) {
		return pqwrap.Ensure(dir)
	}
	if err != nil {
		return pqwrap.Protector{}, err
	}
	parent, err := os.Lstat(dir)
	if err != nil {
		return pqwrap.Protector{}, err
	}
	if !parent.IsDir() || (runtime.GOOS != "windows" && parent.Mode().Perm()&0077 != 0) || !st.Mode().IsRegular() {
		return pqwrap.Protector{}, errors.New("invalid shared bundle")
	}
	root := filepath.Dir(filepath.Dir(filepath.Dir(folder)))
	if filepath.Join(root, "plugins", "secure_exchange", "vault") != filepath.Clean(folder) {
		return pqwrap.Protector{}, errors.New("shared PQ requires the standard Wick vault path")
	}
	return pqwrap.FromExchangeBundle(filepath.Join(root, "pq", "private.key"), bundle)
}

func openStore(dir string) (*Service, error) {
	var remoteCipher *envelopeCipher
	if pqwrap.RemoteRequired() {
		folder := filepath.Join(dir, "vault")
		if err := pqwrap.RejectLocalFiles(filepath.Join(folder, "master.key"), filepath.Join(folder, "pq", "private.key")); err != nil {
			return nil, err
		}
		master, protector, err := pqwrap.RemoteMaterial(pqwrap.ExchangeStore)
		if err != nil {
			return nil, err
		}
		block, err := aes.NewCipher(master)
		clear(master)
		if err != nil {
			return nil, err
		}
		aead, err := cipher.NewGCMWithRandomNonce(block)
		if err != nil {
			return nil, err
		}
		remoteCipher = &envelopeCipher{a: aead, pq: protector}
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	st, err := os.Lstat(dir)
	if err != nil || !st.IsDir() || (runtime.GOOS != "windows" && st.Mode().Perm()&0022 != 0) {
		return nil, errors.New("unsafe exchange data directory")
	}
	folder := filepath.Join(dir, "vault")
	if err := os.MkdirAll(folder, 0700); err != nil {
		return nil, err
	}
	info, err := os.Lstat(folder)
	if err != nil || !info.IsDir() {
		return nil, errors.New("invalid vault directory")
	}
	if err := os.Chmod(folder, 0700); err != nil {
		return nil, err
	}
	crypt := remoteCipher
	if crypt == nil {
		master, err := masterKey(folder)
		if err != nil {
			return nil, err
		}
		crypt, err = newCipher(master)
		if err != nil {
			return nil, err
		}
		crypt.pq, err = vaultProtector(folder)
		if err != nil {
			return nil, err
		}
	}
	db, err := gorm.Open(sqlite.Open(filepath.Join(folder, "exchange.db")+"?_pragma=busy_timeout(5000)"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		return nil, err
	}
	pool, err := db.DB()
	if err != nil {
		return nil, err
	}
	pool.SetMaxOpenConns(1)
	if err := pqstore.Bind(db, crypt.pq); err != nil {
		return nil, errors.Join(err, pool.Close())
	}
	if err := db.AutoMigrate(&Exchange{}); err != nil {
		pool.Close()
		return nil, err
	}
	col := pqstore.Column{Table: "exchanges", Name: "envelope"}
	skipped := 0
	if _, err := pqstore.Rewrite(db, col, func(token, _ string) (string, error) {
		return crypt.upgradeEnvelope(token, &skipped)
	}); err != nil {
		return nil, errors.Join(err, pool.Close())
	}
	if skipped > 0 {
		log.Printf("secure_exchange: %d transfer envelope(s) could not be verified and stay on the legacy format", skipped)
	}
	s := New(db, crypt)
	s.notifyReady = publishReady
	return s, nil
}

func publishedOrigin(dir, configured string) (string, error) {
	if configured != "" {
		return origin(configured)
	}
	if u := os.Getenv("WICK_CONNECTOR_BASE"); u != "" {
		if u == mount {
			return mount, nil
		}
		site, err := origin(strings.TrimSuffix(u, mount))
		if err != nil {
			return "", err
		}
		return site + mount, nil
	}
	b, err := os.ReadFile(filepath.Join(dir, "web-origin"))
	if err != nil {
		return "", errors.New("update Wick for automatic connector mounts or configure a standalone origin")
	}
	return origin(string(b))
}
