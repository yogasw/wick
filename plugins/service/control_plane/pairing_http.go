package main

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"html/template"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	wickplugin "github.com/yogasw/wick/pkg/plugin"
	"github.com/yogasw/wick/pkg/service"
)

const (
	cfgPairState      = "pairing_state_dir"
	cfgPairCredential = "pairing_credential_file"
	cfgPairVersion    = "pairing_wick_version"
	cfgPairHeartbeat  = "pairing_heartbeat"
	pairingPath       = "/x/control_plane/pairing"
)

type pairingStatus struct {
	State, Credential, Origin, Workspace, Fingerprint, NodeID, Detail string
	Fresh, Prepared, Enrolled, Available, Provision, HeartbeatReady   bool
	LastHeartbeat                                                     string
}

type pairingController struct {
	cfg                      func(string) string
	roots                    *x509.CertPool
	mu                       sync.Mutex
	lastScope, lastHeartbeat string
}

func newPairingController(cfg func(string) string, roots *x509.CertPool) *pairingController {
	return &pairingController{cfg: cfg, roots: roots}
}

func registerPairing(mux *http.ServeMux, cfg func(string) string) {
	c := newPairingController(cfg, nil)
	mux.Handle("/pairing", c)
	mux.Handle("/pairing/", c)
	// There is no host lifecycle callback; the service process owns this
	// goroutine and exits with it. Disabled unless an admin opts in.
	go c.supervise()
}

