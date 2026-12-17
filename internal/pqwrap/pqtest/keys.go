// Package pqtest provisions temporary key files for encryption integration tests.
package pqtest

import (
	"path/filepath"
	"testing"

	"github.com/yogasw/wick/internal/pqwrap"
)

// Provision creates a fresh key set in dir using the operator commands.
func Provision(t *testing.T, dir string) pqwrap.Protector {
	t.Helper()
	private := filepath.Join(dir, "private.key")
	public := filepath.Join(dir, "public.key")
	bundle := filepath.Join(dir, "bundle")
	for _, args := range [][]string{
		{"keygen", private}, {"public", private, public}, {"bundle", public, bundle},
	} {
		cmd := pqwrap.Command()
		cmd.SetArgs(args)
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}
	}
	p, err := pqwrap.FromFiles(private, bundle)
	if err != nil {
		t.Fatal(err)
	}
	return p
}
