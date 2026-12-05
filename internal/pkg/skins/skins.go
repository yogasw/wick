// Package skins loads user-installable UI skins. A "css" skin is a folder
// with a manifest, a stylesheet and image/font assets that restyle wick on
// top of one of the built-in themes; the stylesheet is checked by CheckCSS
// and assets are limited to images and fonts. An "app" skin also ships its
// own screen in app/ (index.html plus scripts, styles and images): while it
// is active, wick's home is that screen. Global skins are installed by an
// admin only, so sharing a screen with everyone always goes through one.
//
// Layout on disk (under the plugins root, next to connectors/, tools/, …):
//
//	skins/global/<key>/          installed by an admin, visible to everyone
//	skins/users/<user id>/<key>/ installed by a user, visible to that user only
//
// A skin's theme id is globally unique so it can be stored in user metadata
// and in the device theme cookie like any built-in theme id:
//
//	skin:g:<key>             global skin
//	skin:u:<user id>:<key>   personal skin
package skins

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/yogasw/wick/internal/pkg/ui"
)

// Limits. Kept small on purpose: a skin is a stylesheet and a few images.
const (
	MaxCSSBytes    = 256 << 10
	MaxAssetBytes  = 2 << 20
	MaxTotalBytes  = 10 << 20
	MaxAssets      = 50
	MaxUserSkins   = 20
	ManifestFile   = "manifest.json"
	TokensFile     = "tokens.css"
	CustomFile     = "custom.css"
	AssetsDir      = "assets"
	AppDir         = "app"
	AppIndex       = "app/index.html"
	MaxAppFiles    = 200
	ContractV1     = "ui-v1"
	TypeCSS        = "css"
	TypeApp        = "app"
	ScopeGlobal    = "global"
	ScopeUser      = "user"
	idPrefix       = "skin:"
	idGlobalPrefix = "skin:g:"
	idUserPrefix   = "skin:u:"
)

// AssetTypes maps the allowed asset extensions to the Content-Type they are
// served with. SVG is deliberately absent: opened directly it can run script
// on wick's origin.
var AssetTypes = map[string]string{
	".png":   "image/png",
	".jpg":   "image/jpeg",
	".jpeg":  "image/jpeg",
	".webp":  "image/webp",
	".gif":   "image/gif",
	".avif":  "image/avif",
	".woff":  "font/woff",
	".woff2": "font/woff2",
}

// AppTypes maps the file extensions an app skin's screen (app/) may hold to
// the Content-Type they are served with.
var AppTypes = map[string]string{
	".html":  "text/html; charset=utf-8",
	".js":    "text/javascript; charset=utf-8",
	".mjs":   "text/javascript; charset=utf-8",
	".css":   "text/css; charset=utf-8",
	".json":  "application/json",
	".svg":   "image/svg+xml",
	".png":   "image/png",
	".jpg":   "image/jpeg",
	".jpeg":  "image/jpeg",
	".webp":  "image/webp",
	".gif":   "image/gif",
	".avif":  "image/avif",
	".ico":   "image/x-icon",
	".woff":  "font/woff",
	".woff2": "font/woff2",
}

var (
	appFileRe = regexp.MustCompile(`^app/[A-Za-z0-9_][A-Za-z0-9._-]*(/[A-Za-z0-9_][A-Za-z0-9._-]*){0,4}$`)
	keyRe     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)
	ownerRe   = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	assetRe   = regexp.MustCompile(`^assets/[a-z0-9][a-z0-9._-]*(/[a-z0-9][a-z0-9._-]*)?$`)
	errNoKey  = errors.New("skin not found")
)

// Manifest is manifest.json.
type Manifest struct {
	Key         string `json:"key"`
	Label       string `json:"label"`
	Type        string `json:"type"`
	Contract    string `json:"contract"`
	Base        string `json:"base"`
	Description string `json:"description,omitempty"`
	Version     string `json:"version,omitempty"`
	Author      string `json:"author,omitempty"`
	// App is no longer used: an app skin ships its screen in app/. Kept so
	// an old manifest gets a clear message instead of a JSON error.
	App string `json:"app,omitempty"`
}

// Skin is one installed skin as read from disk.
type Skin struct {
	Manifest
	Scope  string   `json:"scope"`
	Owner  string   `json:"owner,omitempty"`
	ID     string   `json:"id"`
	Valid  bool     `json:"valid"`
	Errors []string `json:"errors,omitempty"`
	// Warnings name allowed effects that can slow the UI (see LintCSS).
	Warnings []string `json:"warnings,omitempty"`
	Hash     string   `json:"hash,omitempty"`
	dir      string
	css      []byte
}

