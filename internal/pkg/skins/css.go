package skins

import (
	"fmt"
	"regexp"
	"strings"
)

// CheckCSS reports why a skin stylesheet cannot be served, or nil when it
// is safe. A skin is data, not code: it may restyle the page but must not
// load anything from outside its own assets folder or run script. The
// check refuses instead of rewriting, so what the author wrote is exactly
// what users get.
//
// Refused:
//   - @import (pulls a stylesheet from anywhere)
//   - url(...) that is not a plain relative path under assets/
//   - legacy script hooks: expression(), behavior:, -moz-binding, javascript:
//   - backslash escapes, which could spell any of the above in disguise
//   - "</" so the text can never close a surrounding tag
//   - "://" anywhere, so no absolute URL survives in any spelling
func CheckCSS(src string) []string {
	var errs []string
	if len(src) > MaxCSSBytes {
		errs = append(errs, fmt.Sprintf("stylesheet is %d bytes, limit is %d", len(src), MaxCSSBytes))
	}
	if strings.ContainsRune(src, '\\') {
		errs = append(errs, "backslash escapes are not allowed")
	}
	if strings.ContainsRune(src, 0) {
		errs = append(errs, "NUL bytes are not allowed")
	}
	code := strings.ToLower(stripComments(src))
	for _, bad := range []struct{ needle, why string }{
		{"@import", "@import is not allowed; put everything in tokens.css or custom.css"},
		{"expression(", "expression() is not allowed"},
		{"javascript:", "javascript: URLs are not allowed"},
		{"vbscript:", "vbscript: URLs are not allowed"},
		{"behavior:", "behavior: is not allowed"},
		{"-moz-binding", "-moz-binding is not allowed"},
		{"</", `"</" is not allowed`},
		{"://", "absolute URLs are not allowed; images go in assets/"},
	} {
		if strings.Contains(code, bad.needle) {
			errs = append(errs, bad.why)
		}
	}
	for _, m := range urlRe.FindAllStringSubmatch(code, -1) {
		if err := checkAssetRef(m[1]); err != "" {
			errs = append(errs, err)
		}
	}
	// image-set() and src: in @font-face may take bare strings; only url()
	// is allowed to reference a file so the rule above covers every load.
	if strings.Contains(code, "image-set(") {
		errs = append(errs, "image-set() is not allowed; use url(assets/...)")
	}
	return errs
}

// fixedBgRe catches "fixed" as a background attachment, longhand or inside
// the background shorthand (position: fixed is fine and not matched).
var fixedBgRe = regexp.MustCompile(`background(-attachment)?\s*:[^;{}]*\bfixed\b`)

var urlRe = regexp.MustCompile(`url\(\s*([^)]*)\)`)

// checkAssetRef accepts only a relative path inside assets/, quoted or not.
func checkAssetRef(raw string) string {
	ref := strings.TrimSpace(raw)
	ref = strings.Trim(ref, `"'`)
	ref = strings.TrimSpace(ref)
	if !assetRefRe.MatchString(ref) || strings.Contains(ref, "..") {
		return fmt.Sprintf("url(%s) must point to a file under assets/ (e.g. url(assets/bg.webp))", raw)
	}
	return ""
}

var assetRefRe = regexp.MustCompile(`^assets/[a-z0-9][a-z0-9._/-]*$`)

// stripComments removes /* ... */ so a forbidden word inside a comment
// does not count, and a comment cannot split one (ur/**/l is not url).
func stripComments(s string) string {
	var b strings.Builder
	for {
		i := strings.Index(s, "/*")
		if i < 0 {
			b.WriteString(s)
			return b.String()
		}
		b.WriteString(s[:i])
		b.WriteByte(' ')
		j := strings.Index(s[i+2:], "*/")
		if j < 0 {
			return b.String()
		}
		s = s[i+2+j+2:]
	}
}

// LintCSS reports effects that are allowed but can make the whole UI slow.
// Skin selectors usually match hundreds of elements, so a costly effect is
// paid hundreds of times. These are warnings: the skin still installs and
// serves, the author is told what to change.
func LintCSS(src string) []string {
	code := strings.ToLower(stripComments(src))
	var warns []string
	if strings.Contains(code, "backdrop-filter") {
		warns = append(warns, "backdrop-filter over many elements makes hover and typing lag; prefer a translucent background")
	}
	if strings.Contains(code, ":has(") {
		warns = append(warns, ":has() is re-checked on every change and can make typing lag; target the element directly")
	}
	if fixedBgRe.MatchString(code) {
		warns = append(warns, "background-attachment: fixed repaints on every scroll; put the image on a fixed body::before layer instead")
	}
	return warns
}
