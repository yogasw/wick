// Package skinsweb serves installed skins (stylesheet + assets) and the JSON
// API that lists, validates, installs and removes them.
//
// Who may do what:
//   - everyone (guests too) reads global skins
//   - a signed-in user installs, removes and reads their OWN personal skins;
//     the owner is always the caller, never a request field
//   - an admin also installs and removes global skins
package skinsweb

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"os"
	"path"
	"strings"

	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/login"
	"github.com/yogasw/wick/internal/pkg/skins"
)

// maxBody caps an install request: the skin limit plus base64 overhead.
const maxBody = skins.MaxTotalBytes*4/3 + 1<<20

// Handler serves the skin routes.
type Handler struct {
	Store *skins.Store
}

// Mux is the subset of http.ServeMux used, so tests can pass their own.
type Mux interface {
	HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request))
}

// Register mounts the routes.
func (h *Handler) Register(r Mux) {
	r.HandleFunc("GET /skins/global/{key}/skin.css", h.serveCSS(skins.ScopeGlobal))
	r.HandleFunc("GET /skins/global/{key}/assets/{file...}", h.serveAsset(skins.ScopeGlobal))
	r.HandleFunc("GET /skins/me/{key}/skin.css", h.serveCSS(skins.ScopeUser))
	r.HandleFunc("GET /skins/me/{key}/assets/{file...}", h.serveAsset(skins.ScopeUser))

	r.HandleFunc("GET /api/skins", h.list)
	r.HandleFunc("GET /api/skins/{scope}/{key}", h.get)
	r.HandleFunc("POST /api/skins/validate", h.validate)
	r.HandleFunc("POST /api/skins", h.install)
	r.HandleFunc("DELETE /api/skins/{scope}/{key}", h.remove)
}

// skinFor resolves the skin a serving request refers to. Personal skins are
// only ever served to their owner.
func (h *Handler) skinFor(r *http.Request, scope string) (*skins.Skin, bool) {
	key := r.PathValue("key")
	id := skins.GlobalID(key)
	if scope == skins.ScopeUser {
		u := login.GetUser(r.Context())
		if u == nil {
			return nil, false
		}
		id = skins.UserID(u.ID, key)
	}
	sk, err := h.Store.Get(id)
	if err != nil || !sk.Valid {
		return nil, false
	}
	return sk, true
}

func (h *Handler) serveCSS(scope string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !h.Store.Enabled() {
			http.NotFound(w, r)
			return
		}
		sk, ok := h.skinFor(r, scope)
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", cacheFor(scope, r.URL.Query().Get("v") == sk.Hash))
		_, _ = w.Write(sk.CSS())
	}
}

func (h *Handler) serveAsset(scope string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !h.Store.Enabled() {
			http.NotFound(w, r)
			return
		}
		sk, ok := h.skinFor(r, scope)
		if !ok {
			http.NotFound(w, r)
			return
		}
		name := "assets/" + r.PathValue("file")
		p := sk.AssetPath(name)
		if p == "" {
			http.NotFound(w, r)
			return
		}
		info, err := os.Lstat(p)
		if err != nil || !info.Mode().IsRegular() {
			http.NotFound(w, r)
			return
		}
		body, err := os.ReadFile(p)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", skins.AssetTypes[strings.ToLower(path.Ext(name))])
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'none'")
		w.Header().Set("Cache-Control", cacheFor(scope, false))
		_, _ = w.Write(body)
	}
}

func cacheFor(scope string, versioned bool) string {
	vis := "public"
	if scope == skins.ScopeUser {
		vis = "private"
	}
	if versioned {
		return vis + ", max-age=31536000, immutable"
	}
	return vis + ", max-age=300"
}

type skinView struct {
	*skins.Skin
	Mine     bool `json:"mine"`
	CanEdit  bool `json:"can_edit"`
	Selected bool `json:"selected"`
}

func view(sk *skins.Skin, u *entity.User) skinView {
	v := skinView{Skin: sk}
	if u != nil {
		v.Mine = sk.Scope == skins.ScopeUser && sk.Owner == u.ID
		v.CanEdit = v.Mine || (sk.Scope == skins.ScopeGlobal && u.IsAdmin())
		v.Selected = u.Metadata.Theme == sk.ID
	}
	return v
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	u := login.GetUser(r.Context())
	if u == nil {
		writeErr(w, http.StatusUnauthorized, "authentication required")
		return
	}
	out := []skinView{}
	for _, sk := range h.Store.List(u.ID) {
		out = append(out, view(sk, u))
	}
	writeJSON(w, http.StatusOK, map[string]any{"enabled": h.Store.Enabled(), "skins": out})
}

