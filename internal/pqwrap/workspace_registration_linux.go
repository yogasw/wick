//go:build linux

package pqwrap

import (
	"context"
	"crypto/hpke"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strconv"

	"github.com/spf13/cobra"
	"golang.org/x/sys/unix"
)

// Inputs are local paths to explicit existing material, not key bytes. The
// database must be an owner-only, detached SQLite image without WAL sidecars.
type registrationSource struct {
	Workspace          string `json:"workspace"`
	Node               string `json:"node"`
	Recipient          string `json:"recipient"`
	KeyID              string `json:"keyId"`
	KeyEpoch           uint32 `json:"keyEpoch"`
	ExpectedGeneration uint32 `json:"expectedGeneration"`
	PublicFile         string `json:"publicFile"`
	CoreDatabase       string `json:"coreDatabase,omitempty"`
	CorePrivate        string `json:"corePrivate,omitempty"`
	CoreBundle         string `json:"coreBundle,omitempty"`
	ExchangeMaster     string `json:"exchangeMaster,omitempty"`
	ExchangePrivate    string `json:"exchangePrivate,omitempty"`
	ExchangeBundle     string `json:"exchangeBundle,omitempty"`
	ExchangeShared     bool   `json:"exchangeShared,omitempty"`
}

func workspaceRegistrationCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "prepare-workspace-registration CONFIG OUTPUT",
		Short: "Seal existing local encryption material to a pinned workspace KMS; never change the original",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return prepareWorkspaceRegistration(cmd.Context(), args[0], args[1])
		},
	}
}

func readRegistrationInput(path string, limit int64) ([]byte, error) {
	file, err := bootOpen(path, true)
	if err != nil {
		return nil, errors.New("registration requires owner-protected input files")
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || int64(len(raw)) > limit {
		clear(raw)
		return nil, errors.New("invalid registration input size")
	}
	return raw, nil
}

func registrationMasterFromDB(ctx context.Context, path string) ([]byte, error) {
	var parent unix.Stat_t
	if unix.Lstat(filepath.Dir(path), &parent) != nil || parent.Uid != uint32(os.Geteuid()) ||
		parent.Mode&unix.S_IFMT != unix.S_IFDIR || parent.Mode&0077 != 0 {
		return nil, errors.New("detached database directory must be owner-only")
	}
	file, err := bootOpen(path, true)
	if err != nil {
		return nil, errors.New("registration requires protected detached database")
	}
	defer file.Close()
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		if _, err = os.Lstat(path + suffix); !errors.Is(err, os.ErrNotExist) {
			return nil, errors.New("use a consistent detached database without sidecars")
		}
	}
	// Keep the verified descriptor open while SQLite reads the immutable
	// snapshot; no migration, bootstrap, or write transaction is invoked.
	uri := url.URL{Scheme: "file", Path: "/proc/self/fd/" + strconv.FormatUint(uint64(file.Fd()), 10), RawQuery: "mode=ro&immutable=1"}
	// The Wick core already registers its SQLite driver. Avoid importing a
	// driver here: pqwrap consumers such as interoperability tools may register
	// another implementation under the same database/sql driver name.
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return nil, errors.New("cannot open detached database")
	}
	defer db.Close()
	var raw []byte
	if err = db.QueryRowContext(ctx, "SELECT value FROM configs WHERE owner = '' AND key = 'encryption_key'").Scan(&raw); err != nil {
		return nil, errors.New("existing core master key unavailable")
	}
	defer clear(raw)
	return decodeRegistrationMaster(raw)
}

func decodeRegistrationMaster(raw []byte) ([]byte, error) {
	if len(raw) != 64 {
		return nil, errors.New("expected existing 32-byte hex master material")
	}
	master := make([]byte, 32)
	if _, err := hex.Decode(master, raw); err != nil {
		clear(master)
		return nil, errors.New("invalid existing master material")
	}
	return master, nil
}

func registrationDeployment(private, bundle, scope string, shared bool) ([]byte, error) {
	raw, err := readRegistrationInput(private, 4096)
	if err != nil {
		return nil, err
	}
	defer clear(raw)
	key, err := hpke.MLKEM768X25519().NewPrivateKey(raw)
	if err != nil {
		return nil, errors.New("invalid existing PQ private key")
	}
	cipher, err := readRegistrationInput(bundle, 4096)
	if err != nil {
		return nil, err
	}
	contextLabel := info
	if scope == ExchangeStore && shared {
		contextLabel = exchangeInfo
	}
	return openBundleData(key, cipher, contextLabel)
}

