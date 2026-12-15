package main

import (
	"archive/tar"
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func driverTestTar(t *testing.T, name string, kind byte) []byte {
	t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	h := &tar.Header{Name: name, Mode: 0644, Typeflag: kind}
	if kind == tar.TypeReg {
		h.Size = 2
	}
	if err := w.WriteHeader(h); err != nil {
		t.Fatal(err)
	}
	if kind == tar.TypeReg {
		if _, err := w.Write([]byte("ok")); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestExtractDriverPackage(t *testing.T) {
	dir := t.TempDir()
	if err := extractDriverPackage(bytes.NewReader(driverTestTar(t, "package/cli.js", tar.TypeReg)), dir); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "package", "cli.js"))
	if err != nil || string(got) != "ok" {
		t.Fatalf("extracted driver = %q, err = %v", got, err)
	}
}

func TestExtractDriverPackageRejectsUnsafeEntries(t *testing.T) {
	for _, tc := range []struct {
		name string
		kind byte
	}{
		{"../outside", tar.TypeReg},
		{"package/../../outside", tar.TypeReg},
		{"/absolute", tar.TypeReg},
		{"other/file", tar.TypeReg},
		{"package/link", tar.TypeSymlink},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := extractDriverPackage(bytes.NewReader(driverTestTar(t, tc.name, tc.kind)), t.TempDir()); err == nil {
				t.Fatal("accepted unsafe entry")
			}
		})
	}
}
