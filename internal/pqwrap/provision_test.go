package pqwrap

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestConcurrentProvision(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "pq")
	type result struct {
		p   Protector
		err error
	}
	results := make(chan result, 8)
	for range cap(results) {
		go func() {
			p, err := Ensure(dir)
			results <- result{p, err}
		}()
	}
	var sealed []byte
	for range cap(results) {
		r := <-results
		if r.err != nil || !r.p.Enabled() {
			t.Fatal("provision", r.err)
		}
		if sealed == nil {
			sealed = r.p.Seal("test", []byte("value"))
		}
		if got, err := r.p.Open("test", sealed, false); err != nil || string(got) != "value" {
			t.Fatal("key mismatch", err)
		}
	}
	if err := os.Remove(filepath.Join(dir, "bundle")); err != nil {
		t.Fatal(err)
	}
	if _, err := Ensure(dir); err == nil {
		t.Fatal("silently regenerated missing bundle")
	}
}

// A pre-created empty directory (for example a container volume mount
// point, often 0755) is provisioned in place, once, by concurrent starters.
func TestProvisionIntoEmptyDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "pq")
	if err := os.Mkdir(dir, 0755); err != nil {
		t.Fatal(err)
	}
	type result struct {
		p   Protector
		err error
	}
	results := make(chan result, 8)
	for range cap(results) {
		go func() {
			p, err := Ensure(dir)
			results <- result{p, err}
		}()
	}
	var sealed []byte
	for range cap(results) {
		r := <-results
		if r.err != nil || !r.p.Enabled() {
			t.Fatal("provision into empty dir", r.err)
		}
		if sealed == nil {
			sealed = r.p.Seal("test", []byte("value"))
		}
		if got, err := r.p.Open("test", sealed, false); err != nil || string(got) != "value" {
			t.Fatal("key mismatch", err)
		}
	}
	st, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && st.Mode().Perm() != 0700 {
		t.Fatalf("directory mode %v, want 0700", st.Mode().Perm())
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() != "private.key" && e.Name() != "public.key" && e.Name() != "bundle" {
			t.Fatalf("leftover entry %q", e.Name())
		}
	}
	again, err := Ensure(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := again.Open("test", sealed, false); err != nil || string(got) != "value" {
		t.Fatal("reload changed the key", err)
	}
}
