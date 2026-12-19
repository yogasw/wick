package syncplan

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// OwnerPreviewPath is a read-only contract for an explicitly mounted owner
// origin. This package does not mount it or authenticate a caller itself.
const OwnerPreviewPath = "/v1/sync/preview"

const (
	maxOwnerQueryBytes = 4096
	maxOwnerSelectors  = 24
	maxOwnerTableBytes = 128
	maxOwnerTables     = 512
	maxOwnerResponse   = 256 << 10
	ownerReadTimeout   = 5 * time.Second
)

type ownerPreviewQuery struct {
	Mode    Mode     `json:"mode"`
	Include []string `json:"include"`
	Exclude []string `json:"exclude"`
}

// OwnerPreviewHandler requires a trusted owner authorizer and a fixed
// server-provisioned SQLite path. Mount only behind the owner's authenticated
// same-origin ingress. No client path, cross-origin policy, credential value,
// connector ACL, row count, share permission, or write is supported.
func OwnerPreviewHandler(path string, authorizeOwner func(*http.Request) bool) (http.Handler, error) {
	if path == "" || authorizeOwner == nil {
		return nil, fmt.Errorf("preview requires a server-provisioned database and trusted owner authorizer")
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.URL.Path != OwnerPreviewPath {
			previewError(w, http.StatusNotFound, "not_found")
			return
		}
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			previewError(w, http.StatusMethodNotAllowed, "method_not_allowed")
			return
		}
		if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" {
			previewError(w, http.StatusForbidden, "owner_required")
			return
		}
		if !authorizeOwner(r) {
			previewError(w, http.StatusForbidden, "owner_required")
			return
		}
		query, err := parseOwnerQuery(r.URL.RawQuery)
		if err != nil || r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
			previewError(w, http.StatusBadRequest, "invalid_selection")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), ownerReadTimeout)
		defer cancel()
		p, err := Preview(ctx, path, Selection{Mode: query.Mode, Include: query.Include, Exclude: query.Exclude}, false)
		if err != nil {
			previewError(w, http.StatusUnprocessableEntity, "preview_unavailable")
			return
		}
		// Fail closed on an unsupported response shape without sending partial
		// results, labels with controls, local paths, or underlying SQLite errors.
		if len(p.Tables) > maxOwnerTables {
			previewError(w, http.StatusUnprocessableEntity, "preview_unavailable")
			return
		}
		for _, table := range p.Tables {
			if !safeTableName(table.Name) {
				previewError(w, http.StatusUnprocessableEntity, "preview_unavailable")
				return
			}
		}
		encoded, err := json.Marshal(struct {
			Selection ownerPreviewQuery `json:"selection"`
			Plan      Plan              `json:"plan"`
		}{Selection: query, Plan: p})
		if err != nil || len(encoded) > maxOwnerResponse {
			previewError(w, http.StatusUnprocessableEntity, "preview_unavailable")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(encoded)
	}), nil
}

func parseOwnerQuery(raw string) (ownerPreviewQuery, error) {
	bad := func() (ownerPreviewQuery, error) { return ownerPreviewQuery{}, fmt.Errorf("invalid preview selection") }
	if len(raw) > maxOwnerQueryBytes {
		return bad()
	}
	q, err := url.ParseQuery(raw)
	if err != nil || len(q["mode"]) != 1 {
		return bad()
	}
	for key := range q {
		if key != "mode" && key != "include" && key != "exclude" {
			return bad()
		}
	}
	mode := Mode(q["mode"][0])
	if mode != Exclude && mode != Connector && mode != All && mode != Custom {
		return bad()
	}
	if (len(q["include"]) > 0) != (mode == Custom) ||
		(len(q["exclude"]) > 0 && mode != Custom && mode != Exclude) ||
		len(q["include"])+len(q["exclude"]) > maxOwnerSelectors {
		return bad()
	}
	seen := make(map[string]bool)
	for _, key := range []string{"include", "exclude"} {
		for _, selector := range q[key] {
			name, prefixed := strings.CutPrefix(selector, "table:")
			if !prefixed || !safeTableName(name) || seen[name] {
				return bad()
			}
			seen[name] = true
		}
	}
	return ownerPreviewQuery{
		Mode: mode, Include: append([]string{}, q["include"]...), Exclude: append([]string{}, q["exclude"]...),
	}, nil
}

func safeTableName(name string) bool {
	if name == "" || len(name) > maxOwnerTableBytes || !utf8.ValidString(name) || strings.TrimSpace(name) == "" {
		return false
	}
	for _, c := range name {
		if unicode.IsControl(c) || unicode.Is(unicode.Cf, c) {
			return false
		}
	}
	return true
}

func previewError(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(struct {
		Error string `json:"error"`
	}{Error: code})
}
