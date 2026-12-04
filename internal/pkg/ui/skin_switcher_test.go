package ui

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestSkinSwitcherAppEntryAndPlacement(t *testing.T) {
	active := Theme{ID: "skin:g:office", Label: "Office", Base: "dark", AppURL: "/tools/office"}
	var b bytes.Buffer
	ctx := WithSkinButton(context.Background(), 0.25, 0.5)
	if err := SkinSwitcher(active).Render(ctx, &b); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	for _, want := range []string{`href="/tools/office"`, "Open Office", "left:25.00%;top:50.00%", "Open classic home"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q", want)
		}
	}
	b.Reset()
	if err := SkinSwitcher(active).Render(context.Background(), &b); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(b.String(), "data-placed") {
		t.Error("no saved spot should use the default corner")
	}
}

func TestSkinRedirect(t *testing.T) {
	if skinRedirect(Theme{AppURL: "/tools/x"}) != "/tools/x" || skinRedirect(Theme{}) != "/" {
		t.Fatal("redirect")
	}
}

func TestShowSkinSwitcherHiddenWhenEmbedded(t *testing.T) {
	app := Theme{AppURL: "/tools/office"}
	if !showSkinSwitcher(context.Background(), app) {
		t.Error("app skin should show the button")
	}
	if showSkinSwitcher(context.Background(), Theme{}) {
		t.Error("style skin should not show the button")
	}
	if showSkinSwitcher(WithEmbedded(context.Background(), true), app) {
		t.Error("embedded page should not show the button")
	}
}
