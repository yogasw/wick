package exchange

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"github.com/yogasw/wick/internal/enc"
	"github.com/yogasw/wick/internal/entity"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func setup(t *testing.T) (*Service, *http.ServeMux) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	sql, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sql.SetMaxOpenConns(1)
	t.Cleanup(func() { sql.Close() })
	if err := db.AutoMigrate(&entity.Exchange{}); err != nil {
		t.Fatal(err)
	}
	c, err := enc.New(random())
	if err != nil {
		t.Fatal(err)
	}
	s := New(db, c)
	mux := http.NewServeMux()
	who := func(r *http.Request) string { return r.Header.Get("User") }
	s.Register(mux, func(h http.Handler) http.Handler { return h }, who, who)
	return s, mux
}

func call(h http.Handler, path, op, id, key, share, user string, data []byte) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/exchange/"+path, bytes.NewReader(data))
	r.Header.Set("User", user)
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	r.Header.Set("X-Exchange-ID", id)
	r.Header.Set("X-Exchange-Key", key)
	r.Header.Set("X-Exchange-Action", op)
	r.Header.Set("X-Exchange-Share", share)
	r.Header.Set("X-Exchange-Name", "test.txt")
	if op == "send" && share != "" {
		r.Header.Set("X-Password-Bytes", "10")
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func inspect(t *testing.T, h http.Handler, path, id string) details {
	t.Helper()
	res := call(h, path, "info", id, "", "", "a", nil)
	var d details
	if err := json.Unmarshal(res.Body.Bytes(), &d); err != nil {
		t.Fatal(err, res.Code)
	}
	return d
}

func TestPrivate(t *testing.T) {
	s, h := setup(t)
	for _, dir := range []string{"to_shell", "to_browser"} {
		writer, reader := "browser", "cli"
		if dir == "to_browser" {
			writer, reader = reader, writer
		}
		rec, err := s.Control(t.Context(), "a", "https://wick.test", map[string]any{"action": "create", "direction": dir})
		if err != nil {
			t.Fatal(err)
		}
		id := rec.ID
		key := inspect(t, h, writer, id).Key
		if key == "" || strings.Contains(rec.Link, key) {
			t.Fatal("missing or leaked capability")
		}
		if call(h, writer, "info", id, "", "", "b", nil).Code != 404 {
			t.Fatal("cross-account access")
		}
		payload := []byte("secret\x00data")
		send := func() int { return call(h, writer, "send", id, key, "", "a", payload).Code }
		if send() != 204 || send() != 403 {
			t.Fatal("write replay")
		}
		var row entity.Exchange
		if s.db.Take(&row, "id = ?", id).Error != nil || bytes.Contains(row.Payload, payload) || strings.Contains(row.Envelope, "test.txt") {
			t.Fatal("storage")
		}
		if call(h, reader, "take", id, key, "", "a", nil).Code != 403 {
			t.Fatal("wrong key")
		}
		read := inspect(t, h, reader, id).Key
		results := make(chan *httptest.ResponseRecorder, 2)
		for range 2 {
			go func() { results <- call(h, reader, "take", id, read, "", "a", nil) }()
		}
		wins := 0
		for range 2 {
			r := <-results
			if r.Code == 200 && bytes.Equal(r.Body.Bytes(), payload) {
				wins++
			}
		}
		if wins != 1 {
			t.Fatal("expected exactly one reader", wins)
		}
	}
}

func TestShare(t *testing.T) {
	s, h := setup(t)
	p, err := s.create(t.Context(), "a", "share", "7d", true)
	if err != nil {
		t.Fatal(err)
	}
	id := p.ID
	key := inspect(t, h, "browser", id).Key
	if call(h, "browser", "send", id, key, "set", "a", []byte("0123456789hello")).Code != 204 {
		t.Fatal("send")
	}
	_, share, _ := strings.Cut(inspect(t, h, "browser", id).Public, ".")
	take := func(password string) *httptest.ResponseRecorder {
		return call(h, "public", "take", id, "", share, "", []byte(password))
	}
	if take("wrong").Code != 403 || take("0123456789").Body.String() != "hello" || take("0123456789").Body.String() != "hello" {
		t.Fatal("password/repeat")
	}
	s.db.Model(&p).Update("expires", time.Now().UTC().Add(-time.Minute))
	if take("0123456789").Code != 404 {
		t.Fatal("expired")
	}
	if err := s.Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	var count int64
	if s.db.Model(&p).Count(&count).Error != nil || count != 0 {
		t.Fatal("cleanup")
	}
}

func TestLimits(t *testing.T) {
	s, h := setup(t)
	if _, err := s.create(t.Context(), "a", "share", "31d", false); err == nil {
		t.Fatal("too long")
	}
	if filename("..%2Fbad") != "transfer.bin" {
		t.Fatal("path")
	}
	if call(h, "cli", "info", "", "", "", "", nil).Code != 401 {
		t.Fatal("anonymous")
	}
	if call(h, "public", "create", "", "", "wrong", "", nil).Code != 403 {
		t.Fatal("public creation")
	}
}

func TestShareWithoutPassword(t *testing.T) {
	s, h := setup(t)
	p, err := s.create(t.Context(), "a", "share", "30d", true)
	if err != nil {
		t.Fatal(err)
	}
	key := inspect(t, h, "browser", p.ID).Key
	send := func(size int64) int {
		r := httptest.NewRequest("POST", "/exchange/browser", strings.NewReader("hello"))
		r.ContentLength = size
		r.Header.Set("User", "a")
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		r.Header.Set("X-Exchange-ID", p.ID)
		r.Header.Set("X-Exchange-Key", key)
		r.Header.Set("X-Exchange-Action", "send")
		r.Header.Set("X-Password-Bytes", "0")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	if send(5) != 204 {
		t.Fatal("send")
	}
	_, share, _ := strings.Cut(inspect(t, h, "browser", p.ID).Public, ".")
	if call(h, "public", "take", p.ID, "", "wrong", "", nil).Code != 404 {
		t.Fatal("bad key")
	}
	if call(h, "public", "take", p.ID, "", share, "", nil).Body.String() != "hello" {
		t.Fatal("read")
	}
	if call(h, "browser", "cancel", p.ID, "", "", "a", nil).Code != 204 {
		t.Fatal("cancel")
	}
	if call(h, "public", "take", p.ID, "", share, "", nil).Code != 404 {
		t.Fatal("revoked")
	}
}

func TestOversize(t *testing.T) {
	s, h := setup(t)
	p, err := s.create(t.Context(), "a", "to_shell", "1d", false)
	if err != nil {
		t.Fatal(err)
	}
	key := inspect(t, h, "browser", p.ID).Key
	r := httptest.NewRequest("POST", "/exchange/browser", nil)
	r.ContentLength = maxBytes + 1
	r.Header.Set("User", "a")
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	r.Header.Set("X-Exchange-ID", p.ID)
	r.Header.Set("X-Exchange-Key", key)
	r.Header.Set("X-Exchange-Action", "send")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 413 {
		t.Fatal(w.Code)
	}
}
