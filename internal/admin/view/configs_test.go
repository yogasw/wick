package view

import (
	"context"
	"strings"
	"testing"

	"github.com/yogasw/wick/internal/entity"
	serviceplugin "github.com/yogasw/wick/internal/services/plugin"
)

func TestAdvancedPluginCard(t *testing.T) {
	admin := &entity.User{ID: "admin", Name: "Admin", Role: entity.RoleAdmin, Approved: true}
	var out strings.Builder
	page := []serviceplugin.AdminPageLink{{Name: "Plugin <script>", Description: "Admin settings", Href: "/x/example/settings"}}
	if err := ConfigsHubPage(admin, false, page).Render(context.Background(), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `href="/x/example/settings"`) || !strings.Contains(out.String(), "Plugin &lt;script&gt;") {
		t.Fatal("plugin card missing or unescaped")
	}
	out.Reset()
	if err := ConfigsHubPage(admin, false, nil).Render(context.Background(), &out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "/x/example/settings") {
		t.Fatal("absent plugin still visible")
	}
}
