package team

import (
	"context"
	"strings"
	"testing"

	"github.com/yogasw/wick/internal/agents/config"
	"github.com/yogasw/wick/internal/entity"
)

func TestNormalizeAdminAccess(t *testing.T) {
	cases := map[string]string{
		"":          AdminAccessOff,
		"off":       AdminAccessOff,
		"admin":     AdminAccessAdmin,
		"full_host": AdminAccessFullHost,
		" admin ":   AdminAccessAdmin,
		"root":      AdminAccessOff,
		"FULL_HOST": AdminAccessOff,
	}
	for in, want := range cases {
		if got := NormalizeAdminAccess(in); got != want {
			t.Errorf("NormalizeAdminAccess(%q) = %q, want %q", in, got, want)
		}
	}
	for _, v := range []string{"off", "admin", "full_host"} {
		if !ValidAdminAccess(v) {
			t.Errorf("ValidAdminAccess(%q) = false", v)
		}
	}
	if ValidAdminAccess("root") || ValidAdminAccess("") {
		t.Error("ValidAdminAccess accepted an unknown level")
	}
}

func TestAdminAccessBlock(t *testing.T) {
	if got := AdminAccessBlock(AdminAccessOff, []string{"Alice"}); got != "" {
		t.Fatalf("off must add nothing, got %q", got)
	}
	if got := AdminAccessBlock(AdminAccessAdmin, nil); got != "" {
		t.Fatalf("no admins must add nothing, got %q", got)
	}
	adm := AdminAccessBlock(AdminAccessAdmin, []string{"Zed", "alice", " ", "Alice"})
	for _, want := range []string{"## Admin access (admin)", "**alice**, **Zed**", "sender line", "ask_user", "Never print secret values"} {
		if !strings.Contains(adm, want) {
			t.Errorf("admin block lacks %q:\n%s", want, adm)
		}
	}
	if strings.Contains(adm, "SSH") {
		t.Error("admin level must not grant SSH")
	}
	full := AdminAccessBlock(AdminAccessFullHost, []string{"Alice"})
	for _, want := range []string{"## Admin access (full host)", "SSH config and keys", "firewall"} {
		if !strings.Contains(full, want) {
			t.Errorf("full host block lacks %q", want)
		}
	}
}

func TestAdminAccessForNeedsAdminOwner(t *testing.T) {
	ctx := context.Background()
	db := testDB(t)
	if err := db.AutoMigrate(&entity.User{}); err != nil {
		t.Fatalf("migrate users: %v", err)
	}
	users := []entity.User{
		{ID: "u-admin", Email: "admin@example.com", Name: "Admin One", Role: entity.RoleAdmin, Approved: true},
		{ID: "u-plain", Email: "user@example.com", Name: "Plain User", Role: entity.RoleUser, Approved: true},
	}
	for i := range users {
		if err := db.Create(&users[i]).Error; err != nil {
			t.Fatalf("create user: %v", err)
		}
	}
	s := NewService(db, config.NewLayout(t.TempDir()))

	byAdmin := entity.AgentPersona{OwnerUserID: "u-admin", Handle: "ops", AdminAccess: AdminAccessFullHost}
	got := s.adminAccessFor(ctx, byAdmin)
	if !strings.Contains(got, "full host") || !strings.Contains(got, "**Admin One**") || strings.Contains(got, "Plain User") {
		t.Fatalf("admin-owned agent block wrong:\n%s", got)
	}
	if s.adminAccessFor(ctx, entity.AgentPersona{OwnerUserID: "u-admin", AdminAccess: AdminAccessOff}) != "" {
		t.Error("off must add nothing")
	}
	if s.adminAccessFor(ctx, entity.AgentPersona{OwnerUserID: "u-plain", AdminAccess: AdminAccessAdmin}) != "" {
		t.Error("an agent of a non-admin owner must get nothing")
	}
	disabled := byAdmin
	disabled.Disabled = true
	if s.adminAccessFor(ctx, disabled) != "" {
		t.Error("a disabled agent must get nothing")
	}
}
