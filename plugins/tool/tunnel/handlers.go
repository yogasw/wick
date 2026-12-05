package main

import (
	"context"
	"github.com/a-h/templ"
	"github.com/yogasw/wick/pkg/tool"
	"io"
	"net/http"
	"net/url"
	"os/exec"
	"runtime"
	"strings"
)

func page(c *tool.Ctx) {
	u, _ := c.User()
	if !u.IsAdmin {
		c.W.WriteHeader(403)
		return
	}
	tunnelController.update(cfg(c))
	c.HTML(templ.ComponentFunc(func(_ context.Context, w io.Writer) error {
		_, e := io.WriteString(w, `<main class="mx-auto max-w-5xl space-y-6 p-4"><header><h1 class="text-2xl font-bold">Tunnel</h1><p class="text-sm opacity-75">Manage provider tunnel clients. Provider readiness does not confirm an MCP tool call.</p></header><section class="rounded-xl border p-4"><h2 class="text-lg font-semibold">Runtime status</h2><p id="runtime" class="text-sm">Loading…</p><div id="providers" class="mt-3 grid gap-3 md:grid-cols-2"></div></section><section class="rounded-xl border p-4"><h2 class="text-lg font-semibold">OpenAI Secure MCP Tunnel</h2><form id="openai" class="grid gap-3 md:grid-cols-2"><label><input name="openai_enabled" type="checkbox"> Enabled</label><label>Tunnel ID<input name="openai_tunnel_id" class="block w-full rounded border p-2"></label><label>Runtime API key<input name="openai_runtime_key" type="password" autocomplete="new-password" class="block w-full rounded border p-2" placeholder="Leave blank to keep saved key"></label><label>Optional Wick PAT<input name="openai_wick_token" type="password" autocomplete="new-password" class="block w-full rounded border p-2" placeholder="Leave blank to keep saved token"></label><label class="md:col-span-2">Wick MCP URL<input name="openai_mcp_url" class="block w-full rounded border p-2" placeholder="http://127.0.0.1:8080"></label><button class="rounded bg-blue-600 px-4 py-2 text-white">Save OpenAI settings</button></form><p class="mt-2 text-sm opacity-75">The /mcp path is appended automatically. ChatGPT OAuth and a Wick PAT are separate credentials.</p></section><section class="rounded-xl border p-4"><h2 class="text-lg font-semibold">Cloudflare Tunnel</h2><form id="cloudflare" class="grid gap-3 md:grid-cols-2"><label><input name="cloudflare_enabled" type="checkbox"> Enabled</label><label>Named tunnel token<input name="cloudflare_token" type="password" autocomplete="new-password" class="block w-full rounded border p-2" placeholder="Leave blank to keep saved token"></label><button class="rounded bg-blue-600 px-4 py-2 text-white">Save Cloudflare settings</button></form></section><section class="rounded-xl border p-4"><h2 class="text-lg font-semibold">Wick MCP connector catalog</h2><p class="text-sm opacity-75">This catalog is distinct from provider tunnel status. Catalog presence does not prove that a ChatGPT MCP tool call succeeds.</p><div id="catalog" class="mt-2 text-sm">Loading connector catalog…</div></section><p id="message" role="status" class="text-sm"></p></main><script src="/tools/tunnel/static/tunnel.js"></script>`)
		return e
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
	c.JSON(200, map[string]any{"host": runtime.GOOS + "/" + runtime.GOARCH, "supervisor": "Wick tool plugin (keep-warm managed children)", "systemd_available": systemdAvailable(), "providers": tunnelController.states(s)})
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
		tunnelController.mu.Lock()
		tunnelController.stopped[p] = true
		tunnelController.mu.Unlock()
		tunnelController.stop(p)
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
	if _, e := exec.LookPath(clientName(p)); e == nil {
		return "PATH"
	}
	return "unavailable"
}
