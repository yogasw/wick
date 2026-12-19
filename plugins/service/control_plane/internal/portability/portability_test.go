package portability

import (
	"crypto/sha256"
	"errors"
	"testing"
	"time"
)

func TestPlanImport(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	binding := testBinding()
	c := Candidate{
		Binding: binding, Version: 2, GrantEpoch: 5,
		Digest: sha256.Sum256([]byte("synthetic-ciphertext")), Compatibility: Portable,
		ProviderScope: []string{"read"}, ExpiresAt: now.Add(time.Hour),
	}
	g := Grant{
		Binding: binding, Epoch: 5, ExpiresAt: now.Add(time.Hour),
		AllowedProviderScope: []string{"read"},
	}
	tests := []struct {
		name string
		edit func(*Candidate, *Grant, *Imported)
		want Decision
		err  error
	}{
		{"new", nil, RewrapAndInstall, nil},
		{"idempotent", func(c *Candidate, _ *Grant, i *Imported) {
			*i = Imported{Binding: binding, Version: c.Version, Digest: c.Digest}
		}, AlreadyInstalled, nil},
		{"same version different ciphertext", func(c *Candidate, _ *Grant, i *Imported) {
			*i = Imported{Binding: binding, Version: c.Version, Digest: sha256.Sum256([]byte("other"))}
		}, "", ErrConflict},
		{"different owner", func(c *Candidate, _ *Grant, _ *Imported) {
			c.Binding.Target.OwnerID = "another-user"
		}, "", ErrBinding},
		{"different account", func(c *Candidate, _ *Grant, _ *Imported) {
			c.Binding.Target.AccountID = "another-account"
		}, "", ErrBinding},
		{"different node", func(c *Candidate, _ *Grant, _ *Imported) {
			c.Binding.Target.NodeID = "another-node"
		}, "", ErrBinding},
		{"cross-provider account", func(c *Candidate, _ *Grant, _ *Imported) {
			c.Binding.ProviderAccount = "different-subject"
		}, "", ErrBinding},
		{"foreign state", func(_ *Candidate, _ *Grant, i *Imported) {
			i.Binding = binding
			i.Binding.LineageID = "other"
			i.Version = 1
		}, "", ErrBinding},
		{"device-bound", func(c *Candidate, _ *Grant, _ *Imported) {
			c.Compatibility = DeviceBound
		}, "", ErrReauth},
		{"unknown portability", func(c *Candidate, _ *Grant, _ *Imported) {
			c.Compatibility = ""
		}, "", ErrReauth},
		{"expired credential", func(c *Candidate, _ *Grant, _ *Imported) {
			c.ExpiresAt = now
		}, "", ErrReauth},
		{"expired grant", func(_ *Candidate, g *Grant, _ *Imported) {
			g.ExpiresAt = now
		}, "", ErrGrant},
		{"grant rotated", func(_ *Candidate, g *Grant, _ *Imported) {
			g.Epoch++
		}, "", ErrGrant},
		{"grant revoked", func(_ *Candidate, g *Grant, _ *Imported) {
			g.Revoked = true
		}, "", ErrGrant},
		{"credential tombstone retained without token", func(c *Candidate, _ *Grant, i *Imported) {
			*i = Imported{Binding: binding, RevokedThrough: c.Version}
		}, "", ErrStale},
		{"late version", func(c *Candidate, _ *Grant, i *Imported) {
			*i = Imported{Binding: binding, Version: c.Version + 1}
		}, "", ErrStale},
		{"scope escalation", func(c *Candidate, _ *Grant, _ *Imported) {
			c.ProviderScope = []string{"read", "write"}
		}, "", ErrScope},
		{"literal wildcard", func(_ *Candidate, g *Grant, _ *Imported) {
			g.AllowedProviderScope = []string{"*"}
		}, "", ErrScope},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			candidate, grant, installed := c, g, Imported{}
			if tt.edit != nil {
				tt.edit(&candidate, &grant, &installed)
			}
			got, err := PlanImport(now, candidate, grant, installed)
			if got != tt.want || !errors.Is(err, tt.err) {
				t.Fatalf("PlanImport = (%q, %v), want (%q, %v)", got, err, tt.want, tt.err)
			}
		})
	}
}

