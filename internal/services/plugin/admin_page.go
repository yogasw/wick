package plugin

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"path"
	"regexp"
	"strconv"
	"strings"

	wickplugin "github.com/yogasw/wick/pkg/plugin"
)

const adminViewLimit = 128 << 10

var adminFieldName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
var adminFormRoute = regexp.MustCompile(`^/[A-Za-z0-9_/-]+$`)

func nativeAdminRequest(s *Service, sub string, r *http.Request, admin bool) bool {
	return admin && s.Manifest.AdminPage != "" && s.Manifest.ValidateAdminPage() == nil &&
		(sub == s.Manifest.AdminPage || strings.HasPrefix(sub, s.Manifest.AdminPage+"/")) &&
		(r.Method == http.MethodGet || r.Method == http.MethodPost)
}

func validNativePage(s *Service, doc wickplugin.AdminPageView) bool {
	if len(doc.Sections) > 24 {
		return false
	}
	for _, sec := range doc.Sections {
		if sec.Title == "" || len(sec.Details) > 48 {
			return false
		}
		if p := sec.Progress; p != nil {
			if p.Label == "" || len(p.Label) > 120 || p.Total <= 0 || p.Total > 1<<53-1 || p.Value < 0 || p.Value > p.Total || (!p.Known && p.Value != 0) || len(p.Summary) > 256 || len(p.Rate) > 128 || len(p.ETA) > 128 || len(p.Updated) > 128 {
				return false
			}
		}
		if sec.Form == nil {
			continue
		}
		f := sec.Form
		p := f.Action
		if !adminFormRoute.MatchString(p) || p != path.Clean(p) || strings.ContainsAny(p, "%?#\\\r\n") || !strings.HasPrefix(p, s.Manifest.AdminPage+"/") || f.Submit == "" || len(f.Fields) > 32 {
			return false
		}
		route, ok := s.Manifest.MatchRoute(p)
		if !ok || route.Auth != wickplugin.AuthAdmin {
			return false
		}
		names := map[string]bool{}
		for _, field := range f.Fields {
			if !adminFieldName.MatchString(field.Name) || names[field.Name] || field.Label == "" || field.MinLength < 0 || field.MaxLength < 0 || field.MinLength > 4096 || field.MaxLength > 4096 || (field.MaxLength > 0 && field.MinLength > field.MaxLength) {
				return false
			}
			names[field.Name] = true
			if field.Normalize != "" && (field.Normalize != "workspace-slug" || field.Type != "text") {
				return false
			}
			switch field.Type {
			case "checkbox":
				if field.Value == "" {
					return false
				}
			case "text", "url", "password":
				if field.Value != "" {
					return false
				}
			default:
				return false
			}
		}
	}
	return true
}

// renderNativeAdminResponse consumes only bounded, structured data from an
// authenticated admin-page route. The host owns every HTML element, including
// form targets, escaping, theme, and navigation. No plugin HTML/JS is trusted.
func (h *Host) renderNativeAdminResponse(resp *http.Response, r *http.Request, s *Service, enabled bool) error {
	typ, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if typ != wickplugin.AdminPageContentType {
		return nil
	}
	if !enabled || h.RenderAdminPage == nil || resp.Header.Get("Content-Encoding") != "" {
		return errors.New("invalid native admin view response")
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, adminViewLimit+1))
	if err != nil || len(data) > adminViewLimit {
		return errors.New("native admin view too large")
	}
	var doc wickplugin.AdminPageView
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(&doc); err != nil || !validNativePage(s, doc) {
		return errors.New("invalid native admin view")
	}
	var trailing any
	if d.Decode(&trailing) != io.EOF {
		return errors.New("extra native admin view data")
	}
	out, err := h.RenderAdminPage(r, s, doc)
	if err != nil {
		return err
	}
	resp.Body = io.NopCloser(bytes.NewReader(out))
	resp.ContentLength = int64(len(out))
	resp.Header.Set("Content-Length", strconv.Itoa(len(out)))
	resp.Header.Set("Content-Type", "text/html; charset=utf-8")
	resp.Header.Del("Content-Encoding")
	resp.Header.Del("Content-Disposition")
	resp.Header.Del("ETag")
	resp.Header.Del("Last-Modified")
	resp.Header.Set("Cache-Control", "private, no-store")
	resp.Header.Set("Referrer-Policy", "same-origin")
	resp.Header.Set("X-Content-Type-Options", "nosniff")
	resp.Header.Set("X-Frame-Options", "DENY")
	resp.Header.Set("Content-Security-Policy", "default-src 'self'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; font-src 'self' data:; connect-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'; object-src 'none'")
	return nil
}
