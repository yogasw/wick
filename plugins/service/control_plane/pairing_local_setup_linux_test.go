//go:build linux && !android

package main

import (
	"encoding/json"
	"strings"
	"testing"

	wickplugin "github.com/yogasw/wick/pkg/plugin"
)

func TestLocalSetupContextRequiresExactNonSecretSettings(t *testing.T) {
	context := wickplugin.LocalSetupContext{
		WickVersion: "fixture-version",
		Settings: map[string]string{
			cfgPairState: "", cfgPairCredential: "", cfgPairVersion: "",
		},
	}
	data, err := json.Marshal(context)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := readLocalPairingSettings(strings.NewReader(string(data))); err != nil {
		t.Fatal(err)
	}
	if _, err := readLocalPairingSettings(strings.NewReader(string(data) + strings.Repeat(" ", 4096))); err == nil {
		t.Fatal("oversized setup context accepted")
	}
	delete(context.Settings, cfgPairVersion)
	incomplete, err := json.Marshal(context)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := readLocalPairingSettings(strings.NewReader(string(incomplete))); err == nil {
		t.Fatal("incomplete setup context accepted")
	}
	if _, err := readLocalPairingSettings(strings.NewReader("{")); err == nil {
		t.Fatal("malformed setup context accepted")
	}
	context.Settings["unexpected"] = "synthetic"
	data, err = json.Marshal(context)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := readLocalPairingSettings(strings.NewReader(string(data))); err == nil {
		t.Fatal("wrong settings accepted")
	}
}
