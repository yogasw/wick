package main

import (
	"context"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"runtime"
	"strings"
	"time"

	"github.com/a-h/templ"
	"github.com/yogasw/wick/pkg/safeexec"
	"github.com/yogasw/wick/pkg/tool"
)

type dashboardData struct {
	Host      string          `json:"host"`
	Providers []providerState `json:"providers"`
	CheckedAt string          `json:"checked_at"`
}

func dashboard(s settings) dashboardData {
	return dashboardData{
		Host: runtime.GOOS + "/" + runtime.GOARCH, Providers: tunnelController.states(s),
		CheckedAt: formatTunnelTime(time.Now()),
	}
}

// The page is a shell: tunnel.js renders the provider list from the embedded
// snapshot and from /api/status, so the layout stays the same for any number
// of providers. Tunnels in use are expandable rows; unused ones collapse into
// a single line that points to Settings.
var dashboardTemplate = template.Must(template.New("tunnel").Parse(`<main id="tunnel-dashboard" class="mx-auto max-w-4xl space-y-4 p-4">
<style>
#tunnel-dashboard .tn-row{border:1px solid var(--tn-border);border-radius:.75rem;overflow:hidden}
#tunnel-dashboard{--tn-border:rgba(127,127,127,.28);--tn-soft:rgba(127,127,127,.08)}
#tunnel-dashboard .tn-head{display:flex;align-items:center;gap:.75rem;padding:.75rem 1rem;cursor:pointer;list-style:none}
#tunnel-dashboard .tn-head::-webkit-details-marker{display:none}
#tunnel-dashboard .tn-head:hover{background:var(--tn-soft)}
#tunnel-dashboard .tn-dot{width:.6rem;height:.6rem;border-radius:999px;flex:none;background:#9ca3af}
#tunnel-dashboard .tn-dot[data-tone=ok]{background:#22c55e}
#tunnel-dashboard .tn-dot[data-tone=warn]{background:#f59e0b}
#tunnel-dashboard .tn-dot[data-tone=bad]{background:#ef4444}
#tunnel-dashboard .tn-top{display:flex;flex-wrap:wrap;align-items:center;justify-content:space-between;gap:.75rem}
#tunnel-dashboard .tn-tools{display:flex;align-items:center;gap:.5rem}
#tunnel-dashboard .tn-title{min-width:0;flex:1}
#tunnel-dashboard .tn-title b{display:block;font-weight:600}
#tunnel-dashboard .tn-title small{display:block;font-size:.75rem;opacity:.7;white-space:nowrap;overflow:hidden;text-overflow:ellipsis}
#tunnel-dashboard .tn-list{display:grid;gap:.5rem}
#tunnel-dashboard .tn-foot{display:flex;flex-wrap:wrap;justify-content:space-between;gap:.5rem;font-size:.75rem;opacity:.6}
#tunnel-dashboard .tn-split{display:flex;flex-wrap:wrap;align-items:center;justify-content:space-between;gap:.5rem;font-size:.875rem}
#tunnel-dashboard .tn-actions{display:flex;gap:.4rem}
#tunnel-dashboard .tn-chev{transition:transform .15s;opacity:.6}
#tunnel-dashboard details[open] .tn-chev{transform:rotate(90deg)}
#tunnel-dashboard .tn-body{border-top:1px solid var(--tn-border);padding:1rem;display:grid;gap:1rem}
#tunnel-dashboard .tn-grid{display:grid;grid-template-columns:minmax(9rem,max-content) 1fr;gap:.35rem 1rem;font-size:.875rem}
#tunnel-dashboard .tn-grid dt{opacity:.65}
#tunnel-dashboard .tn-grid dd{display:flex;align-items:center;gap:.4rem;word-break:break-all;margin:0}
#tunnel-dashboard .tn-h{font-size:.7rem;font-weight:600;text-transform:uppercase;letter-spacing:.05em;opacity:.6;margin-bottom:.4rem}
#tunnel-dashboard .tn-btn{border:1px solid var(--tn-border);border-radius:.5rem;padding:.3rem .75rem;font-size:.8rem;font-weight:500}
#tunnel-dashboard .tn-btn:hover:not(:disabled){background:var(--tn-soft)}
#tunnel-dashboard .tn-btn:disabled{opacity:.45;cursor:not-allowed}
#tunnel-dashboard .tn-note{border-left:3px solid #f59e0b;background:var(--tn-soft);padding:.5rem .75rem;border-radius:.25rem;font-size:.85rem}
#tunnel-dashboard .tn-mono{font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-size:.8rem}
@media (max-width:640px){#tunnel-dashboard .tn-grid{grid-template-columns:1fr}#tunnel-dashboard .tn-head{flex-wrap:wrap}}
</style>
<header class="tn-top">
<div><h1 class="text-xl font-semibold">Tunnels</h1><p id="summary" class="text-sm opacity-70">Loading…</p></div>
<div class="tn-tools"><input id="filter" type="search" placeholder="Filter tunnels" class="tn-btn" hidden><a href="/manager/tools/tunnel" class="tn-btn">Settings</a></div>
</header>
<section id="providers" class="tn-list" aria-live="polite"></section>
<p id="unused" class="text-sm opacity-70" hidden></p>
<p class="tn-foot"><span id="runtime">Host {{.Host}}</span><span id="refresh-state" role="status" data-checked-at="{{.CheckedAt}}">Last checked {{.CheckedAt}}</span></p>
<script id="tunnel-data" type="application/json">{{.}}</script>
</main><script src="/tools/tunnel/static/tunnel.js?v=4" defer></script>`))

