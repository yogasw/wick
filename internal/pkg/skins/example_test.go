package skins

import (
	"path/filepath"
	"testing"
)

// The example skins shipped in plugins/skin are what the docs and the
// built-in skill point authors at, so they must always pass validation.
func TestExampleSkinsAreValid(t *testing.T) {
	dirs, _ := filepath.Glob(filepath.Join("..", "..", "..", "plugins", "skin", "*", ManifestFile))
	if len(dirs) == 0 {
		t.Fatal("no example skins found under plugins/skin")
	}
	for _, m := range dirs {
		dir := filepath.Dir(m)
		if filepath.Base(dir) == "_template" {
			continue
		}
		files, err := readTree(dir)
		if err != nil {
			t.Fatalf("%s: %v", dir, err)
		}
		if _, _, errs := Validate(files, filepath.Base(dir)); len(errs) != 0 {
			t.Errorf("%s: %v", dir, errs)
		}
	}
}
