package nodeclient

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Captured from the actual pinned Workerd synthetic named Gate→Security→Owner
// fixture at the exact deployed source. It is public synthetic test data.
const workerdProposalAck = `{"proposalSHA256":"dd92838f8162849a3b4a7e67d1d8786e21f96bf9b2151fa5f0ba71af80bf0d96","status":"awaiting-owner"}`

func TestRebaselineProposalAcknowledgementStages(t *testing.T) {
	for _, test := range []struct{ name, stage string }{
		{"exact", ""}, {"status", "response-status"}, {"media", "response-media"}, {"encoding", "response-media"},
		{"order", "response-canonical"}, {"extra", "response-canonical"}, {"oversize", "response-body"}, {"result", "result"},
		{"header-timeout", "transport-timeout"}, {"body-timeout", "response-body-timeout"}, {"transport", "transport"}, {"sequence-timeout", "sequence-timeout"},
	} {
		t.Run(test.name, func(t *testing.T) {
			device := newKey(t)
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if test.name == "header-timeout" {
					time.Sleep(400 * time.Millisecond)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				switch test.name {
				case "status":
					w.WriteHeader(403)
					return
				case "media":
					w.Header().Set("Content-Type", "text/plain")
				case "encoding":
					w.Header().Set("Content-Encoding", "identity")
				case "body-timeout":
					w.WriteHeader(200)
					w.(http.Flusher).Flush()
					time.Sleep(400 * time.Millisecond)
					return
				case "order":
					w.Write([]byte(`{"status":"awaiting-owner","proposalSHA256":"` + strings.Repeat("a", 64) + `"}`))
					return
				case "extra":
					w.Write([]byte(strings.TrimSuffix(workerdProposalAck, "}") + `,"unexpected":true}`))
					return
				case "oversize":
					w.Write([]byte(strings.Repeat("x", rebaselineSourceLimit+1)))
					return
				case "result":
					w.Write([]byte(strings.Replace(workerdProposalAck, "awaiting-owner", "approved", 1)))
					return
				}
				w.Write([]byte(workerdProposalAck))
			}))
			defer server.Close()
			roots := x509.NewCertPool()
			roots.AddCert(server.Certificate())
			client, e := NewWithDeviceProof(server.URL, testWorkspace, roots, device)
			if e != nil {
				t.Fatal(e)
			}
			session := &Session{client: client, nodeID: "node", token: tokenOfByte(9), fingerprint: client.device.fingerprint, seq: new(fakeSequence), gate: make(chan struct{}, 1)}
			if test.name == "transport" {
				server.Close()
			}
			ctx := t.Context()
			if strings.HasSuffix(test.name, "-timeout") {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 150*time.Millisecond)
				defer cancel()
			}
			if test.name == "sequence-timeout" {
				session.gate <- struct{}{}
				defer func() { <-session.gate }()
			}
			got, e := session.ProposeRebaselineSource(ctx, []byte(`{"preparation":{}}`))
			if test.stage == "" {
				b, me := json.Marshal(got)
				if e != nil || me != nil || string(b) != workerdProposalAck {
					t.Fatal("exact canonical Workerd ack rejected", e)
				}
				return
			}
			if e == nil || RebaselineProposalAckStage(e) != test.stage || got != (RebaselineSourceProposalResult{}) {
				t.Fatalf("stage %q want %q", RebaselineProposalAckStage(e), test.stage)
			}
			if e.Error() != errRebaselineSource.Error() && e.Error() != context.DeadlineExceeded.Error() {
				t.Fatal("unexpected error disclosure")
			}
		})
	}
	if ValidRebaselineProposalAckStage("raw provider string") || RebaselineProposalAckStage(&proposalAckError{stage: "untrusted", cause: errRebaselineSource}) != "" {
		t.Fatal("unallowlisted stage")
	}
}

func TestLostProposalAckReadbackDoesNotResubmit(t *testing.T) {
	device := newKey(t)
	var recorded atomic.Bool
	var submits atomic.Int32
	prepared := []byte(`{"preparation":{"operationId":"` + strings.Repeat("a", 64) + `","workspace":"` + testWorkspace + `","sourceNode":"node","priorPhysicalProvisionSHA256":"` + strings.Repeat("b", 64) + `"}}`)
	digest := strings.Repeat("c", 64)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case rebaselineSourceOrigin + "propose":
			submits.Add(1)
			recorded.Store(true)
			time.Sleep(400 * time.Millisecond)
		case rebaselineSourceOrigin + "ack":
			if !recorded.Load() {
				t.Error("receipt lookup before record")
			}
			if r.ContentLength != 0 {
				t.Error("unexpected ack body")
			}
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"status":"recorded-current","proposalSHA256":"` + digest + `"}`))
		default:
			t.Error("unexpected request")
			w.WriteHeader(403)
		}
	}))
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	client, e := NewWithDeviceProof(server.URL, testWorkspace, roots, device)
	if e != nil {
		t.Fatal(e)
	}
	session := &Session{client: client, nodeID: "node", token: tokenOfByte(9), fingerprint: client.device.fingerprint, seq: new(fakeSequence), gate: make(chan struct{}, 1)}
	ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
	defer cancel()
	if _, e = session.ProposeRebaselineSource(ctx, prepared); e == nil || RebaselineProposalAckStage(e) != "transport-timeout" {
		t.Fatal("expected lost ack", e)
	}
	ack, e := session.ReadRebaselineCandidateAck(t.Context(), prepared)
	if e != nil || ack.Status != "recorded-current" || ack.ProposalSHA256 != digest || submits.Load() != 1 {
		t.Fatal("exact ACK did not recover without re-submission", e)
	}
}
