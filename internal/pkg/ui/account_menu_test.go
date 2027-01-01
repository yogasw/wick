package ui

import (
	"context"
	"strings"
	"testing"

	"github.com/yogasw/wick/internal/entity"
)

// UserMenu hands every templ page the one shared (Svelte) account menu when
// the island is available, keeping the templ menu only as its fallback.
func TestUserMenuUsesSharedMenu(t *testing.T) {
	prevAvail, prevNav, prevAsset := agentsAvailFn, navParamsFn, accountMenuAsset
	t.Cleanup(func() { agentsAvailFn, navParamsFn, accountMenuAsset = prevAvail, prevNav, prevAsset })

	u := &entity.User{ID: "u1", Name: "Dev", Email: "dev@example.com", Role: entity.RoleAdmin, Approved: true}
	render := func() string {
		var b strings.Builder
		ctx := WithDeviceAlert(context.Background(), func() int { return 3 })
		if err := UserMenu(u, false).Render(ctx, &b); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}

	agentsAvailFn = func() bool { return true }
	navParamsFn = func(context.Context, *entity.User) NavParams { return NavParams{CanSeeAgents: true} }
	accountMenuAsset = func() string { return "/tools/agents/workflow/shell/assets/index-abc.js" }
	html := render()
	for _, want := range []string{
		"data-shared-account-menu", `data-account-placement="down"`, "data-account-compact", "data-show-agents",
		`data-device-alerts="3"`, `data-viewer-email="dev@example.com"`, `src="/tools/agents/workflow/shell/assets/index-abc.js"`,
		`href="/profile"`, // the templ fallback stays inside the container
	} {
		if !strings.Contains(html, want) {
			t.Errorf("shared menu missing %q", want)
		}
	}

	// No access to the agents app (which serves the island): templ menu only.
	navParamsFn = func(context.Context, *entity.User) NavParams { return NavParams{} }
	if html = render(); strings.Contains(html, "data-shared-account-menu") || !strings.Contains(html, `href="/profile"`) {
		t.Error("user without agents access must keep the templ menu")
	}
	// No island registered: templ menu only.
	navParamsFn = func(context.Context, *entity.User) NavParams { return NavParams{CanSeeAgents: true} }
	accountMenuAsset = nil
	if html = render(); strings.Contains(html, "data-shared-account-menu") {
		t.Error("no island registered, yet the shared container was rendered")
	}
}
