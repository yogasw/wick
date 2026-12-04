package login

import (
	"context"
	"testing"

	"github.com/yogasw/wick/internal/entity"
)

// TestCanAccessPersonalTool pins the personal plugin rule: a tool with an
// installer recorded is visible to that installer only — admins included in
// "everyone else" — until a filter tag shares it.
func TestCanAccessPersonalTool(t *testing.T) {
	db := newLoginSQLite(t)
	svc := NewService(db, "")
	const path = "/tools/office"
	if err := db.Create(&entity.ToolPermission{ToolPath: path, Visibility: entity.VisibilityPrivate, OwnerUserID: "owner1"}).Error; err != nil {
		t.Fatal(err)
	}
	owner := &entity.User{ID: "owner1", Email: "owner@example.com", Approved: true, Role: entity.RoleUser}
	other := &entity.User{ID: "u2", Email: "u2@example.com", Approved: true, Role: entity.RoleUser}
	admin := &entity.User{ID: "a1", Email: "admin@example.com", Approved: true, Role: entity.RoleAdmin}
	can := func(u *entity.User, tags []string) bool {
		return svc.CanAccessTool(WithUser(context.Background(), u, tags), u, path, entity.VisibilityPrivate)
	}

	if !can(owner, nil) {
		t.Fatal("installer cannot see their own tool")
	}
	if can(other, nil) || can(admin, nil) {
		t.Fatal("an untagged personal tool leaked to someone else")
	}
	tagID := tagResource(t, db, path, "team-x")
	if !can(other, []string{tagID}) {
		t.Fatal("tag holder cannot see a shared personal tool")
	}
	if can(admin, nil) {
		t.Fatal("admin without the tag sees a personal tool")
	}
	if !can(owner, nil) {
		t.Fatal("installer lost the tool after it was shared")
	}
	unapproved := &entity.User{ID: "owner1", Email: "owner@example.com", Role: entity.RoleUser}
	if can(unapproved, nil) {
		t.Fatal("unapproved login reached a personal tool")
	}
}

// TestCanAccessToolWithoutOwnerUnchanged keeps the old rule for tools with
// no installer: untagged private = every approved user.
func TestCanAccessToolWithoutOwnerUnchanged(t *testing.T) {
	db := newLoginSQLite(t)
	svc := NewService(db, "")
	u := &entity.User{ID: "u2", Email: "u2@example.com", Approved: true, Role: entity.RoleUser}
	if !svc.CanAccessTool(WithUser(context.Background(), u, nil), u, "/tools/plain", entity.VisibilityPrivate) {
		t.Fatal("untagged private tool without an owner should stay open to approved users")
	}
}
