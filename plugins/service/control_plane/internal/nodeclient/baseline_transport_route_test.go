package nodeclient

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

type recordingTransport struct {
	name string
	hits *[]string
}

func (r recordingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	*r.hits = append(*r.hits, r.name)
	return nil, errors.New("recorded")
}

func TestBaselineTransportRoutesControlActionsToLongerHeaderTimeout(t *testing.T) {
	var hits []string
	origin := "https://machine.example.test"
	tr := &baselineOriginTransport{origin: origin, base: recordingTransport{"base", &hits},
		compact: recordingTransport{"compact", &hits}, control: recordingTransport{"control", &hits}}
	for _, c := range []struct{ action, method, want string }{
		{"receipt", http.MethodPost, "control"}, {"begin", http.MethodPost, "control"}, {"commit", http.MethodPost, "control"},
		{"renew_receipt", http.MethodPost, "control"}, {"ensure", http.MethodPut, "compact"}, {"ensure_range", http.MethodPut, "compact"},
		{"status", http.MethodPost, "base"}, {"stage", http.MethodPut, "base"},
	} {
		hits = hits[:0]
		_, _ = tr.RoundTrip(httptest.NewRequest(c.method, origin+privateChunkPath+"/"+c.action, nil))
		if len(hits) != 1 || hits[0] != c.want {
			t.Fatalf("%s routed to %v, want %s", c.action, hits, c.want)
		}
	}
	base := &http.Transport{ResponseHeaderTimeout: requestLimit}
	clone, _, ok := cloneGateTransport(base, chunkControlRequestLimit)
	if !ok || clone.(*http.Transport).ResponseHeaderTimeout != chunkControlRequestLimit || chunkControlRequestLimit < 2*time.Minute {
		t.Fatal("control transport must wait for a staged proof pass")
	}
}
