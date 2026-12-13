package skins

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func goodFiles() map[string][]byte {
	return map[string][]byte{
		ManifestFile:        []byte(`{"key":"space","label":"Space","type":"css","contract":"ui-v1","base":"github-dark"}`),
		TokensFile:          []byte(".wick-skin-space { --color-navy-800: 11 15 42; }"),
		CustomFile:          []byte(".wick-skin-space body { background-image: url(assets/stars.webp); }"),
		"assets/stars.webp": []byte("RIFF0000WEBP"),
	}
}

func TestCheckCSS(t *testing.T) {
	ok := []string{
		".a { color: rgb(1 2 3); }",
		`.a { background: url("assets/bg.webp"); }`,
		".a { background: url( 'assets/img/bg-1.png' ); }",
		"/* @import is only mentioned in a comment */ .a{}",
		`.a::before { content: ""; position: fixed; inset: 0; background: url(assets/bg.png) center / cover no-repeat; }`,
	}
	for _, c := range ok {
		if errs := CheckCSS(c); len(errs) != 0 {
			t.Errorf("CheckCSS(%q) = %v, want none", c, errs)
		}
	}
	bad := []string{
		`@import "https://example.com/x.css";`,
		".a { background: url(https://example.com/x.png); }",
		".a { background: url(//example.com/x.png); }",
		".a { background: url(/public/img/x.png); }",
		".a { background: url(assets/../../secret); }",
		".a { background: url(data:image/png;base64,AAAA); }",
		".a { width: expression(alert(1)); }",
		".a { behavior: url(x.htc); }",
		".a { -moz-binding: url(x.xml); }",
		`.a { background: u\72l(https://example.com); }`,
		".a { background: ur/**/l(https://example.com/x.png); }",
		"</style><script>alert(1)</script>",
		".a { background: image-set('https://example.com/a.png' 1x); }",
		".a { content: 'javascript:alert(1)'; }",
	}
	for _, c := range bad {
		if errs := CheckCSS(c); len(errs) == 0 {
			t.Errorf("CheckCSS(%q) accepted, want refused", c)
		}
	}
}

func TestLintCSS(t *testing.T) {
	for _, c := range []string{
		".a { backdrop-filter: blur(3px); }",
		".a:has(> textarea) { color: red; }",
		".a { background: rgb(1 2 3) url(assets/bg.png) center / cover no-repeat fixed; }",
		".a { background-attachment: fixed; }",
	} {
		if len(LintCSS(c)) == 0 {
			t.Errorf("LintCSS(%q) = none, want a warning", c)
		}
		if errs := CheckCSS(c); len(errs) != 0 {
			t.Errorf("CheckCSS(%q) = %v, slow effects must only warn", c, errs)
		}
	}
	quiet := `.a::before { content: ""; position: fixed; inset: 0; background: url(assets/bg.png) center / cover no-repeat; }`
	if w := LintCSS(quiet); len(w) != 0 {
		t.Errorf("LintCSS(fixed layer) = %v, want none", w)
	}
}

func TestValidate(t *testing.T) {
	m, css, errs := Validate(goodFiles(), "space")
	if len(errs) != 0 {
		t.Fatalf("valid skin refused: %v", errs)
	}
	if m.Key != "space" || m.Type != TypeCSS || !strings.Contains(string(css), "--color-navy-800") {
		t.Fatalf("unexpected manifest/css: %+v %q", m, css)
	}

	cases := map[string]func(map[string][]byte){
		"no manifest": func(f map[string][]byte) { delete(f, ManifestFile) },
		"bad key": func(f map[string][]byte) {
			f[ManifestFile] = []byte(`{"key":"Bad Key","label":"x","base":"github-dark"}`)
		},
		"unknown base": func(f map[string][]byte) { f[ManifestFile] = []byte(`{"key":"space","label":"x","base":"nope"}`) },
		"app type": func(f map[string][]byte) {
			f[ManifestFile] = []byte(`{"key":"space","label":"x","type":"app","base":"github-dark"}`)
		},
		"app old tool link": func(f map[string][]byte) {
			f[ManifestFile] = []byte(`{"key":"space","label":"x","type":"app","app":"/tools/office","base":"github-dark"}`)
			f[AppIndex] = []byte("<html></html>")
		},
		"app on css skin": func(f map[string][]byte) {
			f[ManifestFile] = []byte(`{"key":"space","label":"x","app":"/tools/office","base":"github-dark"}`)
		},
		"app folder on css skin": func(f map[string][]byte) { f[AppIndex] = []byte("<html></html>") },
		"app bad file type": func(f map[string][]byte) {
			f[ManifestFile] = []byte(`{"key":"space","label":"x","type":"app","base":"github-dark"}`)
			f[AppIndex] = []byte("<html></html>")
			f["app/run.sh"] = []byte("echo")
		},
		"app traversal": func(f map[string][]byte) {
			f[ManifestFile] = []byte(`{"key":"space","label":"x","type":"app","base":"github-dark"}`)
			f[AppIndex] = []byte("<html></html>")
			f["app/../x.js"] = []byte("x")
		},
		"no stylesheet": func(f map[string][]byte) { delete(f, TokensFile); delete(f, CustomFile) },
		"svg asset":     func(f map[string][]byte) { f["assets/x.svg"] = []byte("<svg/>") },
		"script file":   func(f map[string][]byte) { f["app.js"] = []byte("alert(1)") },
		"big asset":     func(f map[string][]byte) { f["assets/big.png"] = make([]byte, MaxAssetBytes+1) },
		"key mismatch": func(f map[string][]byte) {
			f[ManifestFile] = []byte(`{"key":"other","label":"x","base":"github-dark"}`)
		},
		"external url":    func(f map[string][]byte) { f[CustomFile] = []byte(".a{background:url(https://example.com/a.png)}") },
		"traversal asset": func(f map[string][]byte) { f["assets/../x.png"] = []byte("x") },
	}
	for name, mut := range cases {
		f := goodFiles()
		mut(f)
		if _, _, errs := Validate(f, "space"); len(errs) == 0 {
			t.Errorf("%s: accepted, want refused", name)
		}
	}
}

