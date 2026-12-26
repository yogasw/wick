//go:build linux

package pqwrap

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hpke"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"sync"
	"time"

	"github.com/yogasw/wick/pkg/safeexec"
	"golang.org/x/sys/unix"
)

// BootstrapEnv selects the owner-protected, nonsecret release configuration.
const BootstrapEnv = "WICK_KMS_BOOTSTRAP_FILE"

type bootConfig struct {
	Format               string            `json:"format"`
	Workspace            string            `json:"workspace"`
	Node                 string            `json:"node"`
	Recipient            string            `json:"recipient"`
	KeyID                string            `json:"keyId"`
	KeyEpoch             uint32            `json:"keyEpoch"`
	SignerPublicDER      string            `json:"signerPublicDER"`
	Plugin               string            `json:"plugin"`
	PluginSHA256         string            `json:"pluginSHA256"`
	ProviderProtocol     string            `json:"providerProtocol,omitempty"`
	State                string            `json:"state"`
	Credential           string            `json:"credential"`
	Bundles              map[string]string `json:"bundles"`
	ExchangeBinarySHA256 string            `json:"exchangeBinarySHA256,omitempty"`
}
type bootRelease struct {
	Status           string `json:"status"`
	ID               string `json:"id"`
	Scope            string `json:"scope"`
	KeyID            string `json:"keyId"`
	KeyEpoch         uint32 `json:"keyEpoch"`
	Ciphertext       string `json:"ciphertext"`
	ReceiptSignature string `json:"receiptSignature"`
	ExpiresAt        int64  `json:"expiresAt"`
	Workspace        string `json:"workspace"`
	Node             string `json:"node"`
	Recipient        string `json:"recipient"`
	Session          string `json:"session"`
	Bundle           string `json:"bundle"`
}

var bootID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)
var bootHash = regexp.MustCompile(`^[a-f0-9]{64}$`)
var bootstrapMu sync.Mutex

func bootDigest(raw []byte) string {
	h := sha256.Sum256(raw)
	return hex.EncodeToString(h[:])
}
func bootPath(path string) bool {
	return path != "" && filepath.IsAbs(path) && filepath.Clean(path) == path
}
func bootOpen(path string, private bool) (*os.File, error) {
	if !bootPath(path) {
		return nil, ErrRemoteLocked
	}
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, ErrRemoteLocked
	}
	file := os.NewFile(uintptr(fd), path)
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Uid != uint32(os.Geteuid()) || (private && st.Mode&0077 != 0) || (!private && (st.Mode&0022 != 0 || st.Mode&0111 == 0)) {
		file.Close()
		return nil, ErrRemoteLocked
	}
	return file, nil
}
func bootDecode(raw []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(v) != nil || !errors.Is(d.Decode(new(any)), io.EOF) {
		return ErrRemoteLocked
	}
	return nil
}
func readBootConfig() (bootConfig, error) {
	var c bootConfig
	f, e := bootOpen(os.Getenv(BootstrapEnv), true)
	if e != nil {
		return c, e
	}
	defer f.Close()
	raw, e := io.ReadAll(io.LimitReader(f, 8193))
	if e != nil || len(raw) > 8192 || bootDecode(raw, &c) != nil {
		return bootConfig{}, ErrRemoteLocked
	}
	if c.Format != "wick-workspace-rkms-bootstrap-v1" || !bootID.MatchString(c.Workspace) || !bootID.MatchString(c.Node) || !bootHash.MatchString(c.Recipient) || !bootHash.MatchString(c.KeyID) || c.KeyEpoch == 0 || !bootPath(c.Plugin) || !bootHash.MatchString(c.PluginSHA256) || !bootPath(c.State) || !bootPath(c.Credential) || len(c.Bundles) < 1 || len(c.Bundles) > 2 {
		return bootConfig{}, ErrRemoteLocked
	}
	if !supportedProviderProtocol(c.ProviderProtocol) {
		return bootConfig{}, ErrRemoteLocked
	}
	for k, v := range c.Bundles {
		if k != CoreStore && k != ExchangeStore || !bootHash.MatchString(v) {
			return bootConfig{}, ErrRemoteLocked
		}
	}
	if _, e = bootSigner(c); e != nil {
		return bootConfig{}, e
	}
	return c, nil
}
func bootSigner(c bootConfig) (*ecdsa.PublicKey, error) {
	raw, e := base64.RawURLEncoding.Strict().DecodeString(c.SignerPublicDER)
	if e != nil || base64.RawURLEncoding.EncodeToString(raw) != c.SignerPublicDER {
		return nil, ErrRemoteLocked
	}
	p, e := x509.ParsePKIXPublicKey(raw)
	if e != nil {
		return nil, ErrRemoteLocked
	}
	k, ok := p.(*ecdsa.PublicKey)
	if !ok || k.Curve != elliptic.P256() {
		return nil, ErrRemoteLocked
	}
	return k, nil
}
func verifiedExecutable(path, hash string) (*os.File, error) {
	f, e := bootOpen(path, false)
	if e != nil {
		return nil, e
	}
	h := sha256.New()
	if _, e = io.Copy(h, f); e != nil || hex.EncodeToString(h.Sum(nil)) != hash {
		f.Close()
		return nil, ErrRemoteLocked
	}
	if _, e = f.Seek(0, io.SeekStart); e != nil {
		f.Close()
		return nil, ErrRemoteLocked
	}
	return f, nil
}

