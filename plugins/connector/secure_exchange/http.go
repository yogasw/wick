package main

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/crypto/bcrypt"
)

//go:embed static page.html
var assets embed.FS
var page = template.Must(template.ParseFS(assets, "page.html"))
var assetVersion = func() string {
	hash := sha256.New()
	for _, name := range []string{"static/app.css", "static/app.js"} {
		data, err := assets.ReadFile(name)
		if err != nil {
			panic(err)
		}
		_, _ = hash.Write(data)
	}
	return hex.EncodeToString(hash.Sum(nil))[:16]
}()

type principal func(*http.Request) string

// Register serves an isolated page, without analytics, third-party assets or
// the Wick shell. Public GETs never disclose metadata or redeem a link.
func (s *Service) Register(mux *http.ServeMux, gate func(http.Handler) http.Handler, session principal) {
	mux.Handle("GET /exchange/{$}", gate(http.HandlerFunc(render)))
	mux.HandleFunc("GET /exchange/open", render)
	for _, file := range []string{"app.css", "app.js"} {
		mux.HandleFunc("GET /exchange/static/"+file, func(w http.ResponseWriter, r *http.Request) {
			http.ServeFileFS(w, r, assets, "static/"+file)
		})
	}
	mux.Handle("POST /exchange/browser", gate(s.endpoint(session, true)))
	mux.Handle("POST /exchange/public", s.endpoint(nil, false))
}

func render(w http.ResponseWriter, r *http.Request) {
	private(w)
	w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src blob:; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	root := webBase(r)
	assetsBase := root
	if root == mount && r.URL.Path == base+"/open" {
		assetsBase += "/open"
	}
	_ = page.Execute(w, struct{ Base, Assets, Version string }{root, assetsBase, assetVersion})
}

func private(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
}

func filename(s string) string {
	name, err := url.PathUnescape(s)
	if err != nil || !utf8.ValidString(name) || len(name) > 200 || strings.Trim(name, ". ") == "" ||
		strings.ContainsAny(name, "/\\") || strings.IndexFunc(name, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) >= 0 {
		return "transfer.bin"
	}
	return name
}

type details struct {
	Receipt
	Writer bool                `json:"writer"`
	Key    string              `json:"key,omitempty"`
	Name   string              `json:"name,omitempty"`
	Size   int64               `json:"size"`
	Public string              `json:"public,omitempty"`
	Locked bool                `json:"locked"`
	Form   *structuredTemplate `json:"form,omitempty"`
}

func respond(w http.ResponseWriter, obj any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(obj)
}