func sealRegistrationScope(p RegistrationProposal, scope string, public hpke.PublicKey, master, deployment []byte) (string, error) {
	if len(master) != 32 || len(deployment) != 32 {
		return "", errors.New("invalid original scoped key material")
	}
	material := make([]byte, 64)
	defer clear(material)
	copy(material, master)
	copy(material[32:], deployment)
	context, err := json.Marshal([]any{"wick/kms/workspace-bundle/v1", p.Workspace, p.Node, scope, p.KeyID, p.KeyEpoch})
	if err != nil {
		return "", err
	}
	cipher, err := hpke.Seal(public, hpke.HKDFSHA256(), hpke.AES256GCM(), context, material)
	if err != nil || len(cipher) != 1200 {
		return "", errors.New("cannot seal existing scoped material")
	}
	return base64.RawURLEncoding.EncodeToString(cipher), nil
}

func prepareWorkspaceRegistration(ctx context.Context, configPath, output string) error {
	if RemoteRequired() || os.Getenv("WICK_ENC_KEY") != "" || os.Getenv("WICK_ENC_DISABLE") != "" ||
		os.Getenv("WICK_PQ_PRIVATE_FILE") != "" || os.Getenv("WICK_PQ_BUNDLE_FILE") != "" {
		return errors.New("registration requires explicit existing local material without environment overrides")
	}
	raw, err := readRegistrationInput(configPath, 8192)
	if err != nil {
		return err
	}
	defer clear(raw)
	var source registrationSource
	if bootDecode(raw, &source) != nil || !registrationID.MatchString(source.Workspace) ||
		!registrationID.MatchString(source.Node) || !registrationHash.MatchString(source.Recipient) ||
		!registrationHash.MatchString(source.KeyID) || source.KeyEpoch == 0 || !bootPath(output) {
		return errors.New("invalid workspace registration configuration")
	}
	var parent unix.Stat_t
	if unix.Lstat(filepath.Dir(output), &parent) != nil || parent.Mode&unix.S_IFMT != unix.S_IFDIR ||
		parent.Uid != uint32(os.Geteuid()) || parent.Mode&0077 != 0 {
		return errors.New("registration output requires owner-only directory")
	}
	publicBytes, err := readRegistrationInput(source.PublicFile, 1216)
	if err != nil {
		return err
	}
	digest := sha256.Sum256(publicBytes)
	if hex.EncodeToString(digest[:]) != source.KeyID {
		return errors.New("workspace KMS fingerprint mismatch")
	}
	public, err := hpke.MLKEM768X25519().NewPublicKey(publicBytes)
	if err != nil {
		return errors.New("invalid workspace KMS public key")
	}
	proposal := RegistrationProposal{
		Workspace: source.Workspace, Node: source.Node, Recipient: source.Recipient,
		KeyID: source.KeyID, KeyEpoch: source.KeyEpoch, ExpectedGeneration: source.ExpectedGeneration,
		Bundles: map[string]string{},
	}
	result := RegistrationPackage{
		Intent:           RegistrationIntent{Action: "stage_kms_registration", Workspace: source.Workspace, ActorNode: source.Node, Proposal: proposal},
		EncryptedBundles: map[string]string{},
	}
	addScope := func(scope string, master []byte, private, bundle string, shared bool) error {
		defer clear(master)
		deployment, err := registrationDeployment(private, bundle, scope, shared)
		if err != nil {
			return err
		}
		defer clear(deployment)
		encoded, err := sealRegistrationScope(proposal, scope, public, master, deployment)
		if err != nil {
			return err
		}
		cipher, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
		if err != nil {
			return err
		}
		hash := sha256.Sum256(cipher)
		result.Intent.Proposal.Bundles[scope] = hex.EncodeToString(hash[:])
		result.EncryptedBundles[scope] = encoded
		return nil
	}
	if source.CoreDatabase != "" {
		master, err := registrationMasterFromDB(ctx, source.CoreDatabase)
		if err != nil {
			return err
		}
		if err = addScope(CoreStore, master, source.CorePrivate, source.CoreBundle, false); err != nil {
			return err
		}
	}
	if source.ExchangeMaster != "" {
		raw, err := readRegistrationInput(source.ExchangeMaster, 64)
		if err != nil {
			return err
		}
		master, err := decodeRegistrationMaster(raw)
		clear(raw)
		if err != nil {
			return err
		}
		if err = addScope(ExchangeStore, master, source.ExchangePrivate, source.ExchangeBundle, source.ExchangeShared); err != nil {
			return err
		}
	}
	if err = result.Validate(); err != nil {
		return err
	}
	packageBytes, err := json.Marshal(result)
	if err != nil {
		return fmt.Errorf("encode registration: %w", err)
	}
	return writeNew(output, packageBytes)
}
