package login

import (
	"testing"

	"github.com/yogasw/wick/internal/pqwrap"
	"github.com/yogasw/wick/internal/pqwrap/pqtest"
)

func TestPQSession(t *testing.T) {
	p := pqtest.Provision(t, t.TempDir())
	old, err := encryptSessionWith(pqwrap.Protector{}, "secret", "alice", nil, sessionTTL)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := decryptSessionWith(p, "secret", old); err == nil {
		t.Fatal("accepted legacy session")
	}
	cookie, err := encryptSessionWith(p, "secret", "alice", []string{"tag"}, sessionTTL)
	if err != nil {
		t.Fatal(err)
	}
	uid, tags, err := decryptSessionWith(p, "secret", cookie)
	if err != nil || uid != "alice" || len(tags) != 1 || tags[0] != "tag" {
		t.Fatal("session round trip failed", err)
	}
	if _, _, err := decryptSessionWith(p, "wrong", cookie); err == nil {
		t.Fatal("ignored session secret")
	}
}
