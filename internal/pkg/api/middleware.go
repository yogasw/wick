package api

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"github.com/yogasw/wick/internal/pkg/config"
	"github.com/yogasw/wick/internal/pkg/sanitizer"
	"io"
	"net"
	"net/http"
	"runtime/debug"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

var sanitizerInstance = sanitizer.New()

type Middleware func(http.Handler) http.Handler

func chainMiddleware(h http.Handler, middlewares ...Middleware) http.Handler {
	for _, middleware := range middlewares {
		h = middleware(h)
	}

	return h
}

type responseWriter struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func wrapResponseWriter(w http.ResponseWriter) *responseWriter {
	return &responseWriter{ResponseWriter: w}
}

func (rw *responseWriter) Status() int {
	return rw.status
}

func (rw *responseWriter) WriteHeader(code int) {
	if !rw.wroteHeader {
		rw.status = code
		rw.wroteHeader = true
		rw.ResponseWriter.WriteHeader(code)
	}
}

// Unwrap allows http.NewResponseController to traverse the wrapper chain
// and reach the real http.Flusher / deadline setter on the underlying conn.
func (rw *responseWriter) Unwrap() http.ResponseWriter {
	return rw.ResponseWriter
}

// Hijack delegates to the underlying ResponseWriter so WebSocket upgraders
// (gorilla/websocket) that type-assert http.Hijacker directly still work.
func (rw *responseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h, ok := rw.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, fmt.Errorf("underlying ResponseWriter does not implement http.Hijacker")
	}
	return h.Hijack()
}

func logSeverity(statusCode int) zerolog.Level {
	switch {
	case statusCode >= 500:
		return zerolog.ErrorLevel
	case statusCode >= 400:
		return zerolog.WarnLevel
	case statusCode >= 300:
		return zerolog.WarnLevel
	case statusCode >= 200:
		return zerolog.InfoLevel
	default:
		return zerolog.DebugLevel
	}
}

type logFields struct {
	RemoteIP   string
	Host       string
	UserAgent  string
	Method     string
	Path       string
	Query      string
	Body       string
	Headers    http.Header
	StatusCode int
	Latency    float64
}

func (l *logFields) MarshalZerologObject(e *zerolog.Event) {
	e.
		Str("remote_ip", l.RemoteIP).
		Str("host", l.Host).
		Str("user_agent", l.UserAgent).
		Str("method", l.Method).
		Str("path", l.Path).
		Str("query", l.Query).
		Str("body", l.Body).
		Interface("headers", l.Headers).
		Int("status_code", l.StatusCode).
		Float64("latency", l.Latency)
}

func loggerHandler(filter func(w http.ResponseWriter, r *http.Request) bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Check filter
			if filter != nil && filter(w, r) {
				next.ServeHTTP(w, r)
				return
			}

			// Start timer
			start := time.Now()

			// Read request body for logging — but only small, non-streaming
			// bodies. Large uploads / multipart / octet-stream are skipped so
			// the logger never buffers a multi-MB payload into memory; the
			// downstream handler then reads the untouched r.Body directly.
			var buf []byte
			const maxLogBody = 64 << 10 // 64 KiB
			ct := r.Header.Get("Content-Type")
			streaming := strings.Contains(ct, "multipart/form-data") ||
				strings.Contains(ct, "application/octet-stream") ||
				strings.Contains(ct, "text/event-stream")
			if r.Body != nil && !streaming && r.ContentLength >= 0 && r.ContentLength <= maxLogBody {
				buf, _ = io.ReadAll(r.Body)

				// Restore the io.ReadCloser to its original state
				r.Body = io.NopCloser(bytes.NewBuffer(buf))
			}

			// Wraps an http.ResponseWriter, returning a proxy that allows you to
			// hook into various parts of the response process.
			ww := wrapResponseWriter(w)
			next.ServeHTTP(ww, r)

			dur := float64(time.Since(start).Nanoseconds()/1e4) / 100.0

			// Create log fields
			body := sanitizerInstance.SanitizeJSON(buf)
			if isCredentialPath(r.URL.Path) {
				// Form-encoded password posts never round-trip through
				// the JSON sanitizer (it bails when Unmarshal fails),
				// so blanket-redact the body for known credential routes.
				body = "******"
			}
			fields := &logFields{
				RemoteIP:   r.RemoteAddr,
				Host:       r.Host,
				UserAgent:  r.UserAgent(),
				Method:     r.Method,
				Path:       r.URL.Path,
				Query:      sanitizerInstance.SanitizeQuery(r.URL.Query()),
				Body:       body,
				Headers:    sanitizerInstance.SanitizeHeaders(r.Header),
				StatusCode: ww.Status(),
				Latency:    dur,
			}

			sev := logSeverity(ww.Status())
			logEntry := log.Ctx(r.Context()).WithLevel(sev).EmbedObject(fields)
			logEntry.Msg("http request")

		})
	}
}