func page(c *tool.Ctx) {
	u, _ := c.User()
	if !u.IsAdmin {
		c.W.WriteHeader(403)
		return
	}
	c.W.Header().Set("Cache-Control", "no-store")
	s := cfg(c)
	tunnelController.update(s)
	data := dashboard(s)
	c.HTML(templ.ComponentFunc(func(_ context.Context, w io.Writer) error {
		return dashboardTemplate.Execute(w, data)
	}))
}

func status(c *tool.Ctx) {
	u, _ := c.User()
	if !u.IsAdmin {
		c.JSON(403, map[string]string{"error": "admin access required"})
		return
	}
	c.W.Header().Set("Cache-Control", "no-store")
	s := cfg(c)
	tunnelController.update(s)
	c.JSON(200, dashboard(s))
}

func action(c *tool.Ctx) {
	u, _ := c.User()
	if !u.IsAdmin || !sameOrigin(c.R) {
		c.JSON(403, map[string]string{"error": "admin access required"})
		return
	}
	p, a := c.PathValue("provider"), c.PathValue("action")
	if p != openAIProvider && p != "cloudflare" {
		c.JSON(404, map[string]string{"error": "unknown provider"})
		return
	}
	tunnelController.update(cfg(c))
	binary, code, err := tunnelController.runProviderAction(c.R.Context(), p, a, systemdUnitOwnsClient)
	if err != nil {
		c.JSON(code, map[string]string{"error": err.Error()})
		return
	}
	if binary != "" {
		c.JSON(code, map[string]string{"binary": binary})
		return
	}
	c.JSON(code, map[string]bool{"ok": true})
}
func sameOrigin(r *http.Request) bool {
	o := r.Header.Get("Origin")
	if o == "" {
		return false
	}
	proto := r.Header.Get("X-Forwarded-Proto")
	if proto == "" {
		if r.TLS != nil {
			proto = "https"
		} else {
			proto = "http"
		}
	}
	host := r.Header.Get("X-Forwarded-Host")
	if host == "" {
		host = r.Host
	}
	u, e := urlParse(o)
	return e == nil && u == strings.ToLower(proto)+"://"+strings.ToLower(host)
}
func urlParse(s string) (string, error) {
	u, e := url.Parse(s)
	if e != nil {
		return "", e
	}
	return u.Scheme + "://" + u.Host, nil
}
func providerClientSource(dir, p string) string {
	_, source := providerClient(dir, p)
	return source
}

func providerClient(dir, p string) (string, string) {
	if binary := managedBinary(dir, p); binary != "" {
		return binary, "managed"
	}
	if binary, e := safeexec.LookPath(clientName(p)); e == nil {
		return binary, "PATH"
	}
	return "", "unavailable"
}
