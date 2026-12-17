package pqwrap

import (
	"os"
	"path/filepath"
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
