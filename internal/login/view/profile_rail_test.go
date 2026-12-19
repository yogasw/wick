package view

import (
	"bytes"
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/pkg/ui"
)

// The rail style choice reads back from the profile: unset is Icons, and only
// an explicit true checks Icons + vertical labels.
func TestProfileRailStyleRadio(t *testing.T) {
	checked := func(u *entity.User) string {
		var b bytes.Buffer
		if err := ProfilePage(u, ProfileOptions{Section: ui.ProfileTabAppearance, MinPasswordLen: 8}).Render(context.Background(), &b); err != nil {
			t.Fatal(err)
		}
		m := regexp.MustCompile(`<input[^>]*name="rail_labels"[^>]*>`).FindAllString(b.String(), -1)
		if len(m) != 2 {
			t.Fatalf("want 2 rail_labels radios, got %d", len(m))
		}
		for _, in := range m {
			if regexp.MustCompile(`\schecked[\s>/]`).MatchString(in) {
				return regexp.MustCompile(`value="([^"]+)"`).FindStringSubmatch(in)[1]
			}
		}
		return ""
	}
	if got := checked(&entity.User{}); got != entity.RailStyleIcons {
		t.Fatalf("unset: checked %q, want %q", got, entity.RailStyleIcons)
	}
	off, on := false, true
	u := &entity.User{}
	u.Metadata.Rail.Labels = &off
	if got := checked(u); got != entity.RailStyleIcons {
		t.Fatalf("labels off: checked %q, want %q", got, entity.RailStyleIcons)
	}
	u.Metadata.Rail.Labels = &on
	if got := checked(u); got != entity.RailStyleLabels {
		t.Fatalf("labels on: checked %q, want %q", got, entity.RailStyleLabels)
	}
}

func TestProfilePasskeyAvailability(t *testing.T) {
	u := &entity.User{ID: "user", Approved: true}
	for _, enabled := range []bool{false, true} {
		var b bytes.Buffer
		if err := ProfilePage(u, ProfileOptions{Section: ui.ProfileTabSecurity, MinPasswordLen: 8, Passkeys: enabled}).Render(context.Background(), &b); err != nil {
			t.Fatal(err)
		}
		body := b.String()
		if strings.Contains(body, "Add a passkey") != enabled || strings.Contains(body, "Disabled by admin") == enabled {
			t.Fatal("profile did not reflect administrator passkey policy")
		}
		if enabled && (strings.Contains(body, "Available") || !strings.Contains(body, "Not set up")) {
			t.Fatal("a user without passkeys must see Not set up, not Available")
		}
	}
	var b bytes.Buffer
	if err := ProfilePage(u, ProfileOptions{Section: ui.ProfileTabSecurity, MinPasswordLen: 8, Passkeys: true, PasskeyCount: 2}).Render(context.Background(), &b); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), "2 passkeys") || !strings.Contains(b.String(), "Manage passkeys") {
		t.Fatal("registered passkeys not reflected on the Security card")
	}
}

func TestProfileNavigationAndProgressiveForms(t *testing.T) {
	u := &entity.User{Email: "person@example.com", Name: "Person", PasswordHash: "hash", Approved: true}
	render := func(opts ProfileOptions) string {
		t.Helper()
		var b bytes.Buffer
		if err := ProfilePage(u, opts).Render(context.Background(), &b); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	base := render(ProfileOptions{Section: ui.ProfileTabAccount})
	for _, want := range []string{"Edit email", "person@example.com", "Access Tokens", "Connected Apps", "aria-current=\"page\""} {
		if !strings.Contains(base, want) {
			t.Errorf("profile missing %q", want)
		}
	}
	for _, form := range []string{"/profile/email", "/profile/password", "/profile/preferences", "/profile/credential-pause", "/public/js/channels.js"} {
		if strings.Contains(base, "action=\""+form+"\"") || strings.Contains(base, "src=\""+form+"\"") {
			t.Errorf("unexpected form or script on overview: %s", form)
		}
	}
	edit := render(ProfileOptions{Section: ui.ProfileTabAccount, EditEmail: true, EmailMode: "cloudflare"})
	if !strings.Contains(edit, "action=\"/profile/email\"") || !strings.Contains(edit, "Current Wick password") {
		t.Fatal("missing protected email editor")
	}
	managed := render(ProfileOptions{Section: ui.ProfileTabAccount, EditEmail: true, EmailMode: "managed"})
	if strings.Contains(managed, "action=\"/profile/email\"") {
		t.Fatal("unverified SSO email editor exposed")
	}
	security := render(ProfileOptions{Section: ui.ProfileTabSecurity})
	if !strings.Contains(security, "action=\"/profile/password\"") || !strings.Contains(security, "Change password") || strings.Contains(security, "action=\"/profile/preferences\"") {
		t.Fatal("security screen has wrong forms")
	}
	appearance := render(ProfileOptions{Section: ui.ProfileTabAppearance})
	if !strings.Contains(appearance, "action=\"/profile/preferences\"") || strings.Contains(appearance, "action=\"/profile/password\"") {
		t.Fatal("appearance screen has wrong forms")
	}
	notifications := render(ProfileOptions{Section: ui.ProfileTabNotifications})
	if !strings.Contains(notifications, "/public/js/channels.js") || strings.Contains(notifications, "action=\"/profile/password\"") {
		t.Fatal("notifications screen has wrong content")
	}
}
