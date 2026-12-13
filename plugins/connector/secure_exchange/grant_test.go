package main

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTemporarySendAndBrowserRedeem(t *testing.T) {
	for _, mode := range []string{"generated", "custom"} {
		t.Run(mode, func(t *testing.T) {
			s, h := setup(t)
			rec, err := s.Control(t.Context(), "a", "https://wick.test"+mount, map[string]any{
				"action": "create", "direction": "to_browser", "password_mode": mode,
			})
			if err != nil || rec.Transfer == nil {
				t.Fatalf("missing grant: %v", err)
			}
			grant := rec.Transfer
			_, share, found := strings.Cut(rec.Link, "#"+rec.ID+".")
			if !found || len(share) != 64 || strings.Contains(rec.Link, grant.Key) || grant.URL != "https://wick.test"+mount+"/public" {
				t.Fatal("invalid recipient link or API URL")
			}
			payload := "random text"
			password := grant.ReadPassword
			body := payload
			if mode == "custom" {
				if password != "" {
					t.Fatal("unexpected generated password")
				}
				password = "choose-a-long-password"
				body = password + payload
			} else if len(password) < 16 || strings.Contains(rec.Link, password) {
				t.Fatal("missing or exposed generated password")
			}
			send := func(key, encoded string, passwordBytes string) int {
				r := httptest.NewRequest("POST", "/exchange/public", strings.NewReader(encoded))
				r.Header.Set("X-Exchange-Action", "send")
				r.Header.Set("X-Exchange-ID", rec.ID)
				r.Header.Set("X-Exchange-Key", key)
				r.Header.Set("X-Password-Bytes", passwordBytes)
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				return w.Code
			}
			if send(random(), body, "22") != 404 {
				t.Fatal("accepted wrong send key")
			}
			if mode == "custom" && send(grant.Key, payload, "0") != 400 {
				t.Fatal("accepted missing custom password")
			}
			if send(grant.Key, body, "22") != 204 || send(grant.Key, body, "22") != 404 {
				t.Fatal("upload failed or write key replay allowed")
			}
			status, err := s.Control(t.Context(), "a", "https://wick.test"+mount, map[string]any{"action": "status", "id": rec.ID})
			if err != nil || !status.Ready || status.Transfer != nil || strings.Contains(status.Link, share) {
				t.Fatal("status did not protect credentials")
			}
			if call(h, "public", "take", rec.ID, "", share, "", []byte("wrong password")).Code != 403 {
				t.Fatal("wrong password redeemed exchange")
			}
			read := call(h, "public", "take", rec.ID, "", share, "", []byte(password))
			if read.Code != 200 || read.Body.String() != payload {
				t.Fatalf("redeem failed: HTTP %d", read.Code)
			}
			if call(h, "public", "take", rec.ID, "", share, "", []byte(password)).Code != 404 {
				t.Fatal("one-time read allowed a replay")
			}
		})
	}
}

func TestTemporaryReceiveAfterBrowserUpload(t *testing.T) {
	s, h := setup(t)
	rec, err := s.Control(t.Context(), "a", "https://wick.test"+mount, map[string]any{"action": "create", "direction": "to_shell"})
	if err != nil || rec.Transfer == nil || rec.Transfer.Action != "take" {
		t.Fatalf("missing receive grant: %v", err)
	}
	grant := rec.Transfer
	payload := []byte("recipient test")
	if call(h, "public", "send", rec.ID, grant.Key, "", "", payload).Code != 404 {
		t.Fatal("receive key can write")
	}
	if call(h, "public", "take", rec.ID, grant.Key, "", "", nil).Code != 404 {
		t.Fatal("read before upload")
	}
	writer := inspect(t, h, "browser", rec.ID)
	if call(h, "browser", "send", rec.ID, writer.Key, "", "a", payload).Code != 204 {
		t.Fatal("browser upload failed")
	}
	meta := call(h, "public", "info", rec.ID, grant.Key, "", "", nil)
	var f struct{ Name string }
	if meta.Code != 200 || json.Unmarshal(meta.Body.Bytes(), &f) != nil || f.Name != "test.txt" {
		t.Fatalf("missing filename: HTTP %d", meta.Code)
	}
	if call(h, "public", "info", rec.ID, writer.Key, "", "", nil).Code != 404 {
		t.Fatal("write key exposed read metadata")
	}
	if call(h, "public", "take", rec.ID, writer.Key, "", "", nil).Code != 404 {
		t.Fatal("write key can read")
	}
	got := call(h, "public", "take", rec.ID, grant.Key, "", "", nil)
	if got.Code != 200 || !bytes.Equal(got.Body.Bytes(), payload) {
		t.Fatalf("receive failed: HTTP %d", got.Code)
	}
	if call(h, "public", "take", rec.ID, grant.Key, "", "", nil).Code != 404 {
		t.Fatal("read replay allowed")
	}
}

