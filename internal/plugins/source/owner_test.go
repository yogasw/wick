package source

import (
	"testing"

	"github.com/yogasw/wick/internal/entity"
)

func TestClaimTool(t *testing.T) {
	db := newDB(t)
	if err := db.Create(&entity.User{ID: "u1", Email: "dev@example.com", Name: "Dev"}).Error; err != nil {
		t.Fatal(err)
	}
	owner := func(key string) string {
		var p entity.ToolPermission
		db.First(&p, "tool_path = ?", "/tools/"+key)
		return p.OwnerUserID
	}

	if ok, err := ClaimTool(db, "office", "dev@example.com"); err != nil || !ok || owner("office") != "u1" {
		t.Fatalf("claim by email: ok=%v err=%v owner=%q", ok, err, owner("office"))
	}
	if ok, err := ClaimTool(db, "desk", "u1"); err != nil || !ok || owner("desk") != "u1" {
		t.Fatalf("claim by id: ok=%v err=%v", ok, err)
	}
	// An existing row (update, or a tool set up by an admin) is never taken.
	if err := db.Create(&entity.ToolPermission{ToolPath: "/tools/shared", Visibility: entity.VisibilityPrivate}).Error; err != nil {
		t.Fatal(err)
	}
	if ok, _ := ClaimTool(db, "shared", "dev@example.com"); ok || owner("shared") != "" {
		t.Fatal("claimed a tool that already had access settings")
	}
	// Unknown actor (auto-update, CLI without --owner) leaves it shared.
	if ok, _ := ClaimTool(db, "other", "auto-update"); ok || owner("other") != "" {
		t.Fatal("claimed for an actor that is not a user")
	}
}
