package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"time"

	"github.com/yogasw/wick/internal/mcp"
	serviceplugin "github.com/yogasw/wick/internal/services/plugin"
)

func registerRealtime(host *serviceplugin.Host, h *mcp.Handler, auth *mcp.AuthMiddleware) {
	const scope = "mcp.realtime"
	enabled := func() bool {
		svc, ok := host.Get("realtime")
		return ok && slices.Contains(svc.Manifest.CallbackScopes, scope) &&
			svc.Sup.Status().State == serviceplugin.StateRunning && !host.Tokens.CallbackRevoked("realtime")
	}
	rt := h.EnableRealtime(auth, enabled, func(ctx context.Context) (string, error) {
		return realtimeSkills(ctx, host)
	})
	host.HandleCallback("POST /api/realtime", scope, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		caller, ok := serviceplugin.CallerFrom(r.Context())
		if !ok || caller.Key != "realtime" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		rt.ServeHTTP(w, r)
	}))
}

// Only the installed plugin supplies client examples, via its local socket.
func realtimeSkills(ctx context.Context, host *serviceplugin.Host) (string, error) {
	unavailable := errors.New("realtime skills unavailable")
	svc, ok := host.Get("realtime")
	if !ok {
		return "", unavailable
	}
	rt, err := svc.Sup.Transport()
	if err != nil {
		return "", unavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://plugin/_wick/skills", nil)
	if err != nil {
		return "", unavailable
	}
	res, err := rt.RoundTrip(req)
	if err != nil {
		return "", unavailable
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 16385))
	if err != nil || res.StatusCode != 200 || len(data) > 16384 {
		return "", unavailable
	}
	return string(data), nil
}