// ClassName is the class pair a skin adds to <html> next to its base theme.
func ClassName(key string) string { return "wick-skin wick-skin-" + key }

// GlobalID / UserID build theme ids.
func GlobalID(key string) string        { return idGlobalPrefix + key }
func UserID(owner, key string) string   { return idUserPrefix + owner + ":" + key }
func IsSkinID(id string) bool           { return strings.HasPrefix(id, idPrefix) }
func validKey(k string) bool            { return keyRe.MatchString(k) }
func validOwner(o string) bool          { return ownerRe.MatchString(o) }
func skinErr(f string, a ...any) string { return fmt.Sprintf(f, a...) }

// ValidKey reports whether k is a well-formed skin key.
func ValidKey(k string) bool { return validKey(k) }

// ParseID splits a skin theme id into scope, owner and key.
func ParseID(id string) (scope, owner, key string, ok bool) {
	switch {
	case strings.HasPrefix(id, idGlobalPrefix):
		key = strings.TrimPrefix(id, idGlobalPrefix)
		return ScopeGlobal, "", key, validKey(key)
	case strings.HasPrefix(id, idUserPrefix):
		rest := strings.TrimPrefix(id, idUserPrefix)
		i := strings.LastIndexByte(rest, ':')
		if i <= 0 {
			return "", "", "", false
		}
		owner, key = rest[:i], rest[i+1:]
		return ScopeUser, owner, key, validOwner(owner) && validKey(key)
	}
	return "", "", "", false
}

// Store reads and writes skins under Root.
type Store struct {
	Root    string
	Enabled func() bool

	mu    sync.Mutex
	cache map[string]cached
	now   func() time.Time
}

type cached struct {
	skin    *Skin
	stamp   string
	checked time.Time
}

// NewStore returns a store rooted at root (normally <plugins root>/skins).
func NewStore(root string, enabled func() bool) *Store {
	if enabled == nil {
		enabled = func() bool { return true }
	}
	return &Store{Root: root, Enabled: enabled, cache: map[string]cached{}, now: time.Now}
}

func (s *Store) dirFor(scope, owner, key string) (string, error) {
	if !validKey(key) {
		return "", fmt.Errorf("invalid skin key %q", key)
	}
	switch scope {
	case ScopeGlobal:
		return filepath.Join(s.Root, "global", key), nil
	case ScopeUser:
		if !validOwner(owner) {
			return "", fmt.Errorf("invalid owner %q", owner)
		}
		return filepath.Join(s.Root, "users", owner, key), nil
	}
	return "", fmt.Errorf("invalid scope %q", scope)
}

// Get loads one skin by theme id. Results are cached and re-read when any
// of the skin's files change (checked at most once a second).
func (s *Store) Get(id string) (*Skin, error) {
	scope, owner, key, ok := ParseID(id)
	if !ok {
		return nil, errNoKey
	}
	dir, err := s.dirFor(scope, owner, key)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	c, hit := s.cache[dir]
	s.mu.Unlock()
	if hit && s.now().Sub(c.checked) < time.Second {
		return c.skin, nil
	}
	stamp, err := dirStamp(dir)
	if err != nil {
		s.forget(dir)
		return nil, errNoKey
	}
	if hit && stamp == c.stamp {
		s.mu.Lock()
		c.checked = s.now()
		s.cache[dir] = c
		s.mu.Unlock()
		return c.skin, nil
	}
	sk := loadDir(dir, key)
	sk.Scope, sk.Owner, sk.ID = scope, owner, id
	s.mu.Lock()
	s.cache[dir] = cached{skin: sk, stamp: stamp, checked: s.now()}
	s.mu.Unlock()
	return sk, nil
}

func (s *Store) forget(dir string) {
	s.mu.Lock()
	delete(s.cache, dir)
	s.mu.Unlock()
}

