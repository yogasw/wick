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

const cfgMappingSetup = "logical_mapping_setup_profile"

func (c *pairingController) mappingSetupTick(ctx context.Context, profile string) (string, error) {
	return "Native mapping setup unsupported on this platform", errors.New("unsupported platform")
}
