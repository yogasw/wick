package nodeclient

import (
	"context"
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func rebaselineTestSession(t *testing.T, h http.HandlerFunc) *Session {
	t.Helper()
	device := newKey(t)
	server := httptest.NewTLSServer(h)
	t.Cleanup(server.Close)
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	client, e := NewWithDeviceProof(server.URL, testWorkspace, roots, device)
	if e != nil {
		t.Fatal(e)
	}
	return &Session{client: client, nodeID: "node", token: tokenOfByte(9), fingerprint: client.device.fingerprint, seq: new(fakeSequence), gate: make(chan struct{}, 1)}
}

// The approval poll may sign the automatic approval inside the request; it
// must not inherit the 10 second heartbeat request limit.
func TestRebaselineSourceRequestUsesItsOwnLimit(t *testing.T) {
	if rebaselineSourceRequestLimit <= requestLimit || rebaselineSourceRequestLimit < time.Minute {
		t.Fatalf("rebaseline source limit %v must exceed heartbeat limit %v and be at least a minute", rebaselineSourceRequestLimit, requestLimit)
	}
	s := rebaselineTestSession(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"approval":{}}`))
	})
	if _, e := s.ReadRebaselineSourceApproval(t.Context(), strings.Repeat("a", 64), strings.Repeat("b", 64)); e != nil {
		t.Fatal(e)
	}
	client, closeIdle, ok := s.rebaselineSourceHTTP()
	if !ok {
		t.Fatal("gate transport not cloned")
	}
	defer closeIdle()
	if client.Timeout != rebaselineSourceRequestLimit || headerTimeout(client.Transport) != rebaselineSourceRequestLimit {
		t.Fatalf("rebaseline client timeout %v header timeout %v", client.Timeout, headerTimeout(client.Transport))
	}
	if _, gated := client.Transport.(*backoffGateTransport); !gated {
		t.Fatal("rebaseline client lost the Gate backoff")
	}
	if s.client.http.Timeout != requestLimit || headerTimeout(s.client.http.Transport) != requestLimit {
		t.Fatal("shared heartbeat client limit changed")
	}
}

func headerTimeout(rt http.RoundTripper) time.Duration {
	switch t := rt.(type) {
	case *backoffGateTransport:
		return t.base.ResponseHeaderTimeout
	case *http.Transport:
		return t.ResponseHeaderTimeout
	}
	return -1
}

func TestRebaselineSourceTransientClassification(t *testing.T) {
	old := rebaselineSourceRequestLimit
	rebaselineSourceRequestLimit = 150 * time.Millisecond
	t.Cleanup(func() { rebaselineSourceRequestLimit = old })
	for _, test := range []struct {
		name      string
		transient bool
		handler   http.HandlerFunc
	}{
		{"timeout", true, func(w http.ResponseWriter, r *http.Request) { time.Sleep(400 * time.Millisecond) }},
		{"unavailable", true, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }},
		{"rate-limited", true, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(429) }},
		{"not-approved", false, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(404) }},
		{"refused", false, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(403) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			s := rebaselineTestSession(t, test.handler)
			_, e := s.ReadRebaselineSourceApproval(t.Context(), strings.Repeat("a", 64), strings.Repeat("b", 64))
			if e == nil || RebaselineSourceTransient(e) != test.transient {
				t.Fatalf("error %v transient=%t want %t", e, RebaselineSourceTransient(e), test.transient)
			}
			if test.name == "timeout" && e != context.DeadlineExceeded {
				t.Fatalf("timeout must surface as the deadline, got %v", e)
			}
			if test.name != "timeout" && e.Error() != errRebaselineSource.Error() {
				t.Fatal("unexpected error disclosure", e)
			}
		})
	}
	// A propose 503 keeps its allowlisted stage and is transient.
	s := rebaselineTestSession(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(502) })
	_, e := s.ProposeRebaselineSource(t.Context(), []byte(`{"preparation":{}}`))
	if RebaselineProposalAckStage(e) != "response-status" || !RebaselineSourceTransient(e) {
		t.Fatalf("propose 502 stage %q transient %t", RebaselineProposalAckStage(e), RebaselineSourceTransient(e))
	}
}
