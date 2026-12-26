package sqlitepages

import (
	"bytes"
	"database/sql"
	"io"
	"os"
	"path/filepath"
	"testing"

	_ "github.com/glebarez/go-sqlite"
)

func TestDetachedSQLitePageDelta(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	source := filepath.Join(dir, "fixture.sqlite")
	open := func(p string) *sql.DB {
		d, e := sql.Open("sqlite", p)
		if e != nil {
			t.Fatal(e)
		}
		return d
	}
	db := open(source)
	if _, e := db.Exec("PRAGMA page_size=4096; CREATE TABLE notes(id INTEGER PRIMARY KEY,body BLOB); CREATE TABLE credentials(id INTEGER PRIMARY KEY,cipher BLOB)"); e != nil {
		t.Fatal(e)
	}
	tx, e := db.Begin()
	if e != nil {
		t.Fatal(e)
	}
	for n := 1; n <= 400; n++ {
		if _, e = tx.Exec("INSERT INTO notes VALUES(?,zeroblob(3900))", n); e != nil {
			t.Fatal(e)
		}
	}
	if _, e = tx.Exec("INSERT INTO credentials VALUES(1,zeroblob(512))"); e != nil {
		t.Fatal(e)
	}
	if e = tx.Commit(); e != nil {
		t.Fatal(e)
	}
	db.Close()
	before, e := os.ReadFile(source)
	if e != nil {
		t.Fatal(e)
	}
	db = open(source)
	tx, e = db.Begin()
	if e != nil {
		t.Fatal(e)
	}
	if _, e = tx.Exec("UPDATE notes SET body=? WHERE id=2; DELETE FROM notes WHERE id=3; INSERT INTO notes VALUES(401,zeroblob(3900)); ALTER TABLE notes ADD COLUMN extra TEXT", bytes.Repeat([]byte{5}, 3900)); e != nil {
		t.Fatal(e)
	}
	if _, e = tx.Exec("UPDATE credentials SET cipher=? WHERE id=1", bytes.Repeat([]byte{0x9c}, 512)); e != nil {
		t.Fatal(e)
	}
	if e = tx.Commit(); e != nil {
		t.Fatal(e)
	}
	rollback, e := db.Begin()
	if e != nil {
		t.Fatal(e)
	}
	if _, e = rollback.Exec("DELETE FROM notes"); e != nil {
		t.Fatal(e)
	}
	if e = rollback.Rollback(); e != nil {
		t.Fatal(e)
	}
	db.Close()
	after, e := os.ReadFile(source)
	if e != nil {
		t.Fatal(e)
	}
	const limit = 8 << 20
	var pages []Page
	m, e := Plan(ctx, bytes.NewReader(before), bytes.NewReader(after), int64(len(before)), int64(len(after)), limit, 2, func(p Page) error { pages = append(pages, Page{p.Number, bytes.Clone(p.Data)}); return nil })
	if e != nil {
		t.Fatal(e)
	}
	if len(pages) == 0 || len(pages)*m.PageSize >= len(after) {
		t.Fatal("fixture did not exercise smaller wire delta")
	}
	t.Logf("detached fixture image bytes=%d changed page payload=%d", len(after), len(pages)*m.PageSize)
	replay := func(name string, manifest Manifest, last uint64, pp []Page, want bool) {
		t.Helper()
		out, e := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
		if e != nil {
			t.Fatal(e)
		}
		i := 0
		next := func() (Page, error) {
			if i >= len(pp) {
				return Page{}, io.EOF
			}
			p := pp[i]
			i++
			return p, nil
		}
		e = Replay(ctx, bytes.NewReader(before), out, manifest, last, limit, next)
		out.Close()
		if (e == nil) != want {
			t.Fatalf("%s expected %v got %v", name, want, e)
		}
		if !want {
			return
		}
		got, e := os.ReadFile(out.Name())
		if e != nil || !bytes.Equal(got, after) {
			t.Fatal("target mismatch")
		}
		check := open(out.Name())
		defer check.Close()
		var status string
		if e = check.QueryRow("PRAGMA quick_check").Scan(&status); e != nil || status != "ok" {
			t.Fatal("SQLite integrity")
		}
		var opaque []byte
		if e = check.QueryRow("SELECT cipher FROM credentials WHERE id=1").Scan(&opaque); e != nil || !bytes.Equal(opaque, bytes.Repeat([]byte{0x9c}, 512)) {
			t.Fatal("opaque fixture mismatch")
		}
		var count int
		if e = check.QueryRow("SELECT COUNT(*) FROM notes").Scan(&count); e != nil || count != 400 {
			t.Fatal("update/delete/rollback mismatch")
		}
	}
	replay("detached.sqlite", m, 1, pages, true)
	wrong := m
	wrong.Base.SHA[0] ^= 1
	replay("wrong-base", wrong, 1, pages, false)
	wrong = m
	wrong.Target.SHA[0] ^= 1
	replay("wrong-target", wrong, 1, pages, false)
	replay("gap", m, 0, pages, false)
	replay("replay", m, 2, pages, false)
	corrupt := append([]Page(nil), pages...)
	corrupt[0].Data = bytes.Clone(corrupt[0].Data)
	corrupt[0].Data[0] ^= 1
	replay("tamper", m, 1, corrupt, false)
	replay("missing", m, 1, pages[:len(pages)-1], false)
	replay("extra", m, 1, append(append([]Page(nil), pages...), pages[0]), false)
	_, e = Plan(ctx, bytes.NewReader(before), bytes.NewReader(after), int64(len(before)), int64(len(after)), 512, 2, func(Page) error { return nil })
	if e == nil {
		t.Fatal("size bound ignored")
	}
}
