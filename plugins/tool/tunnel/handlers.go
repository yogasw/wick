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

type dashboardConfig struct {
	TunnelID           string `json:"tunnel_id"`
	AuthMode           string `json:"auth_mode"`
	RuntimeKeySet      bool   `json:"runtime_key_set"`
	CloudflareTokenSet bool   `json:"cloudflare_token_set"`
}

func publicConfig(s settings) dashboardConfig {
	d := dashboardConfig{
		TunnelID:           strings.TrimSpace(s.TunnelID),
		AuthMode:           "OAuth discovery",
		RuntimeKeySet:      strings.TrimSpace(s.RuntimeKey) != "",
		CloudflareTokenSet: strings.TrimSpace(s.CloudflareToken) != "",
	}
	if strings.TrimSpace(s.WickToken) != "" {
		d.AuthMode = "Wick PAT · OAuth discovery disabled"
	}
	return d
}

type dashboardData struct {
	Host      string          `json:"host"`
	Providers []providerState `json:"providers"`
	Config    dashboardConfig `json:"config"`
	CheckedAt string          `json:"checked_at"`
	Events    []tunnelEvent   `json:"events"`
}

func dashboard(s settings) dashboardData {
	return dashboardData{
		Host: runtime.GOOS + "/" + runtime.GOARCH, Providers: tunnelController.states(s),
		Config: publicConfig(s), CheckedAt: formatTunnelTime(time.Now()), Events: tunnelController.openAIEvents.recent(),
	}
}

var dashboardTemplate = template.Must(template.New("tunnel").Parse(`<main id="tunnel-dashboard" class="mx-auto max-w-5xl space-y-5 p-4">
<header class="flex flex-wrap items-center justify-between gap-3">
<div><h1 class="text-xl font-semibold">Tunnel overview</h1><p class="text-sm opacity-70">Check client health, OpenAI polling, and MCP verification.</p></div>
<a href="/manager/tools/tunnel" class="rounded-lg border border-white-300 dark:border-navy-600 px-4 py-2 text-sm font-medium">Settings</a>
</header>
<div class="flex flex-wrap items-center justify-between gap-2 text-sm opacity-75"><span id="runtime">Host {{.Host}} · Wick managed clients</span><span id="refresh-state" role="status" data-checked-at="{{.CheckedAt}}">Last checked {{.CheckedAt}}</span></div>
<section id="providers" class="grid gap-4 lg:grid-cols-2">
{{range .Providers}}
<article data-card="{{.Provider}}" class="rounded-xl border border-white-300 dark:border-navy-600 bg-white-100 dark:bg-navy-800 p-4 space-y-4">
<div class="flex items-start justify-between gap-3"><div><h2 class="font-semibold">{{if eq .Provider "openai-mcp"}}OpenAI Secure MCP{{else}}Cloudflare Tunnel{{end}}</h2><p data-enabled class="text-xs opacity-70">{{if .Enabled}}Enabled{{else}}Disabled{{end}}</p></div><span data-state class="rounded-full border px-3 py-1 text-xs font-medium{{if eq .State "connected"}} text-green-600{{else if eq .State "attention"}} text-red-600{{end}}">{{.Label}}</span></div>
<p data-detail class="text-sm opacity-80" {{if not .Detail}}hidden{{end}}>{{.Detail}}</p>
<dl data-evidence class="space-y-2 text-sm">
{{range .Evidence}}<div><dt class="text-xs opacity-60">{{.Label}}</dt><dd>{{.Value}}</dd></div>{{end}}
</dl>
<p data-next class="text-sm opacity-80" {{if not .NextAction}}hidden{{end}}>{{.NextAction}}</p>
<dl class="space-y-2 text-sm">
{{if eq .Provider "openai-mcp"}}
<div><dt class="text-xs opacity-60">Tunnel ID</dt><dd data-config="tunnel_id" class="font-mono break-all">{{if $.Config.TunnelID}}{{$.Config.TunnelID}}{{else}}Not configured{{end}}</dd></div>
<div><dt class="text-xs opacity-60">Authentication</dt><dd data-config="auth_mode">{{$.Config.AuthMode}}</dd></div>
<div><dt class="text-xs opacity-60">Runtime API key</dt><dd data-config="runtime_key_set">{{if $.Config.RuntimeKeySet}}Stored{{else}}Not configured{{end}}</dd></div>
{{else}}
<div><dt class="text-xs opacity-60">Tunnel token</dt><dd data-config="cloudflare_token_set">{{if $.Config.CloudflareTokenSet}}Stored{{else}}Not configured{{end}}</dd></div>
{{end}}
<div><dt class="text-xs opacity-60">Client binary</dt><dd data-source>{{.Source}}</dd></div>
</dl>
<div class="flex flex-wrap gap-2 border-t border-white-300 dark:border-navy-600 pt-3">
<button type="button" data-action="start" data-provider="{{.Provider}}" class="rounded-lg border px-3 py-2 text-sm" {{if or (not .Enabled) .External .Active}}disabled{{end}}>Start</button>
<button type="button" data-action="stop" data-provider="{{.Provider}}" class="rounded-lg border px-3 py-2 text-sm" {{if or (not .Enabled) .External (not .Active)}}disabled{{end}}>Stop</button>
<button type="button" data-action="install" data-provider="{{.Provider}}" class="rounded-lg border px-3 py-2 text-sm">Install / update client</button>
</div>
</article>
{{end}}
</section>
<details class="rounded-xl border border-white-300 dark:border-navy-600 p-4">
<summary class="cursor-pointer font-medium">Recent OpenAI client events</summary>
<p class="mt-2 text-xs opacity-70">Up to 20 events from this Wick process.</p>
<p id="events-empty" class="mt-2 text-sm opacity-70" {{if .Events}}hidden{{end}}>No events recorded.</p>
<ul id="events" class="mt-2 space-y-2 text-sm">
{{range .Events}}<li><time datetime="{{.Time}}" class="text-xs opacity-60">{{.Time}}</time> · {{.Label}}{{if .HTTPStatus}} · HTTP {{.HTTPStatus}}{{end}}{{if .RetryMS}} · Retry delay {{.RetryMS}} ms{{end}}</li>{{end}}
</ul>
</details>
<p id="message" role="status" class="text-sm"></p>
<details id="catalog-panel" class="rounded-xl border border-white-300 dark:border-navy-600 p-4"><summary class="cursor-pointer font-medium">Wick connector catalog</summary><p class="mt-2 text-xs opacity-70">Connector catalog is independent of tunnel connectivity.</p><div id="catalog" class="mt-2 text-sm">Open to load connectors.</div></details>
</main><script src="/tools/tunnel/static/tunnel.js?v=2" defer></script>`))

