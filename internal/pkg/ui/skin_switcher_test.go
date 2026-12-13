package ui

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestSkinSwitcherOnAppScreen(t *testing.T) {
	active := Theme{ID: "skin:g:office", Label: "Office", Base: "dark", AppURL: "/skins/global/office/app/"}
	var b bytes.Buffer
	ctx := WithSkinButton(context.Background(), 0.25, 0.5)
	if err := SkinSwitcher(active, true).Render(ctx, &b); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	for _, want := range []string{"Open Classic in new window", `target="_blank"`, "left:25.00%;top:50.00%", "data-on-app", "Skin · <b>Office</b>", `value="dark"`} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(out, "Back to Office") {
		t.Error("the skin's own screen needs no way back to itself")
	}
}

func TestSkinSwitcherOnClassicPage(t *testing.T) {
	active := Theme{ID: "skin:g:office", Label: "Office", Base: "dark", AppURL: "/skins/global/office/app/"}
	var b bytes.Buffer
	if err := SkinSwitcher(active, false).Render(context.Background(), &b); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	if !strings.Contains(out, "Back to Office") || strings.Contains(out, "new window") {
		t.Errorf("classic page with an app skin active should offer the way back: %s", out)
	}
	if strings.Contains(out, "data-placed") {
		t.Error("no saved spot should use the default corner")
	}
}

func TestSkinSwitcherClassicActive(t *testing.T) {
	var b bytes.Buffer
	if err := SkinSwitcher(Theme{ID: "github-dark", Label: "GitHub Dark"}, false).Render(context.Background(), &b); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	if !strings.Contains(out, "Skin · <b>Classic</b>") || !strings.Contains(out, `value="github-dark"`) {
		t.Errorf("classic should be the active entry: %s", out)
	}
}

func TestShowSkinSwitcher(t *testing.T) {
	skin := Theme{Base: "dark"}
	if !showSkinSwitcher(context.Background(), skin) {
		t.Error("an active skin should show the button")
	}
	if showSkinSwitcher(context.Background(), Theme{}) {
		t.Error("no skins installed: no button")
	}
	if showSkinSwitcher(WithEmbedded(context.Background(), true), skin) {
		t.Error("embedded page should not show the button")
	}
}
