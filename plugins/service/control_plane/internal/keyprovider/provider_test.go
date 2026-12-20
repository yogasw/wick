package keyprovider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yogasw/wick/internal/pqwrap"
)

func TestLocalCompatibility(t *testing.T) {
	corePath := filepath.Join(t.TempDir(), "core")
	exchangePath := filepath.Join(t.TempDir(), "vault")
	core, err := pqwrap.Ensure(corePath)
	if err != nil {
		t.Fatal(err)
	}
	exchange, err := pqwrap.Ensure(exchangePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := pqwrap.ShareExchange(corePath, exchangePath); err != nil {
		t.Fatal(err)
	}
	adapter := Local{
		Core: Files{Private: filepath.Join(corePath, "private.key"), Bundle: filepath.Join(corePath, "bundle")},
		Exchange: Files{
			Private:               filepath.Join(corePath, "private.key"),
			Bundle:                filepath.Join(exchangePath, "core.bundle"),
			SharedExchangeContext: true,
		},
	}
	for _, variant := range []struct {
		store    Store
		original pqwrap.Protector
	}{
		{Core, core},
		{Exchange, exchange},
	} {
		protected, err := adapter.Unlock(t.Context(), variant.store)
		if err != nil {
			t.Fatal(err)
		}
		data := variant.original.Seal("fixture", []byte("dummy"))
		got, err := protected.Open("fixture", data, false)
		if err != nil || string(got) != "dummy" {
			t.Fatalf("wrong protector for %s: %v", variant.store, err)
		}
	}
	adapter.Exchange.SharedExchangeContext = false
	if _, err := adapter.Unlock(t.Context(), Exchange); err == nil {
		t.Fatal("shared exchange bundle cannot open in Core context")
	}
}

func TestRemoteCannotUnlockBasedOnProbe(t *testing.T) {
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/capabilities" || r.Header.Get("Authorization") != "" {
			t.Errorf("unexpected probe request %s", r.URL.Path)
		}
		fmt.Fprint(w, `{"version":1,"approval_state":true,"remote_unlock":true,"hybrid_hpke":true}`)
	}))
	defer s.Close()
	r, err := NewRemote(s.URL)
	if err != nil {
		t.Fatal(err)
	}
	r.client.Transport = s.Client().Transport
	caps, err := r.Probe(t.Context())
	if err != nil || !caps.ApprovalState || caps.RemoteUnlock || caps.HybridHPKE {
		t.Fatalf("unexpected probe %+v: %v", caps, err)
	}
	if _, err := r.Unlock(t.Context(), Core); !errors.Is(err, ErrRemoteLocked) {
		t.Fatalf("expected fail-closed remote unlock: %v", err)
	}
}

func TestRemoteRejectsUntrustedOriginsAndDocuments(t *testing.T) {
	for _, raw := range []string{
		"http://example.com", "https://user@example.com", "https://example.com?flag",
		"https://example.com/other", "https://example.com/#hash",
	} {
		if _, err := NewRemote(raw); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
	for _, raw := range []string{
		`{"version":1}{}`, `{"version":42}`, strings.Repeat("x", 5000),
	} {
		s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, raw)
		}))
		r, _ := NewRemote(s.URL)
		r.client.Transport = s.Client().Transport
		if _, err := r.Probe(context.Background()); err == nil {
			t.Error("accepted malformed or oversized capability response")
		}
		s.Close()
	}
}
