package workflow

import (
	"context"
	"testing"

	"github.com/yogasw/wick/pkg/connector"
)

// fakeSharing records what the share ops pass on.
type fakeSharing struct {
	op, caller, id, arg string
}

func (f *fakeSharing) List(_ context.Context, caller, id string) (any, error) {
	f.op, f.caller, f.id = "list", caller, id
	return "ok", nil
}
func (f *fakeSharing) Add(_ context.Context, caller, id, email string) (any, error) {
	f.op, f.caller, f.id, f.arg = "add", caller, id, email
	return "ok", nil
}
func (f *fakeSharing) Remove(_ context.Context, caller, id, who string) (any, error) {
	f.op, f.caller, f.id, f.arg = "remove", caller, id, who
	return "ok", nil
}

func shareCtx(caller string, in map[string]string) *connector.Ctx {
	c := connector.NewCtx(context.Background(), "", nil, in, nil, nil, nil)
	if caller != "" {
		c.SetCallerUserID(caller)
	}
	return c
}

// TestShareOpsPassTheCaller: the share ops act for the person behind the
// turn, so the implementation can check that person may change who has it.
func TestShareOpsPassTheCaller(t *testing.T) {
	prev := workflowSharing
	t.Cleanup(func() { workflowSharing = prev })
	f := &fakeSharing{}
	SetWorkflowSharing(f)
	h := &handlers{}

	if _, err := h.share(shareCtx("u-1", map[string]string{"id": "wf-1", "email": "a@example.com"})); err != nil {
		t.Fatal(err)
	}
	if f.op != "add" || f.caller != "u-1" || f.id != "wf-1" || f.arg != "a@example.com" {
		t.Fatalf("share passed %+v", f)
	}
	if _, err := h.unshare(shareCtx("u-1", map[string]string{"id": "wf-1", "user": "u-2"})); err != nil {
		t.Fatal(err)
	}
	if f.op != "remove" || f.arg != "u-2" {
		t.Fatalf("unshare passed %+v", f)
	}
	if _, err := h.shares(shareCtx("u-1", map[string]string{"id": "wf-1"})); err != nil {
		t.Fatal(err)
	}
	if f.op != "list" || f.caller != "u-1" {
		t.Fatalf("shares passed %+v", f)
	}
}

func TestShareOpsUnwired(t *testing.T) {
	prev := workflowSharing
	t.Cleanup(func() { workflowSharing = prev })
	workflowSharing = nil
	if _, err := (&handlers{}).share(shareCtx("u-1", map[string]string{"id": "wf-1", "email": "a@example.com"})); err == nil {
		t.Fatal("unwired sharing must say so, not succeed")
	}
}
