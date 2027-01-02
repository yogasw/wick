package nodeclient

import (
	"crypto/x509"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Same-node mode: the poll accepts a permit whose validator is the source
// node only under the same-node mode; a 403 surfaces its fixed denial code.
func TestRebaselineValidationPollSameNodeAndNamedDenial(t *testing.T) {
	key := newKey(t)
	fp, _ := Fingerprint(&key.PublicKey)
	op := strings.Repeat("a", 64)
	var reply func(w http.ResponseWriter)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { reply(w) }))
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	c, e := NewWithDeviceProof(server.URL, testWorkspace, roots, key)
	if e != nil {
		t.Fatal(e)
	}
	s := &Session{client: c, nodeID: "node-a", token: tokenOfByte(9), fingerprint: fp, seq: new(fakeSequence), gate: make(chan struct{}, 1)}
	permit := func(mode, source string) func(w http.ResponseWriter) {
		return func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]any{"permit": SignedRebaselineValidationPermit{Body: RebaselineValidationBody{
				OperationID: op, SourceNode: source, Validator: RebaselineValidator{NodeID: "node-a", ProofFingerprint: fp, Mode: mode}}, Signature: "x"}})
		}
	}
	reply = permit(SameNodeValidatorMode, "node-a")
	if p, e := s.PollRebaselineValidation(t.Context(), op); e != nil || p == nil {
		t.Fatalf("same-node permit refused: %v", e)
	}
	for _, bad := range []func(http.ResponseWriter){permit(DetachedValidatorMode, "node-a"), permit(SameNodeValidatorMode, "node-b")} {
		reply = bad
		if _, e := s.PollRebaselineValidation(t.Context(), op); e == nil {
			t.Fatal("mode/node mismatch accepted")
		}
	}
	reply = permit(DetachedValidatorMode, "node-b")
	if p, e := s.PollRebaselineValidation(t.Context(), op); e != nil || p == nil {
		t.Fatalf("detached permit refused: %v", e)
	}
	for body, want := range map[string]string{
		`{"error":"rebaseline_denied:gate_validation_validator_is_source"}`: "rebaseline_denied:gate_validation_validator_is_source",
		`{"error":"rebaseline_unavailable"}`:                                "rebaseline_unavailable",
		`not json`:                                                          "rebaseline_unavailable",
	} {
		reply = func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			w.Write([]byte(body))
		}
		_, e := s.PollRebaselineValidation(t.Context(), op)
		var refused *RebaselineValidationRefused
		if !errors.As(e, &refused) || refused.Reason != want || !errors.Is(e, errRebaselineValidation) || !strings.Contains(e.Error(), want) {
			t.Fatalf("403 %q: got %v", body, e)
		}
	}
}
