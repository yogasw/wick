//go:build !linux || android

package main

func (c *pairingController) superviseWake() {}