// PinRemoteConnectorCommand verifies the owner-pinned native consumer, then
// binds the command to its open executable. The caller closes the descriptor
// after the subprocess starts (or fails to start).
func PinRemoteConnectorCommand(key string, cmd *exec.Cmd) (*os.File, error) {
	if !RemoteConnectorRequired(key) {
		return nil, nil
	}
	if os.Getenv(ModeEnv) != ModeRemote {
		return nil, ErrRemoteLocked
	}
	c, err := readBootConfig()
	if err != nil || !bootHash.MatchString(c.ExchangeBinarySHA256) || !bootHash.MatchString(c.Bundles[ExchangeStore]) {
		return nil, ErrRemoteLocked
	}
	f, err := verifiedExecutable(cmd.Path, c.ExchangeBinarySHA256)
	if err != nil {
		return nil, err
	}
	pinExecutableCommand(cmd, f)
	return f, nil
}

// A descriptor prevents changing the target by replacing its directory entry
// after verification. It does not isolate mutually untrusted same-UID code.
func pinExecutableCommand(cmd *exec.Cmd, file *os.File) {
	cmd.Path = "/proc/self/fd/" + strconv.Itoa(3+len(cmd.ExtraFiles))
	cmd.ExtraFiles = append(cmd.ExtraFiles, file)
}

type boundedOutput struct{ b bytes.Buffer }

func (w *boundedOutput) Write(p []byte) (int, error) {
	if w.b.Len()+len(p) > 8192 {
		return 0, ErrRemoteLocked
	}
	return w.b.Write(p)
}

type bootRunner func(context.Context, bootConfig, string, []byte) ([]byte, error)

// Empty uses the historical wire contract; unknown protocols do not fall
// back to any other provider. Configuration cannot supply executable arguments.
func supportedProviderProtocol(protocol string) bool {
	return protocol == "" || protocol == NativeReleaseCLI
}

