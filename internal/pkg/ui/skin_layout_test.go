package ui

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

type fakeSkins struct{}

func (fakeSkins) Theme(id string) (Theme, bool) {
	if id == "skin:g:space" {
		return Theme{ID: id, Label: "Space", ClassName: "theme-github-dark wick-skin wick-skin-space", IsDark: true, StylesheetURL: "/skins/global/space/skin.css?v=abc"}, true
	}
	return Theme{}, false
}

func (fakeSkins) IsEnabled() bool { return true }

func (fakeSkins) Themes(viewer string) []Theme {
	t, _ := fakeSkins{}.Theme("skin:g:space")
	return []Theme{t}
}

func renderLayout(t *testing.T, themeID string) string {
	t.Helper()
	var b bytes.Buffer
	if err := Layout("x").Render(WithTheme(context.Background(), themeID), &b); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// A built-in theme must render byte-for-byte the same whether or not a skin
// provider is registered: installing the skins feature cannot change Classic.
func TestLayoutUnchangedWithoutSkin(t *testing.T) {
	SetSkinProvider(nil)
	before := renderLayout(t, "github-dark")
	SetSkinProvider(fakeSkins{})
	defer SetSkinProvider(nil)
	after := renderLayout(t, "github-dark")
	if before != after {
		t.Fatal("built-in theme render changed once a skin provider was registered")
	}
	if strings.Contains(after, "data-wick-skin") {
		t.Fatal("skin stylesheet linked for a built-in theme")
	}
	if got := ThemesFor(context.Background()); len(got) != len(Themes)+1 {
		t.Fatalf("ThemesFor = %d entries, want built-ins + 1 skin", len(got))
	}
}

func TestLayoutLinksSkin(t *testing.T) {
	SetSkinProvider(fakeSkins{})
	defer SetSkinProvider(nil)
	html := renderLayout(t, "skin:g:space")
	if !strings.Contains(html, `href="/skins/global/space/skin.css?v=abc"`) {
		t.Fatal("skin stylesheet not linked")
	}
	if !strings.Contains(html, "wick-skin-space") || !strings.Contains(html, " dark") {
		t.Fatal("skin classes or dark class missing on <html>")
	}
	if ThemeByID("skin:g:gone").ID != "" {
		t.Fatal("unknown skin resolved")
	}
	SetSkinProvider(nil)
	if ThemeByID("skin:g:space").ID != "" {
		t.Fatal("skin resolved with no provider")
	}
	if got := ThemesFor(context.Background()); len(got) != len(Themes) {
		t.Fatal("ThemesFor without provider must equal Themes")
	}
}
