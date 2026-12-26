//go:build !linux

package snapshot

func renameRecoveryExclusive(string, string) error { return ErrOfflineRestoreDestination }
