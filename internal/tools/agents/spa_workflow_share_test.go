package agents

import (
	"errors"
	"net/http"
	"testing"

	"github.com/yogasw/wick/internal/agents/workflow/mcp"
	"github.com/yogasw/wick/internal/entity"
)

func TestShareWorkflowByEmailMakesItVisible(t *testing.T) {
	ctx, db, _ := withProjectGrantWorld(t)
	const wfID = "wf-share-1"
	list := []mcp.Summary{{ID: wfID, CreatedBy: "owner1"}}
	owns := func(uid string) func(string) bool {
		return func(id string) bool {
			ok, _ := globalTagsSvc.UserOwnsResource(ctx, uid, id)
			return ok
		}
	}
	if got := workflowsVisibleTo(append([]mcp.Summary(nil), list...), "member1", owns("member1")); len(got) != 0 {
		t.Fatal("not shared yet, member must not see it")
	}

	if err := shareWorkflowByEmail(ctx, db, wfID, "owner1", "  Member@Example.com "); err != nil {
		t.Fatalf("share: %v", err)
	}
	if got := workflowsVisibleTo(append([]mcp.Summary(nil), list...), "member1", owns("member1")); len(got) != 1 {
		t.Fatal("shared by email, member must see it in their list")
	}
	if got := workflowsVisibleTo(append([]mcp.Summary(nil), list...), "other1", owns("other1")); len(got) != 0 {
		t.Fatal("someone else must still not see it")
	}

	rows, err := workflowShareRows(wfID, "owner1")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].UserID != "owner1" || !rows[0].Owner || rows[1].UserID != "member1" || rows[1].Owner {
		t.Fatalf("rows = %+v, want owner first then member", rows)
	}

	if err := unshareWorkflow(ctx, db, wfID, "owner1", "member1"); err != nil {
		t.Fatal(err)
	}
	if got := workflowsVisibleTo(append([]mcp.Summary(nil), list...), "member1", owns("member1")); len(got) != 0 {
		t.Fatal("removed, member must not see it any more")
	}
	if ok, _ := globalTagsSvc.UserOwnsResource(ctx, "owner1", wfID); !ok {
		t.Fatal("the creator keeps the owner tag after a removal")
	}
}

func TestShareWorkflowRefusals(t *testing.T) {
	ctx, db, _ := withProjectGrantWorld(t)
	status := func(err error) int {
		var se *shareError
		if !errors.As(err, &se) {
			t.Fatalf("want a shareError, got %v", err)
		}
		return se.status
	}
	cases := []struct {
		email string
		want  int
	}{
		{"", http.StatusBadRequest},
		{"not-an-email", http.StatusBadRequest},
		{"nobody@example.com", http.StatusNotFound},
		{"pending@example.com", http.StatusConflict},
	}
	for _, tc := range cases {
		if got := status(shareWorkflowByEmail(ctx, db, "wf-x", "owner1", tc.email)); got != tc.want {
			t.Errorf("email %q: status %d, want %d", tc.email, got, tc.want)
		}
	}
	if got := status(unshareWorkflow(ctx, db, "wf-x", "owner1", "owner1")); got != http.StatusConflict {
		t.Errorf("removing the creator: status %d, want 409", got)
	}
	if err := unshareWorkflow(ctx, db, "wf-none", "owner1", "member1"); err != nil {
		t.Errorf("removing from a workflow with no tag is a no-op, got %v", err)
	}
}

func TestCanManageWorkflowShares(t *testing.T) {
	ctx, db, _ := withProjectGrantWorld(t)
	user := func(id string) *entity.User {
		var u entity.User
		if err := db.Where("id = ?", id).First(&u).Error; err != nil {
			t.Fatal(err)
		}
		return &u
	}
	if !canManageWorkflowShares(ctx, user("owner1"), "wf-m", "owner1") {
		t.Fatal("the creator manages shares")
	}
	if canManageWorkflowShares(ctx, user("member1"), "wf-m", "owner1") {
		t.Fatal("a stranger must not manage shares")
	}
	if err := shareWorkflowByEmail(ctx, db, "wf-m", "owner1", "member@example.com"); err != nil {
		t.Fatal(err)
	}
	if !canManageWorkflowShares(ctx, user("member1"), "wf-m", "owner1") {
		t.Fatal("someone it is shared with may share it on")
	}
	if canManageWorkflowShares(ctx, nil, "wf-m", "owner1") {
		t.Fatal("no account, no management")
	}
}
