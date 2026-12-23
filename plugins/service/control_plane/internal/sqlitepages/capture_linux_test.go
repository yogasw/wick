//go:build linux && !android

package sqlitepages

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	_ "github.com/glebarez/go-sqlite"
)

func TestOnlineCaptureWALPageDelta(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(dir, "live.sqlite")
	db, err := sql.Open("sqlite", src)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec("PRAGMA page_size=4096; PRAGMA journal_mode=WAL; PRAGMA wal_autocheckpoint=0; CREATE TABLE notes(id INTEGER PRIMARY KEY, body BLOB); CREATE TABLE creds(id INTEGER PRIMARY KEY,cipher BLOB); CREATE TABLE pair(id INTEGER PRIMARY KEY,n INTEGER); INSERT INTO pair VALUES(1,0),(2,0);"); err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(src, 0600); err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 512; i++ {
		if _, err = tx.Exec("INSERT INTO notes VALUES(?,zeroblob(3900))", i); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = tx.Exec("INSERT INTO creds VALUES(1,zeroblob(128))"); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	const max = 8 << 20
	guard := func(context.Context) error { return nil }
	first := filepath.Join(dir, "first.sqlite")
	base, err := CaptureOnline(ctx, src, first, max, guard)
	if err != nil {
		t.Fatal(err)
	}
	// All modifications remain in the WAL; the source connection stays open.
	tx, err = db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec("UPDATE notes SET body=? WHERE id=5", bytes.Repeat([]byte{0x55}, 3900)); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec("DELETE FROM notes WHERE id=2; INSERT INTO notes VALUES(513,zeroblob(3900)); ALTER TABLE notes ADD COLUMN extra TEXT; UPDATE creds SET cipher=X'1234' WHERE id=1"); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	second := filepath.Join(dir, "second.sqlite")
	capture, err := CaptureOnline(ctx, src, second, max, guard)
	if err != nil {
		t.Fatal(err)
	}
	a, err := os.Open(first)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := os.Open(second)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	var changed []Page
	manifest, err := Plan(ctx, a, b, base.Size, capture.Size, max, 2, func(p Page) error { changed = append(changed, Page{p.Number, bytes.Clone(p.Data)}); return nil })
	if err != nil {
		t.Fatal(err)
	}
	if len(changed) == 0 || int64(len(changed)*manifest.PageSize)*10 >= capture.Size {
		t.Fatalf("delta is not small: %d pages vs %d bytes", len(changed), capture.Size)
	}
	out, err := os.OpenFile(filepath.Join(dir, "replay.sqlite"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	i := 0
	err = Replay(ctx, a, out, manifest, 1, max, func() (Page, error) {
		if i == len(changed) {
			return Page{}, io.EOF
		}
		p := changed[i]
		i++
		return p, nil
	})
	out.Close()
	if err != nil {
		t.Fatal(err)
	}
	snap, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "replay.sqlite")+"?mode=ro&immutable=1")
	if err != nil {
		t.Fatal(err)
	}
	defer snap.Close()
	var check string
	var rows int
	var cred []byte
	if err = snap.QueryRow("PRAGMA quick_check").Scan(&check); err != nil || check != "ok" {
		t.Fatalf("quick_check %q %v", check, err)
	}
	if err = snap.QueryRow("SELECT count(*) FROM notes").Scan(&rows); err != nil || rows != 512 {
		t.Fatalf("row count %d %v", rows, err)
	}
	if err = snap.QueryRow("SELECT cipher FROM creds WHERE id=1").Scan(&cred); err != nil || !bytes.Equal(cred, []byte{0x12, 0x34}) {
		t.Fatal("opaque credential BLOB not recovered")
	}
	t.Logf("page-preserving WAL snapshot %d bytes; %d changed pages (%d bytes)", capture.Size, len(changed), len(changed)*manifest.PageSize)

	// The online backup must never capture half of one writer transaction,
	// even while the source is busy committing updates.
	done := make(chan error, 1)
	go func() {
		for n := 1; n <= 20; n++ {
			if _, e := db.Exec("UPDATE pair SET n=?", n); e != nil {
				done <- e
				return
			}
			time.Sleep(time.Millisecond)
		}
		done <- nil
	}()
	third := filepath.Join(dir, "concurrent.sqlite")
	if _, err = CaptureOnline(ctx, src, third, max, guard); err != nil {
		t.Fatal(err)
	}
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	concurrent, err := sql.Open("sqlite", "file:"+third+"?mode=ro&immutable=1")
	if err != nil {
		t.Fatal(err)
	}
	defer concurrent.Close()
	var lo, hi int
	if err = concurrent.QueryRow("SELECT min(n),max(n) FROM pair").Scan(&lo, &hi); err != nil || lo != hi {
		t.Fatalf("inconsistent transaction: %d %d %v", lo, hi, err)
	}
}
func TestOnlineCaptureFailsClosed(t *testing.T) {
	dir := t.TempDir()
	_ = os.Chmod(dir, 0700)
	src := filepath.Join(dir, "fixture.sqlite")
	db, err := sql.Open("sqlite", src)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec("CREATE TABLE t(id INTEGER PRIMARY KEY, data BLOB); INSERT INTO t VALUES(1,zeroblob(400000))"); err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(src, 0600); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(dir, "denied.sqlite")
	count := 0
	_, err = CaptureOnline(t.Context(), src, dest, 2<<20, func(context.Context) error {
		count++
		if count >= 3 {
			return errors.New("revoked lease")
		}
		return nil
	})
	if err == nil {
		t.Fatal("revoked source guard accepted")
	}
	if _, statErr := os.Lstat(dest); !os.IsNotExist(statErr) {
		t.Fatal("failed capture retained detached plaintext")
	}
	if _, err = CaptureOnline(t.Context(), src, dest, 512, func(context.Context) error { return nil }); err == nil {
		t.Fatal("excessive source accepted")
	}
	if _, statErr := os.Lstat(dest); !os.IsNotExist(statErr) {
		t.Fatal("oversize wrote destination")
	}
	if err = os.WriteFile(dest, []byte("existing"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = CaptureOnline(t.Context(), src, dest, 2<<20, func(context.Context) error { return nil }); err == nil {
		t.Fatal("overwrote existing destination")
	}
	if got, _ := os.ReadFile(dest); string(got) != "existing" {
		t.Fatal("existing file changed")
	}
}
