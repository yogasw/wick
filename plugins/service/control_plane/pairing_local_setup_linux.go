//go:build linux && !android

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"

	wickplugin "github.com/yogasw/wick/pkg/plugin"
	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

func localPairingSettings() *[]string {
	keys := localPairingSettingKeys()
	return &keys
}

func localPairingSettingKeys() []string {
	return []string{cfgPairState, cfgPairCredential, cfgPairVersion}
}

func runLocalPairingSetup(entrypoint string) int {
	if unsupportedPairingShell() {
		fmt.Fprintln(os.Stderr, "Native device pairing is not verified on Termux/Android.")
		return 2
	}
	if entrypoint == wickplugin.LocalSetupProbe {
		fmt.Fprintln(os.Stdout, wickplugin.LocalSetupProtocol)
		return 0
	}
	settingsFile := os.NewFile(4, "local-setup-context")
	if settingsFile == nil {
		fmt.Fprintln(os.Stderr, "Pairing setup requires the local Wick command.")
		return 2
	}
	defer settingsFile.Close()
	settings, err := readLocalPairingSettings(settingsFile)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	version := settings.Settings[cfgPairVersion]
	if strings.TrimSpace(version) == "" {
		version = settings.WickVersion
	}
	args := []string{"-state", settings.Settings[cfgPairState], "-credential", settings.Settings[cfgPairCredential], "-version", version}
	if settings.ConfirmExclusions {
		args = append(args, "-confirm-exclusions")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, unix.SIGTERM)
	defer cancel()
	if err := runGatePairingCLI(ctx, args, os.Stdout, readPairingTerminal, nil); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

func readLocalPairingSettings(input io.Reader) (wickplugin.LocalSetupContext, error) {
	var settings wickplugin.LocalSetupContext
	keys := localPairingSettingKeys()
	data, err := io.ReadAll(io.LimitReader(input, wickplugin.LocalSetupMaxContext+1))
	if err != nil || len(data) > wickplugin.LocalSetupMaxContext || json.Unmarshal(data, &settings) != nil ||
		strings.TrimSpace(settings.WickVersion) == "" || len(settings.Settings) != len(keys) {
		return wickplugin.LocalSetupContext{}, errors.New("invalid local pairing setup context")
	}
	for _, key := range keys {
		if _, ok := settings.Settings[key]; !ok {
			return wickplugin.LocalSetupContext{}, errors.New("invalid local pairing setup settings")
		}
	}
	return settings, nil
}

func readPairingTerminal() ([]byte, error) {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) || !term.IsTerminal(int(os.Stderr.Fd())) {
		return nil, errors.New("enter the one-time token in a local terminal")
	}
	fmt.Fprint(os.Stderr, "One-time pairing token or ticket (hidden): ")
	token, err := term.ReadPassword(fd)
	fmt.Fprintln(os.Stderr)
	return token, err
}
