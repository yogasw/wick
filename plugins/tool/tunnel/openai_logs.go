package main

import (
	"bytes"
	"encoding/json"
	"math"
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
