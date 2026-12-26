package sqlitepages

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"errors"
	_ "github.com/glebarez/go-sqlite"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestIndexedDeltaBudgetAndReceiptBoundCheckpoint(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "fixture.sqlite")
	db, e := sql.Open("sqlite", src)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = db.Exec("PRAGMA page_size=4096; CREATE TABLE t(id INTEGER PRIMARY KEY,v BLOB)"); e != nil {
		t.Fatal(e)
	}
	for n := 1; n <= 100; n++ {
		if _, e = db.Exec("INSERT INTO t VALUES(?,zeroblob(3900))", n); e != nil {
			t.Fatal(e)
		}
	}
	db.Close()
	b, e := os.ReadFile(src)
	if e != nil {
		t.Fatal(e)
	}
	const max = 8 << 20
	base, e := Index(t.Context(), bytes.NewReader(b), int64(len(b)), max, 1)
	if e != nil {
		t.Fatal(e)
	}
	if base.Image.SHA != sha256.Sum256(b) {
		t.Fatal("whole digest mismatch")
	}
	if _, _, e = PlanIndexed(t.Context(), base, base.Image, 1, bytes.NewReader(b), int64(len(b)), max, 4096, func(Page) error { t.Fatal("no-change emitted"); return nil }); !errors.Is(e, ErrNoChanges) {
		t.Fatal(e)
	}
	db, e = sql.Open("sqlite", src)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = db.Exec("UPDATE t SET v=? WHERE id BETWEEN 1 AND 5", bytes.Repeat([]byte{3}, 3900)); e != nil {
		t.Fatal(e)
	}
	db.Close()
	target, e := os.ReadFile(src)
	if e != nil {
		t.Fatal(e)
	}
	emitted := 0
	if _, _, e = PlanIndexed(t.Context(), base, base.Image, 1, bytes.NewReader(target), int64(len(target)), max, 4096, func(Page) error { emitted++; return nil }); !errors.Is(e, ErrDeltaBudget) || emitted != 0 {
		t.Fatalf("oversize emitted %d pages %v", emitted, e)
	}
	wrong := base.Image
	wrong.SHA[0] ^= 1
	if _, _, e = PlanIndexed(t.Context(), base, wrong, 1, bytes.NewReader(target), int64(len(target)), max, max, func(Page) error { return nil }); e == nil {
		t.Fatal("unverified base accepted")
	}
	var pages []Page
	m, next, e := PlanIndexed(t.Context(), base, base.Image, 1, bytes.NewReader(target), int64(len(target)), max, 64<<10, func(p Page) error { pages = append(pages, Page{p.Number, bytes.Clone(p.Data)}); return nil })
	if e != nil {
		t.Fatal(e)
	}
	if next.Generation != 2 || next.Image != m.Target || base.Generation != 1 || len(pages) == 0 {
		t.Fatal("checkpoint advanced incorrectly")
	}
	out, e := os.OpenFile(filepath.Join(dir, "restored.sqlite"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if e != nil {
		t.Fatal(e)
	}
	i := 0
	e = Replay(t.Context(), bytes.NewReader(b), out, m, 1, max, func() (Page, error) {
		if i == len(pages) {
			return Page{}, io.EOF
		}
		p := pages[i]
		i++
		return p, nil
	})
	out.Close()
	if e != nil {
		t.Fatal(e)
	}
	got, e := os.ReadFile(out.Name())
	if e != nil || !bytes.Equal(got, target) {
		t.Fatal("indexed replay mismatch")
	}
}
