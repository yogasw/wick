//go:build !linux

package snapshot

import "errors"

func verifyMemoryScratch(string) error {
	return errors.New("snapshot plaintext staging requires a verified Linux tmpfs mount")
}
