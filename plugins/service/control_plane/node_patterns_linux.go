//go:build linux && !android

package main

import (
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"regexp"
)

var recoveryFingerprint = regexp.MustCompile(`^[a-f0-9]{64}$`)
var syncReference = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)

var errJoinSourceRuntime = errors.New("join source runtime unavailable")
var errJoinBootstrapSetup = errors.New("join bootstrap setup unavailable")

// Continuous native sync was removed; sync ops run only on a provisioned physical source.
var errSyncBindings = errors.New("native sync unavailable: provision physical sync (sync-status/sync-supervisor run only on a physical source)")

func validReceiverFingerprint(value string) bool {
	b, err := base64.RawURLEncoding.DecodeString(value)
	return err == nil && len(b) == 32 && base64.RawURLEncoding.EncodeToString(b) == value
}

// configuredReplicaTrustFile locates the protected Join trust manifest
// (WICK_REPLICA_TRUST_FILE or the default path). A path convention only.
func configuredReplicaTrustFile(home string) string {
	path := os.Getenv("WICK_REPLICA_TRUST_FILE")
	if path == "" {
		return defaultReplicaTrustFile(home)
	}
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || filepath.Dir(path) == path {
		return ""
	}
	return path
}

func defaultReplicaTrustFile(home string) string {
	if !filepath.IsAbs(home) {
		return ""
	}
	return filepath.Join(home, ".config", "wick-control-plane", "replica-trust.json")
}

// configuredValidationTrustFile locates the same-node rebaseline validation
// trust manifest (WICK_VALIDATION_TRUST_FILE or the default path). It is
// separate from the Join trust so a source that also holds a Join trust can
// run same-node validation without touching it. A path convention only.
func configuredValidationTrustFile(home string) string {
	path := os.Getenv("WICK_VALIDATION_TRUST_FILE")
	if path == "" {
		return defaultValidationTrustFile(home)
	}
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || filepath.Dir(path) == path {
		return ""
	}
	return path
}

func defaultValidationTrustFile(home string) string {
	if !filepath.IsAbs(home) {
		return ""
	}
	return filepath.Join(home, ".config", "wick-control-plane", "validation-trust.json")
}