func TestRefreshFences(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	initial := RefreshState{LineageID: "mail", OwnerNode: "node-a"}
	if _, err := initial.BeginRefresh(now, "mail", "node-b", 3, time.Minute); !errors.Is(err, ErrRefreshBinding) {
		t.Fatalf("other node = %v", err)
	}
	first, err := initial.BeginRefresh(now, "mail", "node-a", 3, time.Minute)
	if err != nil || first.Current == nil || first.Fence != 1 {
		t.Fatalf("begin = (%+v, %v)", first, err)
	}
	if _, err := first.BeginRefresh(now.Add(time.Hour), "mail", "node-a", 3, time.Minute); !errors.Is(err, ErrRefreshPending) {
		t.Fatalf("unsafe takeover after deadline = %v", err)
	}
	if _, err := first.CompleteRefresh(now.Add(time.Minute), "mail", "node-a", first.Fence, 3, 4); !errors.Is(err, ErrRefreshRecovery) {
		t.Fatalf("late result = %v", err)
	}
	if _, err := first.CompleteRefresh(now, "mail", "node-a", first.Fence, 2, 4); !errors.Is(err, ErrRefreshFence) {
		t.Fatalf("mismatched version = %v", err)
	}
	done, err := first.CompleteRefresh(now, "mail", "node-a", first.Fence, 3, 4)
	if err != nil || done.Current != nil {
		t.Fatalf("complete = (%+v, %v)", done, err)
	}
	second, err := done.BeginRefresh(now, "mail", "node-a", 4, time.Minute)
	if err != nil || second.Fence != 2 {
		t.Fatalf("second = (%+v, %v)", second, err)
	}
	if _, err := second.CompleteRefresh(now, "mail", "node-a", first.Fence, 4, 5); !errors.Is(err, ErrRefreshFence) {
		t.Fatalf("stale writer = %v", err)
	}
	if _, err := second.Revoke().CompleteRefresh(now, "mail", "node-a", second.Fence, 4, 5); !errors.Is(err, ErrRefreshBinding) {
		t.Fatalf("revoked result = %v", err)
	}
}

func testBinding() Binding {
	return Binding{
		WorkspaceID: "workspace", LineageID: "mail", ConnectorKind: "example",
		ProviderAccount: "issuer/account",
		Source:          Endpoint{NodeID: "node-a", OwnerID: "alice-local", ConnectorID: "connector-a", AccountID: "account-a"},
		Target:          Endpoint{NodeID: "node-b", OwnerID: "alice-remote", ConnectorID: "connector-b", AccountID: "account-b"},
	}
}

func TestRecordRevocation(t *testing.T) {
	binding := testBinding()
	empty, remove, err := RecordRevocation(Imported{}, binding, 3)
	if err != nil || remove || empty.RevokedThrough != 3 || empty.Binding != binding {
		t.Fatalf("revoke before delivery = (%+v, %v, %v)", empty, remove, err)
	}
	active := Imported{Binding: binding, Version: 5, RevokedThrough: 3}
	older, remove, err := RecordRevocation(active, binding, 2)
	if err != nil || remove || older.RevokedThrough != 3 {
		t.Fatalf("out-of-order revoke = (%+v, %v, %v)", older, remove, err)
	}
	covered, remove, err := RecordRevocation(active, binding, 5)
	if err != nil || !remove || covered.RevokedThrough != 5 {
		t.Fatalf("current revoke = (%+v, %v, %v)", covered, remove, err)
	}
	wrong := binding
	wrong.Target.AccountID = "wrong"
	if _, _, err := RecordRevocation(active, wrong, 7); !errors.Is(err, ErrBinding) {
		t.Fatalf("wrong binding = %v", err)
	}
}
