package ui

import (
	"context"
	"fmt"
	"strings"

	"github.com/a-h/templ"
)

// Theme represents a selectable UI theme. The ClassName is the CSS
// class applied to <html> that drives the color palette overrides in
// web/src/input.css. IsDark marks themes that should also receive the
// "dark" class so Tailwind's `dark:` variants activate.
type Theme struct {
	ID        string // stored in user metadata
	Label     string // shown in UI
	ClassName string // applied to <html>
	IsDark    bool
	// StylesheetURL is set for an installed skin: the extra stylesheet the
	// layout links after app.css. Empty for built-in themes.
	StylesheetURL string `json:",omitempty"`
	// Base is the built-in theme a skin builds on ("Classic" in the skin
	// picker switches back to it). Empty for built-in themes.
	Base string `json:",omitempty"`
	// AppURL is set for an app skin: the tool page that replaces wick's
	// home while the skin is active. Empty for every other theme.
	AppURL string `json:",omitempty"`
}

// Themes is the ordered list rendered in the theme picker. Add new
// themes by appending here and defining their tokens in input.css.
var Themes = []Theme{
	{ID: "light", Label: "Light", ClassName: "theme-light", IsDark: false},
	{ID: "dark", Label: "Dark", ClassName: "theme-dark", IsDark: true},
	{ID: "github-light", Label: "GitHub Light", ClassName: "theme-github-light", IsDark: false},
	{ID: "github-dark", Label: "GitHub Dark", ClassName: "theme-github-dark", IsDark: true},
	{ID: "material-light", Label: "Material Light", ClassName: "theme-material-light", IsDark: false},
	{ID: "material-dark", Label: "Material Dark", ClassName: "theme-material-dark", IsDark: true},
	{ID: "solarized-light", Label: "Solarized Light", ClassName: "theme-solarized-light", IsDark: false},
	{ID: "solarized-dark", Label: "Solarized Dark", ClassName: "theme-solarized-dark", IsDark: true},
	{ID: "dracula", Label: "Dracula", ClassName: "theme-dracula", IsDark: true},
	{ID: "nord", Label: "Nord", ClassName: "theme-nord", IsDark: true},
	{ID: "gruvbox-dark", Label: "Gruvbox Dark", ClassName: "theme-gruvbox-dark", IsDark: true},
	{ID: "monokai", Label: "Monokai", ClassName: "theme-monokai", IsDark: true},
}

// ThemeByID returns the theme for the given ID or the first matching
// default. Unknown IDs fall back to an empty Theme which callers should
// treat as "use system preference".
func ThemeByID(id string) Theme {
	if t := BuiltinThemeByID(id); t.ID != "" {
		return t
	}
	if p := skinProvider; p != nil && strings.HasPrefix(id, "skin:") {
		if t, ok := p.Theme(id); ok {
			return t
		}
	}
	return Theme{}
}

// BuiltinThemeByID looks id up in the built-in list only, ignoring skins.
func BuiltinThemeByID(id string) Theme {
	for _, t := range Themes {
		if t.ID == id {
			return t
		}
	}
	return Theme{}
}

// SkinProvider resolves installed skins (see internal/pkg/skins). It is
// registered once at startup; nil means skins are not wired in and only the
// built-in themes exist.
type SkinProvider interface {
	// Theme resolves a skin theme id ("skin:…"). A disabled or broken skin
	// resolves to its base theme.
	Theme(id string) (Theme, bool)
	// Themes lists the skins viewer may pick (empty viewer = guest).
	Themes(viewer string) []Theme
	// IsEnabled reports whether skins are switched on.
	IsEnabled() bool
}

var skinProvider SkinProvider

// SetSkinProvider registers the skin source. Call once during startup.
func SetSkinProvider(p SkinProvider) { skinProvider = p }

type viewerCtxKey struct{}

// WithViewerID records the signed-in user's id so ThemesFor can include
// that user's personal skins.
func WithViewerID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, viewerCtxKey{}, id)
}

// SkinsEnabled reports whether the skin picker should be offered.
func SkinsEnabled() bool {
	p := skinProvider
	return p != nil && p.IsEnabled()
}

// ThemesFor is the picker list for the viewer in ctx: the built-in themes
// followed by the skins that viewer may use. With no skins installed (or
// skins switched off) it is exactly Themes.
func ThemesFor(ctx context.Context) []Theme {
	p := skinProvider
	if p == nil {
		return Themes
	}
	viewer, _ := ctx.Value(viewerCtxKey{}).(string)
	extra := p.Themes(viewer)
	if len(extra) == 0 {
		return Themes
	}
	out := make([]Theme, 0, len(Themes)+len(extra))
	out = append(out, Themes...)
	return append(out, extra...)
}

// Defaults applied when a user or guest has no stored preference, so
// first-time visitors land on GitHub Light with GitHub Dark as the
// paired dark variant instead of the device system preference.
const (
	DefaultTheme      = "github-light"
	DefaultLightTheme = "github-light"
	DefaultDarkTheme  = "github-dark"
)

// EffectiveTheme returns the active theme id, falling back to
// DefaultTheme when unset.
func EffectiveTheme(id string) string {
	if id == "" {
		return DefaultTheme
	}
	return id
}

