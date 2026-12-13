package main

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func TestNativeArgs(t *testing.T) {
	args, err := nativeArgs(`["daily:append","content=- [ ] Buy groceries"]`, "My Notes")
	want := []string{"vault=My Notes", "daily:append", "content=- [ ] Buy groceries"}
	if err != nil || !reflect.DeepEqual(args, want) {
		t.Fatalf("args=%q err=%v", args, err)
	}
	args, err = nativeArgs(`["vault=Other","search","query=meeting notes","format=json"]`, "My Notes")
	if err != nil || len(args) != 4 || args[0] != "vault=Other" {
		t.Fatalf("explicit vault was overwritten: args=%q err=%v", args, err)
	}
	for _, invalid := range []string{`[]`, `[""]`, `["read",42]`, `["read","a\u0000b"]`} {
		if _, err := nativeArgs(invalid, ""); err == nil {
			t.Errorf("accepted %s", invalid)
		}
	}
}

func TestNativeCLIResult(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test fixture uses a POSIX executable")
	}
	bin := filepath.Join(t.TempDir(), "obsidian")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\"\nexit 3\n"), 0700); err != nil {
		t.Fatal(err)
	}
	args, err := nativeArgs(`["eval","code=const x = 1; x"]`, "Notes")
	if err != nil {
		t.Fatal(err)
	}
	result, err := executeCLI(t.Context(), bin, args)
	if err != nil || result.ExitCode != 3 || result.Stdout != strings.Join(args, "\n")+"\n" || result.Truncated {
		t.Fatalf("result=%+v err=%v", result, err)
	}
}

func TestFolderArgs(t *testing.T) {
	args, err := folderArgs(`Projects/Plan "A"`, "Notes")
	if err != nil || args[0] != "vault=Notes" || args[1] != "eval" ||
		!strings.Contains(args[2], `createFolder("Projects/Plan \"A\"")`) {
		t.Fatalf("args=%q err=%v", args, err)
	}
	if _, err := folderArgs("../outside", "Notes"); err == nil {
		t.Fatal("accepted a parent directory")
	}
}
