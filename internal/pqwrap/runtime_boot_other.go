//go:build !linux

package pqwrap

const BootstrapEnv = "WICK_KMS_BOOTSTRAP_FILE"

func loadRemoteMaterial(store string) error { return ErrRemoteLocked }
func VerifyRemoteExchangeBinary(path string) error {
	if RemoteRequired() {
		return ErrRemoteLocked
	}
	return nil
}