func TestParseID(t *testing.T) {
	for _, c := range []struct {
		id, scope, owner, key string
		ok                    bool
	}{
		{"skin:g:space", ScopeGlobal, "", "space", true},
		{"skin:u:user-1:space", ScopeUser, "user-1", "space", true},
		{"skin:u:space", "", "", "", false},
		{"skin:g:../x", ScopeGlobal, "", "../x", false},
		{"skin:u:../../x:space", ScopeUser, "../../x", "space", false},
		{"github-dark", "", "", "", false},
	} {
		scope, owner, key, ok := ParseID(c.id)
		if ok != c.ok || (ok && (scope != c.scope || owner != c.owner || key != c.key)) {
			t.Errorf("ParseID(%q) = %q %q %q %v", c.id, scope, owner, key, ok)
		}
	}
}

func TestStoreInstallListRemove(t *testing.T) {
	root := t.TempDir()
	enabled := true
	s := NewStore(root, func() bool { return enabled })

	sk, errs, err := s.Install(ScopeUser, "user-1", goodFiles())
	if err != nil || len(errs) != 0 {
		t.Fatalf("install: %v %v", err, errs)
	}
	if sk.ID != "skin:u:user-1:space" || !sk.Valid || sk.Hash == "" {
		t.Fatalf("unexpected skin: %+v", sk)
	}

	// Personal skins are only listed for their owner.
	if got := s.List("user-1"); len(got) != 1 {
		t.Fatalf("owner list = %d, want 1", len(got))
	}
	if got := s.List("user-2"); len(got) != 0 {
		t.Fatalf("other user sees %d skins, want 0", len(got))
	}
	if got := s.List(""); len(got) != 0 {
		t.Fatalf("guest sees %d skins, want 0", len(got))
	}

	th, ok := s.Theme(sk.ID)
	if !ok || th.ID != sk.ID || !th.IsDark || !strings.Contains(th.ClassName, "wick-skin-space") || th.StylesheetURL == "" {
		t.Fatalf("theme = %+v %v", th, ok)
	}

	// Switched off: the skin resolves to its base theme and is not offered.
	enabled = false
	if th, ok := s.Theme(sk.ID); !ok || th.ID != "github-dark" || th.StylesheetURL != "" {
		t.Fatalf("disabled theme = %+v %v, want base github-dark", th, ok)
	}
	if got := s.Themes("user-1"); len(got) != 0 {
		t.Fatalf("disabled picker offers %d skins", len(got))
	}
	enabled = true

	// Reinstall replaces in place and picks up the change.
	f := goodFiles()
	f[TokensFile] = []byte(".wick-skin-space { --color-navy-800: 1 2 3; }")
	sk2, errs, err := s.Install(ScopeUser, "user-1", f)
	if err != nil || len(errs) != 0 {
		t.Fatalf("reinstall: %v %v", err, errs)
	}
	if sk2.Hash == sk.Hash {
		t.Fatal("reinstall kept the old stylesheet hash")
	}

	if err := s.Remove(ScopeUser, "user-1", "space"); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, err := s.Get(sk.ID); !ErrNotFound(err) {
		t.Fatalf("get after remove: %v", err)
	}
	if err := s.Remove(ScopeUser, "user-1", "space"); !ErrNotFound(err) {
		t.Fatalf("second remove: %v", err)
	}
}

