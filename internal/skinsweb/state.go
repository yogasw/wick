package skinsweb

import (
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/yogasw/wick/internal/login"
	"github.com/yogasw/wick/internal/pkg/skins"
	"github.com/yogasw/wick/internal/pkg/upgrade"
	"github.com/yogasw/wick/internal/skinstate"
)

// MaxStateBody caps a state write (the whole request body).
const MaxStateBody = 256 << 10

const (
	maxClientLen   = 64
	heartbeatEvery = 25 * time.Second
)

// stateHeartbeat and drainCheck are vars so tests need not wait.
var (
	stateHeartbeat = heartbeatEvery
	drainCheck     = 2 * time.Second
)

func (h *Handler) registerState(r Mux) {
	r.HandleFunc("GET /api/skins/state/{skinKey}", h.getState)
	r.HandleFunc("PUT /api/skins/state/{skinKey}", h.putState)
	r.HandleFunc("GET /api/skins/state/{skinKey}/stream", h.streamState)
}

// stateAuth resolves the caller and the skin key, answering the error itself.
func (h *Handler) stateAuth(w http.ResponseWriter, r *http.Request) (user, key string, ok bool) {
	u := login.GetUser(r.Context())
	if u == nil {
		writeErr(w, http.StatusUnauthorized, "authentication required")
		return "", "", false
	}
	key = r.PathValue("skinKey")
	if !skins.ValidKey(key) {
		writeErr(w, http.StatusBadRequest, "invalid skin key")
		return "", "", false
	}
	return u.ID, key, true
}

type statePayload struct {
	Rev  int64           `json:"rev"`
	Data json.RawMessage `json:"data"`
}

func payload(st skinstate.State) statePayload {
	return statePayload{Rev: st.Rev, Data: json.RawMessage(st.Data)}
}

func (h *Handler) getState(w http.ResponseWriter, r *http.Request) {
	user, key, ok := h.stateAuth(w, r)
	if !ok {
		return
	}
	st, err := h.State.Get(r.Context(), user, key)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not read state")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, payload(st))
}

type putRequest struct {
	BaseRev *int64          `json:"baseRev"`
	Data    json.RawMessage `json:"data"`
	Client  string          `json:"client"`
}

func (h *Handler) putState(w http.ResponseWriter, r *http.Request) {
	user, key, ok := h.stateAuth(w, r)
	if !ok {
		return
	}
	// Refusing form posts keeps a cross-site <form> from rewriting the state.
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "application/json" {
		writeErr(w, http.StatusUnsupportedMediaType, "send application/json")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, MaxStateBody)
	var req putRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeErr(w, http.StatusRequestEntityTooLarge, "state is larger than 256 KB")
			return
		}
		writeErr(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	var obj map[string]json.RawMessage
	if d := strings.TrimSpace(string(req.Data)); !strings.HasPrefix(d, "{") || json.Unmarshal(req.Data, &obj) != nil || obj == nil {
		writeErr(w, http.StatusBadRequest, "data must be a JSON object")
		return
	}
	if req.BaseRev != nil && *req.BaseRev < 0 {
		writeErr(w, http.StatusBadRequest, "baseRev must not be negative")
		return
	}
	if len(req.Client) > maxClientLen {
		req.Client = req.Client[:maxClientLen]
	}
	st, err := h.State.Put(r.Context(), user, key, req.BaseRev, string(req.Data), req.Client)
	if errors.Is(err, skinstate.ErrConflict) {
		writeJSON(w, http.StatusConflict, payload(st))
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not store state")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"rev": st.Rev})
}

type streamPayload struct {
	Rev    int64           `json:"rev"`
	Data   json.RawMessage `json:"data"`
	Client string          `json:"client,omitempty"`
}

// streamState is the SSE feed: the current state first, then one event per
// accepted write (from any device of the same person).
func (h *Handler) streamState(w http.ResponseWriter, r *http.Request) {
	user, key, ok := h.stateAuth(w, r)
	if !ok {
		return
	}
	rc := http.NewResponseController(w)
	// Subscribe before reading so a write in between cannot be missed.
	ch, cancel := h.State.Subscribe(user, key)
	defer cancel()
	cur, err := h.State.Get(r.Context(), user, key)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not read state")
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	// Clear the server's write timeout: the stream lives until the client goes.
	_ = rc.SetWriteDeadline(time.Time{})

	send := func(ev streamPayload) bool {
		b, err := json.Marshal(ev)
		if err != nil {
			return false
		}
		if _, err := fmt.Fprintf(w, "data: %s\n\n", b); err != nil {
			return false
		}
		return rc.Flush() == nil
	}
	if !send(streamPayload{Rev: cur.Rev, Data: json.RawMessage(cur.Data)}) {
		return
	}

	ctx := r.Context()
	beat := time.NewTicker(stateHeartbeat)
	defer beat.Stop()
	drain := time.NewTicker(drainCheck)
	defer drain.Stop()
	last := cur.Rev
	for {
		select {
		case ev := <-ch:
			// An event older than what was already sent adds nothing.
			if ev.Rev <= last {
				continue
			}
			last = ev.Rev
			if !send(streamPayload{Rev: ev.Rev, Data: json.RawMessage(ev.Data), Client: ev.Client}) {
				return
			}
		case <-beat.C:
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil || rc.Flush() != nil {
				return
			}
		case <-drain.C:
			// This process is handing over to a successor: let the client reconnect.
			if upgrade.Draining() {
				return
			}
		case <-ctx.Done():
			return
		}
	}
}
