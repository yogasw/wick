//go:build !linux

package snapshotstream

import "errors"

func checkTransferScratch(string) error {
	return errors.New("streaming restore needs verified memory-backed staging on this platform")
}
