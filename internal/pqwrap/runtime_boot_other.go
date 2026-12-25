//go:build !linux

package pqwrap

import (
	"os"
	"os/exec"
)

const BootstrapEnv = "WICK_KMS_BOOTSTRAP_FILE"

func loadRemoteMaterial(store string) error { return ErrRemoteLocked }

// PinRemoteConnectorCommand denies remote consumer startup without a native
// descriptor-based verification path.
func PinRemoteConnectorCommand(key string, _ *exec.Cmd) (*os.File, error) {
	if RemoteConnectorRequired(key) {
		return nil, ErrRemoteLocked
	}
	return nil, nil
}
