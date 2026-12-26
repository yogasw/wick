//go:build linux

package pqwrap

import (
	"bytes"
	"context"
	"crypto/hpke"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "github.com/glebarez/go-sqlite"
)

func TestPrepareWorkspaceRegistrationPreservesOriginalKeys(t *testing.T) {
	for _, name := range []string{ModeEnv, "WICK_ENC_KEY", "WICK_ENC_DISABLE", "WICK_PQ_PRIVATE_FILE", "WICK_PQ_BUNDLE_FILE"} {
		t.Setenv(name, "")
	}
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	workspaceKey, err := hpke.MLKEM768X25519().GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	public := workspaceKey.PublicKey().Bytes()
	publicPath := filepath.Join(root, "workspace.public")
	if err := os.WriteFile(publicPath, public, 0600); err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256(public)
	coreMaster := make([]byte, 32)
	exchangeMaster := make([]byte, 32)
	coreDeployment := make([]byte, 32)
	exchangeDeployment := make([]byte, 32)
	for _, buf := range [][]byte{coreMaster, exchangeMaster, coreDeployment, exchangeDeployment} {
		if _, err := rand.Read(buf); err != nil {
			t.Fatal(err)
		}
	}
	corePrivate := filepath.Join(root, "private.key")
	coreBundle := filepath.Join(root, "bundle")
	exchangeBundle := filepath.Join(root, "core.bundle")
	localKey, err := hpke.MLKEM768X25519().GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	keyBytes, err := localKey.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(corePrivate, keyBytes, 0600); err != nil {
		t.Fatal(err)
	}
	for _, scope := range []struct {
		path, label string
		material    []byte
	}{{coreBundle, info, coreDeployment}, {exchangeBundle, exchangeInfo, exchangeDeployment}} {
		cipher, err := hpke.Seal(localKey.PublicKey(), hpke.HKDFSHA256(), hpke.AES256GCM(), []byte(scope.label), scope.material)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(scope.path, cipher, 0600); err != nil {
			t.Fatal(err)
		}
	}
	exchangeMasterPath := filepath.Join(root, "master.key")
	if err := os.WriteFile(exchangeMasterPath, []byte(hex.EncodeToString(exchangeMaster)), 0600); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(root, "snapshot.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("CREATE TABLE configs(owner TEXT,key TEXT,value TEXT)"); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("INSERT INTO configs VALUES ('','encryption_key',?)", hex.EncodeToString(coreMaster)); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(dbPath, 0600); err != nil {
		t.Fatal(err)
	}
	originals := map[string][]byte{}
	for _, file := range []string{dbPath, corePrivate, coreBundle, exchangeMasterPath, exchangeBundle} {
		originals[file], err = os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
	}
	source := registrationSource{
		Workspace: "lab", Node: "node", Recipient: strings.Repeat("a", 64), KeyID: hex.EncodeToString(hash[:]), KeyEpoch: 1,
		PublicFile: publicPath, CoreDatabase: dbPath, CorePrivate: corePrivate, CoreBundle: coreBundle,
		ExchangeMaster: exchangeMasterPath, ExchangePrivate: corePrivate, ExchangeBundle: exchangeBundle, ExchangeShared: true,
	}
	config := filepath.Join(root, "config.json")
	writeConfig := func() {
		t.Helper()
		doc, err := json.Marshal(source)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(config, doc, 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeConfig()
	output := filepath.Join(root, "registration.json")
	if err := prepareWorkspaceRegistration(context.Background(), config, output); err != nil {
		t.Fatal(err)
	}
	if err := prepareWorkspaceRegistration(context.Background(), config, output); err == nil {
		t.Fatal("overwrote retained registration ciphertext")
	}
	encoded, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	var pkg RegistrationPackage
	if err = json.Unmarshal(encoded, &pkg); err != nil || pkg.Validate() != nil {
		t.Fatal("invalid encrypted package")
	}
	for _, scope := range []struct {
		name             string
		master, material []byte
	}{{CoreStore, coreMaster, coreDeployment}, {ExchangeStore, exchangeMaster, exchangeDeployment}} {
		cipher, err := base64.RawURLEncoding.Strict().DecodeString(pkg.EncryptedBundles[scope.name])
		if err != nil {
			t.Fatal(err)
		}
		ctx, err := json.Marshal([]any{"wick/kms/workspace-bundle/v1", source.Workspace, source.Node, scope.name, source.KeyID, source.KeyEpoch})
		if err != nil {
			t.Fatal(err)
		}
		plain, err := hpke.Open(workspaceKey, hpke.HKDFSHA256(), hpke.AES256GCM(), ctx, cipher)
		if err != nil || !bytes.Equal(plain[:32], scope.master) || !bytes.Equal(plain[32:], scope.material) {
			t.Fatal("workspace bundle did not preserve original scoped material")
		}
		clear(plain)
		if bytes.Contains(encoded, []byte(hex.EncodeToString(scope.master))) {
			t.Fatal("raw master in encrypted package")
		}
	}
	for file, original := range originals {
		got, err := os.ReadFile(file)
		if err != nil || !bytes.Equal(got, original) {
			t.Fatal("preparation changed source file", filepath.Base(file))
		}
	}
	source.KeyID = strings.Repeat("b", 64)
	writeConfig()
	if err := prepareWorkspaceRegistration(context.Background(), config, filepath.Join(root, "wrong.json")); err == nil {
		t.Fatal("accepted wrong workspace fingerprint")
	}
	source.KeyID = hex.EncodeToString(hash[:])
	writeConfig()
	if err := os.WriteFile(dbPath+"-wal", []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := prepareWorkspaceRegistration(context.Background(), config, filepath.Join(root, "wal.json")); err == nil {
		t.Fatal("accepted non-detached database")
	}
}
