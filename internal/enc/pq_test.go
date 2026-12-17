package enc

import (
	"testing"

	"github.com/yogasw/wick/internal/pqwrap"
	"github.com/yogasw/wick/internal/pqwrap/pqtest"
)

func TestPQFields(t *testing.T) {
	old := newTestService(t)
	old.pq = pqwrap.Protector{}
	current := newTestService(t)
	current.pq = pqtest.Provision(t, t.TempDir())
	for _, writer := range []*Service{old, current} {
		token, err := writer.EncryptValue("secret", "alice")
		if err != nil {
			t.Fatal(err)
		}
		if got, err := current.Unmask(token, "alice"); err != nil || got != "secret" {
			t.Fatal("unmask failed", err)
		}
		if _, err := current.DecryptValue(token, "bob"); err == nil {
			t.Fatal("cross-user decryption succeeded")
		}
		config, err := writer.EncryptMaster("config")
		if err != nil {
			t.Fatal(err)
		}
		if got, err := current.DecryptMaster(config); err != nil || got != "config" {
			t.Fatal("config read failed", err)
		}
		if writer == current {
			if _, err := old.DecryptMaster(config); err == nil {
				t.Fatal("read protected config without bundle")
			}
			if _, err := old.DecryptValue(token, "alice"); err == nil {
				t.Fatal("read protected field without bundle")
			}
		}
	}
}