func page(c *tool.Ctx) {
	u, _ := c.User()
	if !u.IsAdmin {
		c.W.WriteHeader(403)
		return
	}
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
	s := cfg(c)
	tunnelController.update(s)
	p, a := c.PathValue("provider"), c.PathValue("action")
	if p != openAIProvider && p != "cloudflare" {
		c.JSON(404, map[string]string{"error": "unknown provider"})
		return
	}
	switch a {
	case "start":
		if !s.enabled(p) || !s.valid(p) {
			c.JSON(400, map[string]string{"error": "save valid settings and enable this provider first"})
			return
		}
		tunnelController.mu.Lock()
		tunnelController.stopped[p] = false
		tunnelController.mu.Unlock()
		tunnelController.reconcile()
	case "stop":
		tunnelController.reconcileMu.Lock()
		tunnelController.mu.Lock()
		tunnelController.stopped[p] = true
		tunnelController.mu.Unlock()
		tunnelController.stop(p)
		tunnelController.reconcileMu.Unlock()
	case "install":
		binary, e := installProviderClient(c.R.Context(), tunnelController.dir, p)
		if e != nil {
			c.JSON(502, map[string]string{"error": e.Error()})
			return
		}
		c.JSON(200, map[string]string{"binary": binary})
		return
	default:
		c.JSON(404, map[string]string{"error": "unknown action"})
		return
	}
	c.JSON(200, map[string]bool{"ok": true})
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
	if managedBinary(dir, p) != "" {
		return "managed"
	}
	if _, e := safeexec.LookPath(clientName(p)); e == nil {
		return "PATH"
	}
	return "unavailable"
}