func runBootPlugin(ctx context.Context, c bootConfig, store string, public []byte) ([]byte, error) {
	args := bootProviderArgs(c, store, public)
	if len(args) == 0 {
		return nil, ErrRemoteLocked
	}
	f, e := verifiedExecutable(c.Plugin, c.PluginSHA256)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	// Execute the verified open descriptor, not a path which could be swapped
	// between its hash check and exec. Only the ephemeral public key is passed.
	cmd := safeexec.CommandContext(ctx, c.Plugin, args...)
	pinExecutableCommand(cmd, f)
	cmd.Env = []string{} // Never inherit all of the core environment if no allowlisted variable is set.
	for _, k := range []string{"HOME", "PATH", "TMPDIR", "SSL_CERT_FILE", "SSL_CERT_DIR", "LANG", "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY"} {
		if v, ok := os.LookupEnv(k); ok {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
	}
	out := new(boundedOutput)
	cmd.Stdout = out
	cmd.Stderr = io.Discard
	if e = cmd.Run(); e != nil {
		return nil, ErrRemoteLocked
	}
	return out.b.Bytes(), nil
}

func bootProviderArgs(c bootConfig, store string, public []byte) []string {
	var prefix []string
	switch c.ProviderProtocol {
	case "":
		prefix = []string{"node", "kms-unlock"} // compatibility with already pinned providers
	case NativeReleaseCLI:
		prefix = []string{NativeReleaseCommand}
	default:
		return nil
	}
	return append(prefix,
		"--state", c.State,
		"--credential", c.Credential,
		"--scope", store,
		"--key-id", c.KeyID,
		"--key-epoch", strconv.FormatUint(uint64(c.KeyEpoch), 10),
		"--bundle-sha256", c.Bundles[store],
		"--session-public", base64.RawURLEncoding.EncodeToString(public),
	)
}

func bootstrapRemote(store string, c bootConfig, run bootRunner) error {
	bundle := c.Bundles[store]
	if !bootHash.MatchString(bundle) {
		return ErrRemoteLocked
	}
	ctx, cancel := context.WithTimeout(context.Background(), 135*time.Second)
	defer cancel()
	private, e := hpke.MLKEM768X25519().GenerateKey()
	if e != nil {
		return ErrRemoteLocked
	}
	public := private.PublicKey().Bytes()
	raw, e := run(ctx, c, store, public)
	if e != nil {
		return ErrRemoteLocked
	}
	var r bootRelease
	if bootDecode(raw, &r) != nil || r.Status != "released" || !bootID.MatchString(r.ID) || r.Scope != store || r.Workspace != c.Workspace || r.Node != c.Node || r.Recipient != c.Recipient || r.KeyID != c.KeyID || r.KeyEpoch != c.KeyEpoch || r.Bundle != bundle || r.Session != bootDigest(public) || r.ExpiresAt <= time.Now().UnixMilli() || r.ExpiresAt > time.Now().Add(20*time.Second).UnixMilli() {
		return ErrRemoteLocked
	}
	cipher, e := base64.RawURLEncoding.Strict().DecodeString(r.Ciphertext)
	if e != nil || len(cipher) != 1200 {
		return ErrRemoteLocked
	}
	signature, e := base64.RawURLEncoding.Strict().DecodeString(r.ReceiptSignature)
	if e != nil || len(signature) != 64 {
		return ErrRemoteLocked
	}
	signer, e := bootSigner(c)
	if e != nil {
		return e
	}
	receipt, _ := json.Marshal([]any{"wick/kms/release-receipt/v1", c.Workspace, c.Node, store, c.KeyID, c.KeyEpoch, r.ID, bundle, c.Recipient, r.Session, bootDigest(cipher), r.ExpiresAt})
	sum := sha256.Sum256(receipt)
	if !ecdsa.Verify(signer, sum[:], new(big.Int).SetBytes(signature[:32]), new(big.Int).SetBytes(signature[32:])) {
		return ErrRemoteLocked
	}
	info, _ := json.Marshal([]any{"wick/kms/workspace-release/v1", c.Workspace, c.Node, store, c.KeyID, c.KeyEpoch, r.ID, bundle, c.Recipient, r.Session})
	material, e := hpke.Open(private, hpke.HKDFSHA256(), hpke.AES256GCM(), info, cipher)
	if e != nil || len(material) != 64 {
		return ErrRemoteLocked
	}
	defer clear(material)
	return InstallRemoteMaterial(store, material[:32], material[32:])
}
func loadRemoteMaterial(store string) error {
	bootstrapMu.Lock()
	defer bootstrapMu.Unlock()
	remoteRuntime.RLock()
	_, found := remoteRuntime.stores[store]
	remoteRuntime.RUnlock()
	if found {
		return nil
	}
	c, e := readBootConfig()
	if e != nil {
		return e
	}
	if e = bootstrapRemote(store, c, runBootPlugin); e != nil {
		return fmt.Errorf("%w", ErrRemoteLocked)
	}
	return nil
}
