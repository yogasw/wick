package main

import (
	"bytes"
	"encoding/json"
	"math"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog/log"
)

const (
	openAILogLineLimit = 4096
	openAILogInterval  = 30 * time.Second
)

type openAIClientEvent struct {
	category   string
	statusCode int
	retry      time.Duration
}

// Both child output streams use the same writer, so os/exec serializes Write
// calls. Only the rate-limit deadline is read from the controller goroutine.
type openAIClientLogs struct {
	line        []byte
	discardLine bool
	last        map[string]time.Time
	retryUntil  atomic.Int64
	emit        func(openAIClientEvent)
}

func newOpenAIClientLogs(emit func(openAIClientEvent)) *openAIClientLogs {
	return &openAIClientLogs{
		line: make([]byte, 0, openAILogLineLimit),
		last: make(map[string]time.Time),
		emit: emit,
	}
}

func (l *openAIClientLogs) retryDeadline() time.Time {
	return time.UnixMilli(l.retryUntil.Load())
}

func (l *openAIClientLogs) Write(p []byte) (int, error) {
	size := len(p)
	for len(p) > 0 {
		chunk, rest, complete := bytes.Cut(p, []byte{'\n'})
		if len(chunk) > cap(l.line)-len(l.line) {
			l.discardLine = true
		}
		if !l.discardLine {
			l.line = append(l.line, chunk...)
		}
		if !complete {
			break
		}
		if !l.discardLine {
			l.record(l.line)
		}
		l.line = l.line[:0]
		l.discardLine = false
		p = rest
	}
	return size, nil
}

func (l *openAIClientLogs) record(line []byte) {
	var entry struct {
		Message    string `json:"msg"`
		StatusCode int    `json:"status_code"`
		RetryMS    int64  `json:"retry_in_ms"`
	}
	if json.Unmarshal(line, &entry) != nil {
		return
	}

	// Emit only local constant event names and validated numeric fields.
	// Provider messages, URLs, identifiers, credentials and raw output can
	// appear in additional child fields and are never forwarded.
	var event openAIClientEvent
	switch entry.Message {
	case "poll failed; backing off":
		event.category = "poll_failed"
	case "poll timed out; backing off":
		event.category = "poll_timeout"
	case "poller recovered; polling operational":
		event.category = "poll_recovered"
	case "OAuth discovery failed; retrying":
		event.category = "oauth_discovery_retry"
	case "OAuth discovery failed":
		event.category = "oauth_discovery_failed"
	case "tunnel-client process started; readiness and control-plane polling are reported separately":
		event.category = "process_started"
	default:
		return
	}
	if entry.StatusCode >= 100 && entry.StatusCode <= 599 {
		event.statusCode = entry.StatusCode
	}
	if entry.RetryMS > 0 && entry.RetryMS <= math.MaxInt64/int64(time.Millisecond) {
		event.retry = time.Duration(entry.RetryMS) * time.Millisecond
	}

	now := time.Now()
	if event.statusCode == 429 && event.retry > 0 {
		l.retryUntil.Store(max(l.retryUntil.Load(), now.Add(event.retry).UnixMilli()))
	}
	if now.Sub(l.last[event.category]) >= openAILogInterval {
		l.last[event.category] = now
		l.emit(event)
	}
}

func logOpenAIClientEvent(event openAIClientEvent) {
	entry := log.Info().Str("provider", openAIProvider).Str("event", event.category)
	if event.statusCode != 0 {
		entry.Int("http_status", event.statusCode)
	}
	if event.retry > 0 {
		entry.Dur("retry_after", event.retry)
	}
	entry.Msg("OpenAI tunnel client")
}

const tunnelEventLimit = 20

type tunnelEvent struct {
	Time       string `json:"time"`
	Label      string `json:"label"`
	HTTPStatus int    `json:"http_status,omitempty"`
	RetryMS    int64  `json:"retry_ms,omitempty"`
}

type tunnelEventHistory struct {
	mu     sync.Mutex
	events []tunnelEvent
}

func (h *tunnelEventHistory) record(event openAIClientEvent) {
	labels := map[string]string{
		"poll_failed":            "OpenAI poll failed",
		"poll_timeout":           "OpenAI poll timed out",
		"poll_recovered":         "OpenAI polling recovered",
		"oauth_discovery_retry":  "OAuth discovery will retry",
		"oauth_discovery_failed": "OAuth discovery failed",
		"process_started":        "Client process started",
		"liveness_restart":       "Client restart after liveness failures",
	}
	label, ok := labels[event.category]
	if !ok {
		return
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.events) == tunnelEventLimit {
		copy(h.events, h.events[1:])
		h.events = h.events[:tunnelEventLimit-1]
	}
	h.events = append(h.events, tunnelEvent{
		Time: formatTunnelTime(time.Now()), Label: label, HTTPStatus: event.statusCode, RetryMS: event.retry.Milliseconds(),
	})
}

func (h *tunnelEventHistory) recent() []tunnelEvent {
	h.mu.Lock()
	defer h.mu.Unlock()

	events := make([]tunnelEvent, len(h.events))
	for i := range events {
		events[i] = h.events[len(h.events)-1-i]
	}
	return events
}
