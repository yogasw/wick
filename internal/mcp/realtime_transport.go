package mcp

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/yogasw/wick/internal/login"
)

// ServeHTTP handles only authenticated service callbacks. The server checks
// plugin identity and scope before routing here. No client headers are trusted.
func (rt *Realtime) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !rt.enabled() {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	session := r.Header.Get("Realtime-Session")
	handle := r.Header.Get("Realtime-Handle")
	action := r.Header.Get("Realtime-Action")
	if action == "claim" {
		var proof struct{ Ticket, Verifier string }
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&proof) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		handle = rt.claim(session, proof.Ticket, proof.Verifier)
	}
	rt.mu.Lock()
	now := rt.now()
	rt.prune(now)
	l := rt.leases[session]
	if l == nil || handle == "" || l.handle != handle {
		rt.mu.Unlock()
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if action == "release" {
		l.cancel()
		delete(rt.leases, session)
		rt.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if action == "forward" {
		if l.calls >= 8 {
			rt.mu.Unlock()
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		l.calls++
		l.last = now
		defer func() {
			rt.mu.Lock()
			l.calls--
			rt.mu.Unlock()
		}()
	}
	deadline := l.deadline
	rt.mu.Unlock()

	ctx, cancel := context.WithDeadline(r.Context(), deadline)
	defer cancel()
	stop := context.AfterFunc(l.ctx, cancel)
	defer stop()
	if !rt.auth.recheck(ctx, l.owner) {
		if ctx.Err() != nil {
			return
		}
		rt.invalidate(l)
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	user, err := rt.auth.users.GetUserByID(ctx, l.owner.user)
	if ctx.Err() != nil {
		return
	}
	if err != nil || user == nil || !user.Approved || user.ID != l.owner.user {
		rt.invalidate(l)
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	switch action {
	case "claim":
		w.Header().Set("Realtime-Handle", handle)
		w.WriteHeader(http.StatusNoContent)
	case "check":
		w.WriteHeader(http.StatusNoContent)
	case "forward":
		// Re-enter the same MCP dispatcher with fresh tags. No bindingKey is
		// installed here, so the socket cannot mint or renew a delegation.
		tags := rt.auth.users.GetUserFilterTagIDs(ctx, user.ID)
		req, err := http.NewRequestWithContext(login.WithUser(ctx, user, tags), http.MethodPost, "/mcp", r.Body)
		if err != nil || ctx.Err() != nil {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		req.RemoteAddr = r.RemoteAddr
		req.Header.Set("User-Agent", "wick-realtime")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		rt.handler.ServeHTTP(w, req)
	default:
		w.WriteHeader(http.StatusBadRequest)
	}
}

func (rt *Realtime) invalidate(l *lease) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.leases[l.session] == l {
		delete(rt.leases, l.session)
		l.cancel()
	}
}