// List returns the global skins plus the personal skins of viewer (empty
// viewer = guest = global only), sorted by label.
func (s *Store) List(viewer string) []*Skin {
	var out []*Skin
	for _, key := range subdirs(filepath.Join(s.Root, "global")) {
		if sk, err := s.Get(GlobalID(key)); err == nil {
			out = append(out, sk)
		}
	}
	if validOwner(viewer) {
		for _, key := range subdirs(filepath.Join(s.Root, "users", viewer)) {
			if sk, err := s.Get(UserID(viewer, key)); err == nil {
				out = append(out, sk)
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return strings.ToLower(out[i].Label) < strings.ToLower(out[j].Label) })
	return out
}

// CSS returns the stylesheet served for a valid skin: tokens.css followed by
// custom.css, already checked.
func (sk *Skin) CSS() []byte { return sk.css }

// AssetPath returns the on-disk path of an asset of sk, or "" when name is
// not an allowed asset reference.
func (sk *Skin) AssetPath(name string) string {
	name = path.Clean(name)
	if !assetRe.MatchString(name) || strings.Contains(name, "..") {
		return ""
	}
	if _, ok := AssetTypes[strings.ToLower(path.Ext(name))]; !ok {
		return ""
	}
	return filepath.Join(sk.dir, filepath.FromSlash(name))
}

// AppFilePath returns the on-disk path of a file of sk's screen (name is
// relative to app/, "" = index.html), or "" when sk has no screen or name
// is not an allowed file.
func (sk *Skin) AppFilePath(name string) string {
	if sk.Type != TypeApp {
		return ""
	}
	if name == "" {
		name = "index.html"
	}
	full := path.Clean(AppDir + "/" + name)
	if !appFileRe.MatchString(full) || strings.Contains(full, "..") {
		return ""
	}
	if _, ok := AppTypes[strings.ToLower(path.Ext(full))]; !ok {
		return ""
	}
	return filepath.Join(sk.dir, filepath.FromSlash(full))
}

// AppURL is the base URL sk's screen is served under (with a trailing
// slash), or "" for a css skin.
func (sk *Skin) AppURL() string {
	if sk.Type != TypeApp {
		return ""
	}
	if sk.Scope == ScopeGlobal {
		return "/skins/global/" + sk.Key + "/app/"
	}
	return "/skins/me/" + sk.Key + "/app/"
}

// StylesheetURL is where the skin stylesheet is served from; the hash makes
// the URL change whenever the content does.
func (sk *Skin) StylesheetURL() string {
	switch sk.Scope {
	case ScopeGlobal:
		return "/skins/global/" + sk.Key + "/skin.css?v=" + sk.Hash
	default:
		return "/skins/me/" + sk.Key + "/skin.css?v=" + sk.Hash
	}
}

// stylesheetIfAny is StylesheetURL, or "" for an app skin that ships no CSS.
func (sk *Skin) stylesheetIfAny() string {
	if len(sk.css) == 0 {
		return ""
	}
	return sk.StylesheetURL()
}

// Theme converts sk into the ui.Theme the pickers and the layout use. When
// skins are switched off, the base theme is returned so a user who picked a
// skin keeps a sensible look instead of falling back to the device setting.
func (s *Store) Theme(id string) (ui.Theme, bool) {
	sk, err := s.Get(id)
	if err != nil {
		return ui.Theme{}, false
	}
	base := ui.BuiltinThemeByID(sk.Base)
	if base.ID == "" {
		return ui.Theme{}, false
	}
	if !s.Enabled() || !sk.Valid {
		return base, true
	}
	return ui.Theme{
		ID:            sk.ID,
		Label:         sk.Label,
		ClassName:     base.ClassName + " " + ClassName(sk.Key),
		IsDark:        base.IsDark,
		StylesheetURL: sk.stylesheetIfAny(),
		Base:          base.ID,
		AppURL:        sk.AppURL(),
	}, true
}

// IsEnabled reports whether skins are switched on (ui.SkinProvider).
func (s *Store) IsEnabled() bool { return s.Enabled() }

// Themes lists the valid skins viewer may pick, as picker entries. Nothing
// when skins are switched off.
func (s *Store) Themes(viewer string) []ui.Theme {
	if !s.Enabled() {
		return nil
	}
	var out []ui.Theme
	for _, sk := range s.List(viewer) {
		if !sk.Valid {
			continue
		}
		if t, ok := s.Theme(sk.ID); ok && t.ID == sk.ID {
			out = append(out, t)
		}
	}
	return out
}

// loadDir reads and validates a skin folder. It never fails: problems are
// returned in Skin.Errors so they can be shown to the owner.
func loadDir(dir, wantKey string) *Skin {
	sk := &Skin{dir: dir}
	files, err := readTree(dir)
	if err != nil {
		sk.Errors = []string{err.Error()}
		sk.Key = wantKey
		sk.Label = wantKey
		return sk
	}
	m, css, errs := Validate(files, wantKey)
	sk.Manifest = m
	if sk.Key == "" {
		sk.Key = wantKey
	}
	if sk.Label == "" {
		sk.Label = sk.Key
	}
	sk.Errors = errs
	sk.Valid = len(errs) == 0
	if sk.Valid {
		sk.Warnings = LintCSS(string(css))
		sk.css = css
		sum := sha256.Sum256(css)
		sk.Hash = hex.EncodeToString(sum[:])[:12]
	}
	return sk
}

// Validate checks a skin given as a map of relative path → content. wantKey
// (optional) must match the manifest key. It returns the parsed manifest,
// the stylesheet that would be served and every problem found.
func Validate(files map[string][]byte, wantKey string) (Manifest, []byte, []string) {
	var m Manifest
	var errs []string
	raw, ok := files[ManifestFile]
	if !ok {
		return m, nil, []string{"manifest.json is missing"}
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return m, nil, []string{"manifest.json is not valid JSON: " + err.Error()}
	}
	if !validKey(m.Key) {
		errs = append(errs, "key must be 1-40 chars: lowercase letters, digits and dashes, starting with a letter or digit")
	}
	if wantKey != "" && m.Key != wantKey {
		errs = append(errs, skinErr("key %q does not match the folder name %q", m.Key, wantKey))
	}
	if l := strings.TrimSpace(m.Label); l == "" || len(l) > 60 {
		errs = append(errs, "label is required (max 60 chars)")
	}
	switch m.Type {
	case TypeCSS, "":
		m.Type = TypeCSS
		if m.App != "" {
			errs = append(errs, `"app" is only for type "app"`)
		}
	case TypeApp:
		if m.App != "" {
			errs = append(errs, `"app" is no longer used: put the screen in app/index.html`)
		}
		if _, ok := files[AppIndex]; !ok {
			errs = append(errs, `type "app" needs its screen: app/index.html`)
		}
	default:
		errs = append(errs, skinErr("unknown type %q (use \"css\" or \"app\")", m.Type))
	}
	if m.Contract != "" && m.Contract != ContractV1 {
		errs = append(errs, skinErr("unknown contract %q (use %q)", m.Contract, ContractV1))
	}
	if ui.BuiltinThemeByID(m.Base).ID == "" {
		errs = append(errs, skinErr("base %q is not a built-in theme id (e.g. github-dark, github-light, dracula)", m.Base))
	}

	var css []byte
	tokens, hasTokens := files[TokensFile]
	custom, hasCustom := files[CustomFile]
	if !hasTokens && !hasCustom && m.Type != TypeApp {
		errs = append(errs, "add tokens.css and/or custom.css")
	}
	for _, f := range []struct {
		name string
		body []byte
		ok   bool
	}{{TokensFile, tokens, hasTokens}, {CustomFile, custom, hasCustom}} {
		if !f.ok {
			continue
		}
		for _, e := range CheckCSS(string(f.body)) {
			errs = append(errs, f.name+": "+e)
		}
		css = append(css, f.body...)
		css = append(css, '\n')
	}

	var total, assets, appFiles int
	for name, body := range files {
		total += len(body)
		switch name {
		case ManifestFile, TokensFile, CustomFile, "README.md", "VERSION":
			continue
		}
		if strings.HasPrefix(name, AppDir+"/") {
			if m.Type != TypeApp {
				errs = append(errs, skinErr(`%s: app/ is only for type "app"`, name))
				continue
			}
			appFiles++
			if !appFileRe.MatchString(name) || strings.Contains(name, "..") {
				errs = append(errs, skinErr("%s: app file names must be letters, digits, dots, dashes or underscores, at most 5 folders deep", name))
				continue
			}
			if _, ok := AppTypes[strings.ToLower(path.Ext(name))]; !ok {
				errs = append(errs, skinErr("%s: app/ holds html, js, css, json, svg, images and fonts only", name))
			}
			continue
		}
		if !strings.HasPrefix(name, AssetsDir+"/") {
			errs = append(errs, skinErr("%s: only manifest.json, tokens.css, custom.css, README.md, VERSION, assets/ and (type app) app/ are allowed", name))
			continue
		}
		assets++
		if !assetRe.MatchString(name) || strings.Contains(name, "..") {
			errs = append(errs, skinErr("%s: asset names must be lowercase letters, digits, dots, dashes or underscores", name))
			continue
		}
		if _, ok := AssetTypes[strings.ToLower(path.Ext(name))]; !ok {
			errs = append(errs, skinErr("%s: only png, jpg, webp, gif, avif, woff and woff2 assets are allowed", name))
		}
		if len(body) > MaxAssetBytes {
			errs = append(errs, skinErr("%s: %d bytes, limit is %d", name, len(body), MaxAssetBytes))
		}
	}
	if appFiles > MaxAppFiles {
		errs = append(errs, skinErr("%d files in app/, limit is %d", appFiles, MaxAppFiles))
	}
	if assets > MaxAssets {
		errs = append(errs, skinErr("%d assets, limit is %d", assets, MaxAssets))
	}
	if total > MaxTotalBytes {
		errs = append(errs, skinErr("skin is %d bytes in total, limit is %d", total, MaxTotalBytes))
	}
	sort.Strings(errs)
	return m, css, errs
}

// Install validates files and writes them as scope/owner's skin, replacing
// an existing skin with the same key. It writes to a staging folder first and
// swaps it in, so a half-written skin is never served.
func (s *Store) Install(scope, owner string, files map[string][]byte) (*Skin, []string, error) {
	m, _, errs := Validate(files, "")
	if len(errs) > 0 {
		return nil, errs, nil
	}
	dir, err := s.dirFor(scope, owner, m.Key)
	if err != nil {
		return nil, nil, err
	}
	if scope == ScopeUser {
		if _, statErr := os.Stat(dir); statErr != nil {
			if n := len(subdirs(filepath.Dir(dir))); n >= MaxUserSkins {
				return nil, []string{skinErr("you already have %d skins, the limit is %d; remove one first", n, MaxUserSkins)}, nil
			}
		}
	}
	parent := filepath.Dir(dir)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return nil, nil, err
	}
	stage, err := os.MkdirTemp(parent, ".stage-"+m.Key+"-")
	if err != nil {
		return nil, nil, err
	}
	defer os.RemoveAll(stage)
	for name, body := range files {
		dst := filepath.Join(stage, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return nil, nil, err
		}
		if err := os.WriteFile(dst, body, 0o644); err != nil {
			return nil, nil, err
		}
	}
	old := dir + ".old"
	_ = os.RemoveAll(old)
	if _, err := os.Stat(dir); err == nil {
		if err := os.Rename(dir, old); err != nil {
			return nil, nil, err
		}
	}
	if err := os.Rename(stage, dir); err != nil {
		_ = os.Rename(old, dir)
		return nil, nil, err
	}
	_ = os.RemoveAll(old)
	s.forget(dir)
	id := GlobalID(m.Key)
	if scope == ScopeUser {
		id = UserID(owner, m.Key)
	}
	sk, err := s.Get(id)
	return sk, nil, err
}