// isCredentialPath flags routes whose POST body carries a secret —
// password, session secret, encryption key, connector secret, etc.
// The access logger blanket-redacts the body for these paths because
// their form-urlencoded or multipart payloads bypass the JSON-only
// sanitizer.
func isCredentialPath(p string) bool {
	switch p {
	case "/auth/login-password", "/profile/setup", "/profile/password",
		// OAuth token exchange: form body with code, code_verifier and
		// refresh_token.
		"/oauth/token":
		return true
	}
	// Prefix matches cover dynamic <key> / <id> segments where we'd
	// otherwise need to chase every new secret config the operator can
	// edit. /admin/variables/* = app-level secrets; /manager/.../configs/*
	// = per-connector / per-tool / per-job secrets (any IsSecret row in
	// the configs reflector).
	if strings.HasPrefix(p, "/auth/passkey/") || strings.HasPrefix(p, "/profile/passkeys/") {
		return true
	}
	if strings.HasPrefix(p, "/admin/variables/") {
		return true
	}
	if strings.HasPrefix(p, "/manager/") && strings.Contains(p, "/configs/") {
		return true
	}
	return false
}

func realIPHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if rip := realIP(r); rip != "" {
			r.RemoteAddr = rip
		}

		next.ServeHTTP(w, r)
	})
}

func realIP(r *http.Request) string {
	trueClientIP := http.CanonicalHeaderKey("True-Client-IP")
	xForwardedFor := http.CanonicalHeaderKey("X-Forwarded-For")
	xRealIP := http.CanonicalHeaderKey("X-Real-IP")

	var ip string
	if tcip := r.Header.Get(trueClientIP); tcip != "" {
		ip = tcip
	} else if xrip := r.Header.Get(xRealIP); xrip != "" {
		ip = xrip
	} else if xff := r.Header.Get(xForwardedFor); xff != "" {
		i := strings.Index(xff, ",")
		if i == -1 {
			i = len(xff)
		}
		ip = xff[:i]
	}
	if ip == "" || net.ParseIP(ip) == nil {
		return ""
	}
	return ip
}

func recoverHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rvr := recover(); rvr != nil {
				if rvr == http.ErrAbortHandler {
					// we don't recover http.ErrAbortHandler so the response
					// to the client is aborted, this should not be logged
					panic(rvr)
				}

				err, ok := rvr.(error)
				if !ok {
					err = fmt.Errorf("%v", rvr)
				}

				log.Ctx(r.Context()).
					Error().
					Err(err).
					Bytes("stack", debug.Stack()).
					Msg("panic recover")

				w.WriteHeader(http.StatusInternalServerError)
			}
		}()

		next.ServeHTTP(w, r)
	})
}

func requestIDHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestIDHeader := "X-Request-Id"
		requestID := r.Header.Get(requestIDHeader)
		if requestID == "" {
			requestID = uuid.NewString()
			r.Header.Set(requestIDHeader, requestID)
		}

		// Set request ID in response header
		w.Header().Set(requestIDHeader, requestID)

		// Store in both zerolog context and regular context.
		// Crucial: derive from zerolog.Ctx(r.Context()), not the
		// global log.With(), so the logger BaseContext injected
		// (e.g. tray's serverLogger) is preserved instead of being
		// silently replaced by the global app-level logger.
		ctx := context.WithValue(r.Context(), config.RequestIDKey, requestID)
		base := zerolog.Ctx(ctx)
		ctx = base.With().
			Str("request_id", requestID).
			Logger().
			WithContext(ctx)

		r = r.WithContext(ctx)
		next.ServeHTTP(w, r)
	})
}

func corsHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")

		if r.Method == http.MethodOptions {
			w.Header().Set("Access-Control-Allow-Headers", "Accept, Content-Type, Content-Length, Accept-Encoding, X-CSRF-Token, Authorization, X-Api-Key")
			w.Header().Set("Access-Control-Allow-Methods", "GET, PUT, POST, HEAD, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Allow-Credentials", "true")
			w.Header().Set("Access-Control-Max-Age", "3600")
			w.WriteHeader(http.StatusNoContent)
			return
		}

		next.ServeHTTP(w, r)
	})
}