func (c *pairingController) supervise() {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for range t.C {
		if c.cfg(cfgPairHeartbeat) != "true" {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		c.mu.Lock()
		s := c.inspect(ctx)
		if s.Enrolled && s.HeartbeatReady {
			if err := c.heartbeat(ctx, s); err != nil {
				c.lastScope = ""
				c.lastHeartbeat = ""
			}
		}
		c.mu.Unlock()
		cancel()
	}
}

var pairingPage = template.Must(template.New("pairing").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>Wick Control Plane</title>
<style>
:root{color-scheme:light dark;font-family:system-ui,sans-serif;color:#17202b;background:#f5f6f8}body{margin:0}main{max-width:760px;margin:0 auto;padding:40px 24px 72px}a{color:#1565b6}h1{font-size:2rem;letter-spacing:-.05em;margin:10px 0}h2{font-size:1.15rem;margin-top:0}.muted{color:#526273}.stack{display:grid;gap:16px}section{background:white;border:1px solid #dce1e8;border-radius:14px;padding:22px}.badge{display:inline-block;padding:4px 10px;border-radius:20px;background:#edf1f6;font-size:.82rem;font-weight:600}dl{display:grid;grid-template-columns:140px minmax(0,1fr);gap:10px;margin-bottom:0}dt{color:#526273}dd{margin:0;overflow-wrap:anywhere}label{display:block;margin:12px 0 6px;font-weight:550}input:not([type=checkbox]){width:100%;box-sizing:border-box;border:1px solid #bac5d3;border-radius:8px;padding:11px;font-size:1rem;background:white;color:inherit}button{background:#165db5;color:white;padding:11px 17px;border:0;border-radius:9px;font-weight:650;margin-top:15px;cursor:pointer}button:focus-visible,a:focus-visible,input:focus-visible{outline:3px solid #78b5fd;outline-offset:2px}.alert{padding:12px 15px;border-left:3px solid #be7b00;background:#fff7e5;color:#614300}.good{color:#08643b}code{overflow-wrap:anywhere}form{margin:0}.check{font-weight:400;font-size:.92em}@media(prefers-color-scheme:dark){:root{background:#15191f;color:#eef2f6}section,input:not([type=checkbox]){background:#1c222a;border-color:#454f5a}.muted,dt{color:#a9b4c2}.badge{background:#34404e}.good{color:#8bddb1}a{color:#8bbcff}}@media(max-width:480px){main{padding:24px 14px}section{padding:16px}dl{grid-template-columns:1fr;gap:5px}dd{margin-bottom:10px}}
</style></head><body><main>
<a href="/admin/advanced">← Advanced</a><h1>Wick Control Plane</h1><p class="muted">Connect this Wick installation to a trusted Gate. Pairing only registers this device and verifies its heartbeat; it does not send your application data.</p>
{{if .Notice}}<p class="alert" role="status">{{.Notice}}</p>{{end}}
<div class="stack"><section><h2>Device identity</h2><span class="badge">{{if .Status.Enrolled}}Enrollment stored{{else if .Status.Prepared}}Ready to pair{{else if .Status.Fresh}}Not prepared{{else}}Setup required{{end}}</span>
<p>{{.Status.Detail}}</p>
{{if .Status.Prepared}}<dl><dt>Gate device origin</dt><dd>{{.Status.Origin}}</dd><dt>Workspace</dt><dd>{{.Status.Workspace}}</dd><dt>Fingerprint</dt><dd><code>{{.Status.Fingerprint}}</code></dd>{{if .Status.Enrolled}}<dt>Device ID</dt><dd><code>{{.Status.NodeID}}</code></dd>{{end}}</dl>{{end}}
{{if .Status.Fresh}}<form method="post" action="/x/control_plane/pairing/prepare" autocomplete="off">
<label for="origin">Gate device origin (HTTPS)</label><input id="origin" name="origin" type="url" placeholder="https://devices.example.com" required maxlength="256">
<label for="workspace">Gate workspace ID</label><input id="workspace" name="workspace" required maxlength="64" pattern="[A-Za-z0-9_\-]+">
<p class="muted">Use the independently provisioned device origin, not the owner dashboard URL. Verify both values with your Gate administrator.</p>
{{if .Status.Provision}}<p class="muted">The protected device identity and credential will be created at these separate local locations:</p>{{end}}<dl><dt>Device state</dt><dd><code>{{.Status.State}}</code></dd><dt>Credential file</dt><dd><code>{{.Status.Credential}}</code></dd></dl><label class="check"><input type="checkbox" name="exclude" value="yes" required> I verified both paths are excluded from backups and restores.</label>
<button>Prepare device</button></form>{{end}}</section>
{{if and .Status.Prepared .Status.Available (not .Status.Enrolled)}}<section><h2>Pair with Gate</h2><p>Verify the fingerprint above in Gate's Devices page, generate a one-time ticket, then enter it here. Never share the ticket in chat or command history.</p><form method="post" action="/x/control_plane/pairing/enroll" autocomplete="off"><label for="ticket">One-time pairing ticket</label><input id="ticket" type="password" name="ticket" required minlength="43" maxlength="43" autocomplete="off" spellcheck="false"><button>Pair device</button></form></section>{{end}}
{{if .Status.Enrolled}}<section><h2>Device heartbeat</h2>{{if .Status.LastHeartbeat}}<p class="good">Last verified by this service: {{.Status.LastHeartbeat}}</p>{{else}}<p>No heartbeat verified by this service in its current process. Enrollment alone is not proof of connectivity.</p>{{end}}
{{if .Status.HeartbeatReady}}<form method="post" action="/x/control_plane/pairing/heartbeat"><button>Verify heartbeat</button></form>{{else}}<p>Configure the actual Wick build version in the service settings to send a heartbeat.</p>{{end}}<p class="muted">Automatic heartbeat is {{if .Auto}}enabled{{else}}disabled{{end}}. Stop any other heartbeat supervisor before enabling it in the service settings.</p></section>{{end}}
<section><h2>R2 sync</h2><span class="badge">Not available</span><p>Device pairing and heartbeat are separate from encrypted backup and incremental sync. No database or credentials have been uploaded by this page.</p></section></div></main></body></html>`))

func pairingHeaders(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "private, no-store")
	// Same-origin form submits must retain a real Origin; no-referrer can
	// cause browsers to serialize it as null. Cross-origin referrers are still suppressed.
	w.Header().Set("Referrer-Policy", "same-origin")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
}

func samePairingOrigin(r *http.Request) bool {
	base, e := url.Parse(service.BaseURL(r))
	o, e2 := url.Parse(r.Header.Get("Origin"))
	return e == nil && e2 == nil && o.Scheme == "https" && base.Scheme == "https" && o.Host != "" && strings.EqualFold(o.Host, base.Host) &&
		o.User == nil && o.Path == "" && o.RawQuery == "" && o.Fragment == "" && r.Header.Get("Sec-Fetch-Site") != "cross-site"
}

func (c *pairingController) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	pairingHeaders(w)
	if !isAdmin(r) {
		http.Error(w, "Admin access required.", http.StatusForbidden)
		return
	}
	if r.URL.RawQuery != "" {
		http.Error(w, "Query strings are not accepted.", http.StatusBadRequest)
		return
	}
	if r.Method != "GET" && r.Method != "POST" {
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "Method not allowed.", http.StatusMethodNotAllowed)
		return
	}
	if r.Method == "GET" && r.URL.Path != "/pairing" {
		http.NotFound(w, r)
		return
	}
	if r.Method == "POST" && !samePairingOrigin(r) {
		http.Error(w, "A same-origin HTTPS request is required.", http.StatusForbidden)
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	notice := ""
	code := http.StatusOK
	status := c.inspect(ctx)
	if r.Method == "POST" {
		media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || media != "application/x-www-form-urlencoded" {
			http.Error(w, "Form content required.", http.StatusUnsupportedMediaType)
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, 1025))
		defer clear(body)
		if err != nil || len(body) > 1024 {
			http.Error(w, "Invalid form.", http.StatusBadRequest)
			return
		}
		v, err := url.ParseQuery(string(body))
		if err != nil {
			http.Error(w, "Invalid form.", http.StatusBadRequest)
			return
		}
		defer v.Del("ticket")
		only := func(keys ...string) bool {
			if len(v) != len(keys) {
				return false
			}
			for _, k := range keys {
				if len(v[k]) != 1 {
					return false
				}
			}
			return true
		}
		switch r.URL.Path {
		case "/pairing/prepare":
			if !status.Fresh || !only("origin", "workspace", "exclude") || v.Get("exclude") != "yes" {
				code = http.StatusConflict
				notice = "Device cannot be prepared with the current state or form."
			} else if c.prepare(ctx, status, v.Get("origin"), v.Get("workspace")) != nil {
				code = http.StatusConflict
				notice = "Prepare failed. Verify the trusted origin, workspace and protected local storage."
			} else {
				notice = "Device prepared. Verify its fingerprint and create a pairing ticket in Gate."
			}
		case "/pairing/enroll":
			if !status.Prepared || status.Enrolled || !status.Available || !only("ticket") {
				code = http.StatusConflict
				notice = "Pairing is unavailable for this device."
			} else {
				ticket := []byte(v.Get("ticket"))
				v.Del("ticket")
				err := c.enroll(ctx, status, ticket)
				clear(ticket)
				if err != nil {
					code = http.StatusConflict
					notice = "Pairing was not confirmed. Verify the Gate registry before any retry."
				} else {
					notice = "Enrollment stored. Verify a heartbeat to confirm connectivity."
				}
			}
		case "/pairing/heartbeat":
			if len(v) != 0 || !status.Enrolled || !status.HeartbeatReady {
				code = http.StatusConflict
				notice = "Heartbeat is unavailable for this device."
			} else if c.heartbeat(ctx, status) != nil {
				c.lastScope = ""
				c.lastHeartbeat = ""
				code = http.StatusBadGateway
				notice = "Heartbeat was not confirmed. Verify the Gate device origin and registry."
			} else {
				notice = "Heartbeat verified."
			}
		default:
			http.NotFound(w, r)
			return
		}
		status = c.inspect(ctx)
	}
	if r.Header.Get(wickplugin.HeaderAdminPageView) == "1" {
		w.Header().Set("Content-Type", wickplugin.AdminPageContentType)
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(nativePairingPage(status, notice, c.cfg(cfgPairHeartbeat) == "true"))
		return
	}
	w.WriteHeader(code)
	_ = pairingPage.Execute(w, struct {
		Status pairingStatus
		Notice string
		Auto   bool
	}{status, notice, c.cfg(cfgPairHeartbeat) == "true"})
}

// nativePairingPage is a data-only view. The Wick host renders the same
// pairing state using its own admin navigation, components, and theme.
func nativePairingPage(s pairingStatus, notice string, auto bool) wickplugin.AdminPageView {
	doc := wickplugin.AdminPageView{
		Description: "Connect this Wick installation to a trusted Gate. Pairing registers this device and verifies its heartbeat, without uploading application data.",
		Notice:      notice,
	}
	identity := wickplugin.AdminPageSection{Title: "Device identity", Description: s.Detail, Status: "Setup required"}
	switch {
	case s.Enrolled:
		identity.Status = "Enrollment stored"
	case s.Prepared:
		identity.Status = "Ready to pair"
	case s.Fresh:
		identity.Status = "Not prepared"
	}
	if s.Prepared {
		identity.Details = []wickplugin.AdminPageDetail{
			{Label: "Gate device origin", Value: s.Origin},
			{Label: "Workspace", Value: s.Workspace},
			{Label: "Fingerprint", Value: s.Fingerprint, Code: true},
		}
		if s.Enrolled {
			identity.Details = append(identity.Details, wickplugin.AdminPageDetail{Label: "Device ID", Value: s.NodeID, Code: true})
		}
	}
	if s.Fresh {
		identity.Details = []wickplugin.AdminPageDetail{
			{Label: "Device state", Value: s.State, Code: true},
			{Label: "Credential file", Value: s.Credential, Code: true},
		}
		identity.Form = &wickplugin.AdminPageForm{
			Action: "/pairing/prepare", Submit: "Prepare device",
			Help: "Use the independently provisioned device origin, not the owner dashboard URL. Verify both values with your Gate administrator. The workspace ID is not the device label. Paste the exact ID from Gate. Keep the protected state and credential separate from backups and restores.",
			Fields: []wickplugin.AdminPageField{
				{Name: "origin", Label: "Gate device origin (HTTPS)", Type: "url", Placeholder: "https://devices.example.com", Required: true, MaxLength: 256},
				{Name: "workspace", Label: "Gate workspace ID", Type: "text", Required: true, MaxLength: 64, Pattern: "[A-Za-z0-9_\\-]+", Normalize: "workspace-slug", Placeholder: "Copy workspace ID from Gate"},
				{Name: "exclude", Label: "I verified both paths are excluded from backups and restores.", Type: "checkbox", Value: "yes", Required: true},
			},
		}
	}
	doc.Sections = append(doc.Sections, identity)
	if s.Prepared && s.Available && !s.Enrolled {
		doc.Sections = append(doc.Sections, wickplugin.AdminPageSection{
			Title: "Pair with Gate", Description: "Verify the fingerprint in Gate's Devices page, generate a one-time ticket, then enter it here. Never share the ticket in chat or command history.",
			Form: &wickplugin.AdminPageForm{Action: "/pairing/enroll", Submit: "Pair device", Fields: []wickplugin.AdminPageField{{Name: "ticket", Label: "One-time pairing ticket", Type: "password", Required: true, MinLength: 43, MaxLength: 43}}},
		})
	}
	if s.Enrolled {
		section := wickplugin.AdminPageSection{Title: "Device heartbeat", Description: "No heartbeat verified by this service in its current process. Enrollment alone is not proof of connectivity.", Note: "Automatic heartbeat is disabled. Stop any other heartbeat supervisor before enabling it in the service settings."}
		if auto {
			section.Note = "Automatic heartbeat is enabled. Do not run another heartbeat supervisor."
		}
		if s.LastHeartbeat != "" {
			section.Description = "Last verified by this service: " + s.LastHeartbeat
			section.Status = "Verified"
		}
		if s.HeartbeatReady {
			section.Form = &wickplugin.AdminPageForm{Action: "/pairing/heartbeat", Submit: "Verify heartbeat"}
		} else {
			section.Description += " Configure the actual Wick build version in the service settings to send a heartbeat."
		}
		doc.Sections = append(doc.Sections, section)
	}
	doc.Sections = append(doc.Sections, wickplugin.AdminPageSection{Title: "R2 sync", Status: "Not available", Description: "Device pairing and heartbeat are separate from encrypted backup and incremental sync. No database or credentials have been uploaded by this page."})
	return doc
}