// Remove deletes a skin. Users who had it picked fall back to its base theme
// on their next page load (the id no longer resolves → default theme).
func (s *Store) Remove(scope, owner, key string) error {
	dir, err := s.dirFor(scope, owner, key)
	if err != nil {
		return err
	}
	if _, err := os.Stat(dir); err != nil {
		return errNoKey
	}
	s.forget(dir)
	return os.RemoveAll(dir)
}

// ErrNotFound reports whether err means the skin does not exist.
func ErrNotFound(err error) bool { return errors.Is(err, errNoKey) }

// readTree reads a skin folder into a path → content map, refusing
// symlinks and anything too large before reading it.
func readTree(dir string) (map[string][]byte, error) {
	files := map[string][]byte{}
	var total int64
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("%s: symlinks are not allowed", d.Name())
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		total += info.Size()
		if total > MaxTotalBytes+MaxAssetBytes {
			return fmt.Errorf("skin folder is larger than %d bytes", MaxTotalBytes)
		}
		rel, _ := filepath.Rel(dir, p)
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		files[filepath.ToSlash(rel)] = b
		return nil
	})
	return files, err
}

// dirStamp summarises the mtimes and sizes of a skin's files so a change is
// noticed without re-reading everything.
func dirStamp(dir string) (string, error) {
	if _, err := os.Stat(filepath.Join(dir, ManifestFile)); err != nil {
		return "", err
	}
	var b strings.Builder
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		fmt.Fprintf(&b, "%s|%d|%d;", p, info.Size(), info.ModTime().UnixNano())
		return nil
	})
	return b.String(), err
}

func subdirs(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() && validKey(e.Name()) {
			out = append(out, e.Name())
		}
	}
	return out
}
