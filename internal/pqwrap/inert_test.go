package pqwrap

import "testing"

// Without the control-plane plugin the remote key mode is never set, so core
// keeps its local key path and never waits for a KMS release.
func TestCoreInertWithoutRemoteMode(t *testing.T) {
	t.Setenv(ModeEnv, "")
	if RemoteRequired() || RemoteConnectorRequired(ExchangeStore) {
		t.Fatal("remote key mode active without the plugin")
	}
	t.Setenv(ModeEnv, "local")
	if RemoteRequired() {
		t.Fatal("explicit local mode treated as remote")
	}
}
