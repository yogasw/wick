package main

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateRepoPathRelativeHint(t *testing.T) {
	err := ValidateRepoPath("no-such-repo-dir")
	if err == nil || !strings.Contains(err.Error(), "absolute path") {
		t.Fatalf("relative missing path must hint at an absolute path, got %v", err)
	}
	abs := filepath.Join(t.TempDir(), "missing")
	err = ValidateRepoPath(abs)
	if err == nil || strings.Contains(err.Error(), "absolute path") {
		t.Fatalf("absolute missing path keeps the plain error, got %v", err)
	}
}