func (h *Handler) get(w http.ResponseWriter, r *http.Request) {
	u := login.GetUser(r.Context())
	if u == nil {
		writeErr(w, http.StatusUnauthorized, "authentication required")
		return
	}
	id, ok := idFor(r.PathValue("scope"), r.PathValue("key"), u)
	if !ok {
		writeErr(w, http.StatusBadRequest, "scope must be global or user")
		return
	}
	sk, err := h.Store.Get(id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "skin not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"skin": view(sk, u), "css": string(sk.CSS())})
}

// installRequest carries the skin as path → content. Text files are sent
// as-is; binary assets are prefixed with "base64:".
type installRequest struct {
	Scope string            `json:"scope"`
	Files map[string]string `json:"files"`
}

func (h *Handler) decode(w http.ResponseWriter, r *http.Request) (installRequest, map[string][]byte, bool) {
	var req installRequest
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "application/json" {
		// Refusing form posts keeps a cross-site <form> from installing a skin.
		writeErr(w, http.StatusUnsupportedMediaType, "send application/json")
		return req, nil, false
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return req, nil, false
	}
	files, err := decodeFiles(req.Files)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return req, nil, false
	}
	return req, files, true
}

func decodeFiles(in map[string]string) (map[string][]byte, error) {
	if len(in) == 0 {
		return nil, errors.New("files is empty: send at least manifest.json and tokens.css")
	}
	out := make(map[string][]byte, len(in))
	for name, v := range in {
		clean := path.Clean(strings.TrimPrefix(name, "./"))
		if clean != name || strings.HasPrefix(name, "/") || strings.Contains(name, "..") {
			return nil, errors.New(name + ": use a plain relative path")
		}
		if b64, ok := strings.CutPrefix(v, "base64:"); ok {
			b, err := base64.StdEncoding.DecodeString(b64)
			if err != nil {
				return nil, errors.New(name + ": invalid base64")
			}
			out[name] = b
			continue
		}
		out[name] = []byte(v)
	}
	return out, nil
}

func (h *Handler) validate(w http.ResponseWriter, r *http.Request) {
	if login.GetUser(r.Context()) == nil {
		writeErr(w, http.StatusUnauthorized, "authentication required")
		return
	}
	_, files, ok := h.decode(w, r)
	if !ok {
		return
	}
	m, _, errs := skins.Validate(files, "")
	writeJSON(w, http.StatusOK, map[string]any{"valid": len(errs) == 0, "errors": nonNil(errs), "manifest": m})
}

func (h *Handler) install(w http.ResponseWriter, r *http.Request) {
	u := login.GetUser(r.Context())
	if u == nil {
		writeErr(w, http.StatusUnauthorized, "authentication required")
		return
	}
	req, files, ok := h.decode(w, r)
	if !ok {
		return
	}
	scope, owner, ok := scopeFor(req.Scope, u)
	if !ok {
		writeErr(w, http.StatusForbidden, "only an admin can install a global skin")
		return
	}
	sk, errs, err := h.Store.Install(scope, owner, files)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "install failed: "+err.Error())
		return
	}
	if len(errs) > 0 {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"valid": false, "errors": errs})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"valid": true, "skin": view(sk, u)})
}

func (h *Handler) remove(w http.ResponseWriter, r *http.Request) {
	u := login.GetUser(r.Context())
	if u == nil {
		writeErr(w, http.StatusUnauthorized, "authentication required")
		return
	}
	scope, owner, ok := scopeFor(r.PathValue("scope"), u)
	if !ok {
		writeErr(w, http.StatusForbidden, "only an admin can remove a global skin")
		return
	}
	if err := h.Store.Remove(scope, owner, r.PathValue("key")); err != nil {
		if skins.ErrNotFound(err) {
			writeErr(w, http.StatusNotFound, "skin not found")
			return
		}
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"removed": true})
}

// scopeFor maps the requested scope to where the caller may write. "user"
// (or empty) always means the caller's own skins.
func scopeFor(scope string, u *entity.User) (string, string, bool) {
	switch scope {
	case "", skins.ScopeUser:
		return skins.ScopeUser, u.ID, true
	case skins.ScopeGlobal:
		return skins.ScopeGlobal, "", u.IsAdmin()
	}
	return "", "", false
}

func idFor(scope, key string, u *entity.User) (string, bool) {
	switch scope {
	case skins.ScopeGlobal:
		return skins.GlobalID(key), true
	case skins.ScopeUser:
		return skins.UserID(u.ID, key), true
	}
	return "", false
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]any{"error": msg})
}