// EffectiveLightTheme returns the stored light-mode theme id or
// DefaultLightTheme when unset.
func EffectiveLightTheme(id string) string {
	if id == "" {
		return DefaultLightTheme
	}
	return id
}

// EffectiveDarkTheme returns the stored dark-mode theme id or
// DefaultDarkTheme when unset.
func EffectiveDarkTheme(id string) string {
	if id == "" {
		return DefaultDarkTheme
	}
	return id
}

// ── App name (configurable display name) ─────────────────────

type appNameCtxKey struct{}

// WithAppName stores the configurable app name in ctx so templates
// can render it without an explicit parameter.
func WithAppName(ctx context.Context, name string) context.Context {
	return context.WithValue(ctx, appNameCtxKey{}, name)
}

// AppNameFromContext returns the app name set via WithAppName, or
// "Wick Mini Tools" as the fallback.
func AppNameFromContext(ctx context.Context) string {
	v, _ := ctx.Value(appNameCtxKey{}).(string)
	if v == "" {
		return "Wick Mini Tools"
	}
	return v
}

// ── App description (configurable tagline) ───────────────────

type appDescCtxKey struct{}

func WithAppDescription(ctx context.Context, desc string) context.Context {
	return context.WithValue(ctx, appDescCtxKey{}, desc)
}

func AppDescFromContext(ctx context.Context) string {
	v, _ := ctx.Value(appDescCtxKey{}).(string)
	return v
}

// ── Theme ────────────────────────────────────────────────────

type themeCtxKey struct{}

// WithTheme stores the resolved theme id in ctx. Empty string means
// "no preference" and the layout falls back to the system-preference
// script.
func WithTheme(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, themeCtxKey{}, id)
}

type uiScaleCtxKey struct{}

// WithUIScale stores the signed-in user's interface size (percent) in
// ctx. Unset (guests) leaves <html> to the stylesheet's default.
func WithUIScale(ctx context.Context, pct int) context.Context {
	return context.WithValue(ctx, uiScaleCtxKey{}, pct)
}

// UIScaleFromContext reads the size set via WithUIScale; 0 when unset.
func UIScaleFromContext(ctx context.Context) int {
	v, _ := ctx.Value(uiScaleCtxKey{}).(int)
	return v
}

type skinButtonCtxKey struct{}

// WithSkinButton stores where the signed-in user put the floating skin
// button (viewport fractions).
func WithSkinButton(ctx context.Context, x, y float64) context.Context {
	return context.WithValue(ctx, skinButtonCtxKey{}, [2]float64{x, y})
}

// SkinButtonFromContext reads the saved button spot; ok false = default.
func SkinButtonFromContext(ctx context.Context) (x, y float64, ok bool) {
	v, ok := ctx.Value(skinButtonCtxKey{}).([2]float64)
	return v[0], v[1], ok
}

// htmlScaleAttrs is the style attribute <html> carries for the user's
// interface size; nothing for a guest, who gets the CSS default.
func htmlScaleAttrs(ctx context.Context) templ.Attributes {
	if pct := UIScaleFromContext(ctx); pct > 0 {
		return templ.Attributes{"style": fmt.Sprintf("font-size: %d%%", pct)}
	}
	return templ.Attributes{}
}

// ThemeFromContext reads the theme id previously set via WithTheme.
func ThemeFromContext(ctx context.Context) string {
	v, _ := ctx.Value(themeCtxKey{}).(string)
	return v
}

// HTMLThemeClass returns the class string that belongs on the root
// <html> element for the theme resolved from ctx, matching exactly what
// the server-rendered Layout applies via htmlThemeClasses. A standalone
// SPA shell (served outside Layout) injects this so it reflects the same
// theme as the rest of the app. An empty result means "no stored
// preference": the caller should fall back to the device color-scheme
// before first paint (see SystemThemeScript).
func HTMLThemeClass(ctx context.Context) string {
	return htmlThemeClasses(ThemeByID(ThemeFromContext(ctx)))
}

// SystemThemeScript is the one-line inline script that applies the device
// prefers-color-scheme to <html> before first paint. It mirrors the
// no-preference branch of Layout so a standalone SPA shell behaves the
// same as a server-rendered page when no theme is stored. The returned
// string is the script body only (no <script> tags).
const SystemThemeScript = `(function(){var h=document.documentElement;if(window.matchMedia('(prefers-color-scheme:dark)').matches){h.classList.add('theme-dark','dark')}else{h.classList.add('theme-light')}})()`

// GuestTheme holds the three theme preferences stored in the plain guest cookie.
// Current is the active theme; Light and Dark remember the last picked
// theme of each mode so the toggle button can cycle back to them.
type GuestTheme struct {
	Current string
	Light   string
	Dark    string
}

type guestThemeCtxKey struct{}

// WithGuestTheme stores guest theme prefs in ctx (populated by Session middleware).
func WithGuestTheme(ctx context.Context, g GuestTheme) context.Context {
	return context.WithValue(ctx, guestThemeCtxKey{}, g)
}

// GuestThemeFromContext returns guest theme prefs set via WithGuestTheme.
func GuestThemeFromContext(ctx context.Context) GuestTheme {
	g, _ := ctx.Value(guestThemeCtxKey{}).(GuestTheme)
	return g
}
