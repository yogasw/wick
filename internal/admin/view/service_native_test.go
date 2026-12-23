package view

import (
	"bytes"
	"context"
	"github.com/yogasw/wick/internal/entity"
	wickplugin "github.com/yogasw/wick/pkg/plugin"
	"strings"
	"testing"
)

func TestNativeServicePageUsesAdminChromeAndEscapesData(t *testing.T) {
	user := &entity.User{ID: "u", Email: "admin@example.com", Name: "Admin", Role: entity.RoleAdmin, Approved: true}
	doc := wickplugin.AdminPageView{Description: "<script>bad()</script>", Sections: []wickplugin.AdminPageSection{{Title: "Device identity", Form: &wickplugin.AdminPageForm{Action: "/pairing/prepare", Submit: "Prepare device", Fields: []wickplugin.AdminPageField{{Name: "workspace", Label: "Workspace", Type: "text", Required: true}}}}}}
	var b bytes.Buffer
	if err := NativeServicePage(user, "control_plane", "Wick Control Plane", doc).Render(context.Background(), &b); err != nil {
		t.Fatal(err)
	}
	s := b.String()
	for _, want := range []string{"Dashboard", "People &amp; usage", "/admin/advanced", "/public/css/app.css", "Wick Control Plane", "&lt;script&gt;bad()&lt;/script&gt;", "/x/control_plane/pairing/prepare", "data-wick-native-admin-form", "event.preventDefault()", "page.replaceWith(next)", "data-wick-native-form-progress", "Checking request. Please wait for confirmation."} {
		if !strings.Contains(s, want) {
			t.Fatalf("missing %q", want)
		}
	}
	if strings.Contains(s, "<script>bad()</script>") {
		t.Fatal("plugin data injected script")
	}
}
