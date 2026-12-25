package pqwrap

import (
	"errors"
	"os"
	"path/filepath"
	"sync"

	"github.com/yogasw/wick/internal/appname"
)

const (
	// NativeReleaseCLI is the fixed native executable protocol for RKMS release.
	NativeReleaseCLI = "wick-native-release-cli-v1"
	// NativeReleaseCommand is the versioned executable entrypoint for that protocol.
	NativeReleaseCommand = "rkms-release-v1"

	ModeEnv       = "WICK_KMS_MODE"
	ModeRemote    = "workspace-rkms"
	CoreStore     = "core"
	ExchangeStore = "secure_exchange"
)

var ErrRemoteLocked = errors.New("workspace RKMS is locked: verified startup release required")

// RemoteRequired treats an unrecognised setting as non-local; no local fallback.
func RemoteRequired() bool {
	mode := os.Getenv(ModeEnv)
	return mode != "" && mode != "local"
}

// RemoteConnectorRequired identifies the existing core-owned native consumer
// of an independent store. A connector manifest cannot assign this role.
func RemoteConnectorRequired(key string) bool {
	return key == ExchangeStore && RemoteRequired()
}

type runtimeMaterial struct {
	protector Protector
	master    [32]byte
}

var remoteRuntime = struct {
	sync.RWMutex
	stores map[string]runtimeMaterial
}{stores: make(map[string]runtimeMaterial)}

// InstallRemoteMaterial is the in-process boundary for the native trusted
// release provider, AFTER one-time approval, session binding, receipt
// verification and decryption. It does not implement those prerequisites.
// Never expose it via RPC or configuration. The provider clears its input
// buffers when this returns. A running process cannot replace its keys.
func InstallRemoteMaterial(store string, master, deployment []byte) error {
	if os.Getenv(ModeEnv) != ModeRemote || (store != CoreStore && store != ExchangeStore) || len(master) != 32 || len(deployment) != 32 {
		return ErrRemoteLocked
	}
	if err := rejectLocalEnv(); err != nil {
		return err
	}
	protector, err := protectorFromSecret(deployment)
	if err != nil {
		return ErrRemoteLocked
	}
	remoteRuntime.Lock()
	defer remoteRuntime.Unlock()
	if _, exists := remoteRuntime.stores[store]; exists {
		return ErrRemoteLocked
	}
	var material runtimeMaterial
	copy(material.master[:], master)
	material.protector = protector
	remoteRuntime.stores[store] = material
	return nil
}

func rejectLocalEnv() error {
	for _, name := range []string{"WICK_ENC_KEY", "WICK_ENC_DISABLE", "WICK_PQ_PRIVATE_FILE", "WICK_PQ_BUNDLE_FILE"} {
		if os.Getenv(name) != "" {
			return errors.New("local encryption environment conflicts with workspace RKMS")
		}
	}
	return nil
}

// RemoteMaterial returns an isolated master copy and an opaque protector to
// trusted internal cipher consumers. Clear the copy when finished; never
// put it into config or logs.
func RemoteMaterial(store string) ([]byte, Protector, error) {
	if os.Getenv(ModeEnv) != ModeRemote {
		return nil, Protector{}, ErrRemoteLocked
	}
	if err := rejectLocalEnv(); err != nil {
		return nil, Protector{}, err
	}
	remoteRuntime.RLock()
	m, found := remoteRuntime.stores[store]
	remoteRuntime.RUnlock()
	if !found {
		if err := loadRemoteMaterial(store); err != nil {
			return nil, Protector{}, ErrRemoteLocked
		}
		remoteRuntime.RLock()
		m, found = remoteRuntime.stores[store]
		remoteRuntime.RUnlock()
	}
	if !found || !m.protector.Enabled() {
		return nil, Protector{}, ErrRemoteLocked
	}
	return append([]byte(nil), m.master[:]...), m.protector, nil
}

// RejectLocalFiles detects legacy keys in active paths without reading or
// deleting them. An explicit reviewed migration must retire the keys.
func RejectLocalFiles(paths ...string) error {
	for _, path := range paths {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			return errors.New("managed local key files must be retired before workspace RKMS boot")
		}
	}
	return nil
}
func CoreRemoteMaterial() ([]byte, Protector, error) {
	if err := RejectLocalFiles(filepath.Join(appname.DataDir(), "pq", "private.key")); err != nil {
		return nil, Protector{}, err
	}
	return RemoteMaterial(CoreStore)
}
