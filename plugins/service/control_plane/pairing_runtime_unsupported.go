//go:build !linux || android

package main

import (
	"context"
	"errors"
)

func (c *pairingController) inspect(context.Context) pairingStatus {
	return pairingStatus{Detail: "Native device pairing is currently available only on Linux (not Android)."}
}
func (c *pairingController) prepare(context.Context, pairingStatus, string, string) error {
	return errors.New("unsupported platform")
}
func (c *pairingController) enroll(context.Context, pairingStatus, []byte) error {
	return errors.New("unsupported platform")
}
func (c *pairingController) heartbeat(context.Context, pairingStatus) error {
	return errors.New("unsupported platform")
}