func TestInstallRefusesInvalidAndLeavesNothing(t *testing.T) {
	root := t.TempDir()
	s := NewStore(root, nil)
	f := goodFiles()
	f[CustomFile] = []byte(`@import "https://example.com/x.css";`)
	_, errs, err := s.Install(ScopeGlobal, "", f)
	if err != nil || len(errs) == 0 {
		t.Fatalf("want validation errors, got %v %v", err, errs)
	}
	if _, err := os.Stat(filepath.Join(root, "global", "space")); !os.IsNotExist(err) {
		t.Fatalf("invalid skin left files behind: %v", err)
	}
}

func TestBrokenFolderIsListedInvalid(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "global", "broken")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ManifestFile), []byte(`{"key":"broken","label":"Broken","base":"github-dark"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, CustomFile), []byte(`@import "https://example.com/x.css";`), 0o644); err != nil {
		t.Fatal(err)
	}
	s := NewStore(root, nil)
	list := s.List("")
	if len(list) != 1 || list[0].Valid || len(list[0].Errors) == 0 {
		t.Fatalf("want one invalid skin with errors, got %+v", list)
	}
	if got := s.Themes(""); len(got) != 0 {
		t.Fatalf("broken skin offered in picker: %+v", got)
	}
	if th, ok := s.Theme("skin:g:broken"); !ok || th.ID != "github-dark" {
		t.Fatalf("broken skin should resolve to its base theme, got %+v %v", th, ok)
	}
}

func TestSymlinkRefused(t *testing.T) {
	root := t.TempDir()
	s := NewStore(root, nil)
	if _, _, err := s.Install(ScopeGlobal, "", goodFiles()); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "global", "space")
	if err := os.Symlink("/etc/hostname", filepath.Join(dir, "assets", "leak.png")); err != nil {
		t.Skip("symlinks unsupported:", err)
	}
	s2 := NewStore(root, nil)
	sk, err := s2.Get("skin:g:space")
	if err != nil {
		t.Fatal(err)
	}
	if sk.Valid {
		t.Fatal("skin with a symlink was accepted")
	}
}

func TestUserSkinLimit(t *testing.T) {
	s := NewStore(t.TempDir(), nil)
	for i := 0; i < MaxUserSkins; i++ {
		f := goodFiles()
		key := "s" + strings.Repeat("x", i+1)
		f[ManifestFile] = []byte(`{"key":"` + key + `","label":"S","base":"github-dark"}`)
		if _, errs, err := s.Install(ScopeUser, "user-1", f); err != nil || len(errs) != 0 {
			t.Fatalf("install %d: %v %v", i, err, errs)
		}
	}
	if _, errs, _ := s.Install(ScopeUser, "user-1", goodFiles()); len(errs) == 0 {
		t.Fatal("limit not enforced")
	}
}

func TestAssetPath(t *testing.T) {
	sk := &Skin{dir: "/x"}
	if p := sk.AssetPath("assets/stars.webp"); p != filepath.Join("/x", "assets", "stars.webp") {
		t.Fatalf("got %q", p)
	}
	for _, bad := range []string{"assets/../manifest.json", "manifest.json", "assets/x.svg", "assets/x.js", "../assets/x.png"} {
		if p := sk.AssetPath(bad); p != "" {
			t.Errorf("AssetPath(%q) = %q, want refused", bad, p)
		}
	}
}

// TestAppSkin: an app skin ships its screen in app/, needs no stylesheet,
// and its theme carries the screen's URL so home can serve it.
func TestAppSkin(t *testing.T) {
	files := map[string][]byte{
		ManifestFile:       []byte(`{"key":"office","label":"Office","type":"app","base":"github-dark"}`),
		AppIndex:           []byte(`<html><head></head><body><script src="app.js"></script></body></html>`),
		"app/app.js":       []byte(`console.log(1)`),
		"app/img/desk.png": []byte("png"),
	}
	m, css, errs := Validate(files, "office")
	if len(errs) != 0 || m.Type != TypeApp || len(css) != 0 {
		t.Fatalf("app skin rejected: %+v errs=%v", m, errs)
	}
	s := NewStore(t.TempDir(), func() bool { return true })
	sk, errs, err := s.Install(ScopeUser, "u1", files)
	if err != nil || len(errs) != 0 {
		t.Fatalf("install: %v %v", err, errs)
	}
	th, ok := s.Theme(sk.ID)
	if !ok || th.AppURL != "/skins/me/office/app/" || th.StylesheetURL != "" || th.Base != "github-dark" {
		t.Fatalf("theme: %+v", th)
	}
	for _, good := range []string{"", "index.html", "app.js", "img/desk.png"} {
		if sk.AppFilePath(good) == "" {
			t.Errorf("AppFilePath(%q) refused", good)
		}
	}
	for _, bad := range []string{"../manifest.json", "../tokens.css", "x.sh", "/etc/passwd", "a/../../x.js"} {
		if p := sk.AppFilePath(bad); p != "" {
			t.Errorf("AppFilePath(%q) = %q, want refused", bad, p)
		}
	}
}
