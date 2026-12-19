package nodeclient

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/commandintent"
)

func TestOwnerProposalResolverPinsMailboxTargetAndPolicy(t *testing.T) {
	key := newKey(t)
	untrusted := newKey(t)
	id := "802df282-2662-44c7-a4ad-af93bc68f141"
	valid := fixtureDispatchCommand(t, key, time.Now(), id, "rev1", 1)
	cmd := valid
	owner := commandintent.Owner{Account: "approval-account", Subject: "owner"}
	calls := 0
	allow := true
	resolve, e := NewOwnerProposalResolver(&key.PublicKey, "lab", "node", func(_ context.Context, w, n, proposal string) (Command, error) {
		if w != "lab" || n != "node" || proposal != id {
			return Command{}, errCommand
		}
		return cmd, nil
	}, func(_ context.Context, o commandintent.Owner, a commandintent.Action) error {
		calls++
		if !allow || o != owner || a.ID != id || a.Revision != "rev1" {
			return errCommand
		}
		return nil
	})
	if e != nil {
		t.Fatal(e)
	}
	ctx := context.Background()
	cmd = fixtureDispatchCommand(t, untrusted, time.Now(), id, "rev1", 1)
	if _, e = resolve(ctx, owner, id); !errors.Is(e, errCommand) || calls != 0 {
		t.Fatal("bad mailbox signature reached policy", e)
	}
	cmd = valid
	allow = false
	if _, e = resolve(ctx, owner, id); !errors.Is(e, errCommand) || calls != 1 {
		t.Fatal("owner eligibility ignored", e)
	}
	allow = true
	action, e := resolve(ctx, owner, id)
	if e != nil || action != commandAction(valid) || calls != 2 {
		t.Fatal("valid signed proposal rejected", e)
	}
}