func TestGrantReceiveForBrowserCreatedExchange(t *testing.T) {
	s, h := setup(t)
	rec, err := s.create(t.Context(), "a", "to_shell", "", false)
	if err != nil {
		t.Fatal(err)
	}
	issue := func(owner string) (Receipt, error) {
		return s.Control(t.Context(), owner, "https://wick.test"+mount,
			map[string]any{"action": "grant_receive", "id": rec.ID})
	}
	if _, err := issue("a"); err == nil {
		t.Fatal("granted access before upload")
	}
	payload := []byte("private file content")
	key := inspect(t, h, "browser", rec.ID).Key
	if call(h, "browser", "send", rec.ID, key, "", "a", payload).Code != 204 {
		t.Fatal("browser upload failed")
	}
	if _, err := issue("b"); err == nil {
		t.Fatal("other account got a key")
	}
	first, err := issue("a")
	if err != nil || first.Transfer == nil {
		t.Fatalf("first key missing: %v", err)
	}
	next, err := issue("a")
	if err != nil || next.Transfer == nil {
		t.Fatalf("second key missing: %v", err)
	}
	if call(h, "public", "take", rec.ID, first.Transfer.Key, "", "", nil).Code != 404 {
		t.Fatal("old key was not revoked")
	}
	w := call(h, "public", "take", rec.ID, next.Transfer.Key, "", "", nil)
	if w.Code != 200 || !bytes.Equal(w.Body.Bytes(), payload) {
		t.Fatal("failed to receive with rotated key")
	}
}

func TestBrowserCanIssueAPIGrant(t *testing.T) {
	s, h := setup(t)
	p, err := s.create(t.Context(), "a", "to_shell", "", false)
	if err != nil {
		t.Fatal(err)
	}
	writer := inspect(t, h, "browser", p.ID)
	if call(h, "browser", "send", p.ID, writer.Key, "", "a", []byte("direct API")).Code != 204 {
		t.Fatal("browser upload failed")
	}
	if call(h, "browser", "grant_receive", p.ID, "", "", "b", nil).Code != 404 {
		t.Fatal("nonowner obtained a browser grant")
	}
	res := call(h, "browser", "grant_receive", p.ID, "", "", "a", nil)
	var rec Receipt
	if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &rec) != nil || rec.Transfer == nil || rec.Transfer.URL != "/exchange/public" {
		t.Fatalf("invalid browser grant: HTTP %d", res.Code)
	}
	got := call(h, "public", "take", p.ID, rec.Transfer.Key, "", "", nil)
	if got.Code != 200 || got.Body.String() != "direct API" {
		t.Fatalf("API receive failed: HTTP %d", got.Code)
	}
}

func TestRecipientPageVersionsAssets(t *testing.T) {
	_, h := setup(t)
	res := httptest.NewRecorder()
	h.ServeHTTP(res, httptest.NewRequest("GET", "/exchange/open", nil))
	for _, asset := range []string{"app.js", "app.css"} {
		path := "/exchange/static/" + asset + "?v=" + assetVersion
		if !strings.Contains(res.Body.String(), path) {
			t.Fatalf("page omits versioned URL for %s", asset)
		}
		file := httptest.NewRecorder()
		h.ServeHTTP(file, httptest.NewRequest("GET", path, nil))
		if file.Code != 200 {
			t.Fatalf("versioned asset %s returned HTTP %d", asset, file.Code)
		}
	}
}

func TestBrowserCanGrantUploadWithoutPAT(t *testing.T) {
	s, h := setup(t)
	p, err := s.create(t.Context(), "a", "to_browser", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if call(h, "browser", "grant_send", p.ID, "", "", "b", nil).Code != 404 {
		t.Fatal("nonowner obtained upload grant")
	}
	w := call(h, "browser", "grant_send", p.ID, "", "", "a", nil)
	var rec Receipt
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &rec) != nil || rec.Transfer == nil || rec.Transfer.Action != "send" {
		t.Fatalf("invalid upload grant: HTTP %d", w.Code)
	}
	if call(h, "public", "send", p.ID, rec.Transfer.Key, "", "", []byte("from terminal")).Code != 204 {
		t.Fatal("API upload failed")
	}
	writer := inspect(t, h, "browser", p.ID)
	got := call(h, "browser", "take", p.ID, writer.Key, "", "a", nil)
	if got.Code != 200 || got.Body.String() != "from terminal" {
		t.Fatalf("browser read failed: HTTP %d", got.Code)
	}
}

func TestBrowserCannotCreateExchange(t *testing.T) {
	s, h := setup(t)
	r := httptest.NewRequest("POST", "/exchange/browser", nil)
	r.Header.Set("User", "a")
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	r.Header.Set("X-Exchange-Action", "create")
	r.Header.Set("X-Exchange-Direction", "share")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code < 400 {
		t.Fatalf("browser creation returned HTTP %d", w.Code)
	}
	var rows int64
	if err := s.db.Model(&Exchange{}).Count(&rows).Error; err != nil || rows != 0 {
		t.Fatalf("browser created a record: count %d, err %v", rows, err)
	}
	page := httptest.NewRecorder()
	h.ServeHTTP(page, httptest.NewRequest("GET", "/exchange/", nil))
	if page.Code != 200 || strings.Contains(page.Body.String(), "data-mode=") {
		t.Fatal("owner page still presents creation controls")
	}
}