func (s *Service) endpoint(auth principal, browser bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		private(w)
		op := r.Header.Get("X-Exchange-Action")
		if op == "" || (browser && r.Header.Get("Sec-Fetch-Site") != "same-origin") {
			w.WriteHeader(403)
			return
		}
		var owner, share string
		if auth == nil {
			if token := r.Header.Get("X-Exchange-Key"); token != "" {
				s.terminalGrant(w, r, op, token)
				return
			}
			share = r.Header.Get("X-Exchange-Share")
			if share == "" || (op != "info" && op != "take") {
				w.WriteHeader(403)
				return
			}
		} else {
			owner = auth(r)
			if owner == "" {
				w.WriteHeader(401)
				return
			}
		}
		id := r.Header.Get("X-Exchange-ID")
		if op == "grant_receive" || op == "grant_send" {
			if !browser {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			root := ""
			if webBase(r) == mount {
				root = mount
			}
			var rec Receipt
			var err error
			if op == "grant_send" {
				rec, err = s.grantUpload(r.Context(), owner, webBase(r), id)
			} else {
				rec, err = s.grantReceive(r.Context(), owner, root, id)
			}
			if err != nil {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			respond(w, rec)
			return
		}
		p, k, ok := s.find(r.Context(), id, owner, share)
		if !ok {
			w.WriteHeader(404)
			return
		}
		writer := browser == (p.Direction != "to_browser") && auth != nil
		switch op {
		case "info":
			d := details{Receipt: receiptAt(p, webBase(r)).withStructured(k.Structured), Writer: writer, Size: p.Size, Locked: k.Password != ""}
			if writer && !p.Ready {
				d.Key = k.Write
				d.Form = k.Structured
			}
			if p.Ready && auth != nil {
				d.Name = k.Name
				if !writer && p.Direction != "share" {
					d.Key = k.Read
				}
				if browser && p.Direction == "share" {
					d.Public = webBase(r) + "/open#" + id + "." + k.Share
				}
			}
			respond(w, d)
		case "cancel":
			if !browser || s.db.WithContext(r.Context()).Delete(&Exchange{}, "id = ? AND owner = ?", id, owner).Error != nil {
				w.WriteHeader(403)
				return
			}
			w.WriteHeader(204)
		case "send":
			if !writer || p.Ready || !matches(r.Header.Get("X-Exchange-Key"), k.Write) {
				w.WriteHeader(403)
				return
			}
			s.withSlot(w, func() { s.upload(w, r, p, k) })
		case "take":
			if writer || !p.Ready || (auth != nil && (p.Direction == "share" || !matches(r.Header.Get("X-Exchange-Key"), k.Read))) {
				w.WriteHeader(403)
				return
			}
			s.withSlot(w, func() { s.take(w, r, p, k) })
		default:
			w.WriteHeader(400)
		}
	}
}

// terminalGrant has no account session. Both the operation and the direction
// must match the capability held by the caller.
func (s *Service) terminalGrant(w http.ResponseWriter, r *http.Request, op, token string) {
	if len(token) != 64 || (op != "send" && op != "take" && op != "info") {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	p, k, ok := s.load(r.Context(), r.Header.Get("X-Exchange-ID"))
	if ok && op == "send" && p.Direction == "to_browser" && (k.TerminalWrite || k.Share != "") && !p.Ready && matches(token, k.Write) {
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		s.withSlot(w, func() { s.upload(w, r, p, k) })
		return
	}
	if ok && p.Direction == "to_shell" && p.Ready && matches(token, k.TerminalRead) {
		switch op {
		case "info":
			respond(w, struct {
				Name string `json:"name"`
			}{k.Name})
		case "take":
			s.withSlot(w, func() { s.take(w, r, p, k) })
		default:
			w.WriteHeader(http.StatusNotFound)
		}
		return
	}
	w.WriteHeader(http.StatusNotFound)
}

func (s *Service) withSlot(w http.ResponseWriter, f func()) {
	select {
	case s.slots <- struct{}{}:
		defer func() { <-s.slots }()
		f()
	default:
		w.WriteHeader(429)
	}
}

func (s *Service) upload(w http.ResponseWriter, r *http.Request, p Exchange, k keys) {
	if p.Direction == "share" || k.CustomPassword {
		// A length-delimited password prefix keeps the password out of URLs and headers.
		n, err := strconv.Atoi(r.Header.Get("X-Password-Bytes"))
		if err != nil || n < 0 || n > 72 || (n > 0 && n < 10) || (k.CustomPassword && n == 0) {
			w.WriteHeader(400)
			return
		}
		if n > 0 {
			secret := make([]byte, n)
			defer clear(secret)
			if _, err := io.ReadFull(r.Body, secret); err != nil {
				w.WriteHeader(400)
				return
			}
			hash, err := bcrypt.GenerateFromPassword(secret, 12)
			if err != nil {
				w.WriteHeader(500)
				return
			}
			k.Password = string(hash)
			k.CustomPassword = false
		}
	}
	if r.ContentLength > maxBytes && p.Direction != "share" {
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		return
	}
	limit := int64(maxBytes)
	if k.Structured != nil {
		limit = maxStructuredBytes
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	defer clear(data)
	if err != nil {
		w.WriteHeader(413)
		return
	}
	k.Name = filename(r.Header.Get("X-Exchange-Name"))
	if k.Structured != nil {
		encoded, name, err := structuredPayload(k.Structured, data)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		defer clear(encoded)
		data, k.Name = encoded, name
	}
	k.Write = ""
	a, err := k.cipher()
	if err != nil {
		w.WriteHeader(500)
		return
	}
	envelope, err := s.seal(k)
	if err != nil {
		w.WriteHeader(500)
		return
	}
	sealed := a.Seal(nil, nil, data, []byte(p.ID))
	if !s.store(r.Context(), p.ID, envelope, sealed, len(data)) {
		w.WriteHeader(409)
		return
	}
	w.WriteHeader(204)
}

// A conditional write prevents two concurrent senders from replacing a file.
func (s *Service) store(ctx context.Context, id, envelope string, sealed []byte, size int) bool {
	res := s.db.WithContext(ctx).Model(&Exchange{}).
		Where("id = ? AND ready = ? AND expires > ?", id, false, time.Now().UTC()).
		Updates(map[string]any{"ready": true, "size": size, "payload": sealed, "envelope": envelope})
	if res.Error != nil || res.RowsAffected != 1 {
		return false
	}
	if s.notifyReady != nil {
		s.notifyReady(id)
	}
	return true
}

func (s *Service) take(w http.ResponseWriter, r *http.Request, p Exchange, k keys) {
	if k.Password != "" {
		if !s.allowAttempt(p.ID) {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		secret, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 72))
		defer clear(secret)
		if err != nil || bcrypt.CompareHashAndPassword([]byte(k.Password), secret) != nil {
			w.WriteHeader(403)
			return
		}
	}
	db := s.db.WithContext(r.Context())
	var row Exchange
	if db.Select("payload").Where("id = ? AND expires > ?", p.ID, time.Now().UTC()).Take(&row).Error != nil {
		w.WriteHeader(404)
		return
	}
	a, err := k.cipher()
	if err != nil {
		w.WriteHeader(500)
		return
	}
	data, err := a.Open(nil, nil, row.Payload, []byte(p.ID))
	if err != nil {
		w.WriteHeader(500)
		return
	}
	defer clear(data)
	// Delete before writing any bytes. Concurrent readers must win this
	// conditional delete even when served by different Wick processes.
	if p.Once {
		result := db.Delete(&Exchange{}, "id = ? AND expires > ?", p.ID, time.Now().UTC())
		if result.Error != nil || result.RowsAffected != 1 {
			w.WriteHeader(410)
			return
		}
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", "attachment")
	w.Header().Set("X-Exchange-Name", url.PathEscape(k.Name))
	w.Header().Set("X-Connector-Exchange-Name", url.PathEscape(k.Name))
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	_, _ = w.Write(data)
}
