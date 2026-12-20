package snapshotstream

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestBaselineHTTPRetryUsesVerifiedReceiptWithoutUploading(t *testing.T) {
	ctx := context.Background()
	p, intent := prepareBaselineTest(t, 65536)
	key := baselineTestAuthority(t)
	now := time.Now()
	var mu sync.Mutex
	var uploaded int
	var rawReceipt []byte
	var lookups int
	var proofCounter int
	var acceptedMetadata string
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		enc := req.Header.Get("Wick-Baseline-Metadata")
		header, err := base64.RawURLEncoding.DecodeString(enc)
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var wire baselineWireManifest
		if json.Unmarshal(header, &wire) != nil || wire.Format != Format || wire.Workspace != intent.Scope.Workspace ||
			wire.Sender != intent.Scope.Sender || wire.Receiver != intent.Scope.Receiver ||
			wire.Dataset != intent.Scope.Dataset || wire.SnapshotID != intent.Scope.SnapshotID ||
			wire.KeyID != intent.Scope.KeyID || wire.PlainBytes != intent.Scope.PlainBytes ||
			wire.Generation != intent.Generation || wire.ExpectedGeneration != 0 || wire.KeyEpoch != intent.KeyEpoch ||
			req.Header.Get("Wick-Baseline-Proof") != fmt.Sprintf("%s %s %s %d", req.Method, req.URL.Path, enc, proofCounter) {
			t.Error("private request did not carry the exact authorized intent/proof")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if acceptedMetadata != "" && acceptedMetadata != enc {
			t.Error("retry changed authorized metadata")
			w.WriteHeader(http.StatusConflict)
			return
		}
		acceptedMetadata = enc
		switch {
		case req.Method == http.MethodPost && req.URL.Path == "/private/baseline/receipt":
			lookups++
			if len(rawReceipt) == 0 {
				w.Header().Set("Wick-Baseline-Status", "absent")
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = w.Write(rawReceipt)
		case req.Method == http.MethodPut && req.URL.Path == "/private/baseline/ciphertext":
			h := sha256.New()
			n, err := io.Copy(h, req.Body)
			if err != nil || n != wire.CipherBytes || n != req.ContentLength ||
				hex.EncodeToString(h.Sum(nil)) != wire.CipherSHA256 || req.Header.Get("Content-Type") != "application/octet-stream" {
				t.Error("unexpected body or length")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			uploaded++
			g := testGrant(ObjectManifest{Format: Format, Scope: intent.Scope, CipherBytes: n, Digest: wire.CipherSHA256}, intent, now)
			sig, err := SignGrant(key, g)
			if err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			rawReceipt, _ = json.Marshal(baselineHTTPReceipt{g, sig})
			panic(http.ErrAbortHandler) // signed receipt saved, response lost
		default:
			t.Error("unexpected private path or method")
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer s.Close()
	authenticate := func(ctx context.Context, op BaselineHTTPRequest, submit func(context.Context, string) error) error {
		mu.Lock()
		proofCounter++
		n := proofCounter
		mu.Unlock()
		route := strings.TrimPrefix(op.URL, s.URL)
		return submit(ctx, fmt.Sprintf("%s %s %s %d", op.Method, route, op.Metadata, n))
	}
	transport, err := NewHTTPBaselineTransport(s.URL+"/private/baseline", s.Client(), authenticate)
	if err != nil {
		t.Fatal(err)
	}
	authorize := func(context.Context, BaselineIntent) error { return nil }
	clock := func() time.Time { return now }
	if _, err := SendBaseline(ctx, p, intent, authorize, transport, &key.PublicKey, clock); err == nil {
		t.Fatal("lost upload response was incorrectly acknowledged")
	}
	if _, err := SendBaseline(ctx, p, intent, authorize, transport, &key.PublicKey, clock); err != nil {
		t.Fatalf("expected private receipt from verified retry: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if uploaded != 1 || lookups != 2 || proofCounter != 3 {
		t.Fatalf("unexpected requests: uploads=%d, lookups=%d, proofs=%d", uploaded, lookups, proofCounter)
	}
}

func TestBaselineHTTPRejectsRedirectAndInvalidLookupWithoutUpload(t *testing.T) {
	for _, status := range []int{http.StatusTemporaryRedirect, http.StatusUnauthorized, http.StatusNotFound, http.StatusOK} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			p, intent := prepareBaselineTest(t, 8192)
			key := baselineTestAuthority(t)
			other := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				t.Error("redirect crossed authority")
				w.WriteHeader(http.StatusBadRequest)
			}))
			defer other.Close()
			s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/private/baseline/receipt" {
					t.Error("invalid lookup triggered an upload")
				}
				w.Header().Set("Location", other.URL)
				w.WriteHeader(status)
				if status == http.StatusOK {
					_, _ = io.WriteString(w, "{\"grant\":{},\"signature\":\"YWJj\"}")
				}
			}))
			defer s.Close()
			auth := func(ctx context.Context, _ BaselineHTTPRequest, submit func(context.Context, string) error) error {
				return submit(ctx, "synthetic-proof")
			}
			transport, err := NewHTTPBaselineTransport(s.URL+"/private/baseline", s.Client(), auth)
			if err != nil {
				t.Fatal(err)
			}
			authorize := func(context.Context, BaselineIntent) error { return nil }
			if _, err := SendBaseline(context.Background(), p, intent, authorize, transport, &key.PublicKey, time.Now); err == nil {
				t.Fatal("accepted invalid private authority lookup")
			}
		})
	}
}

type baselineTestRoundTrip func(*http.Request) (*http.Response, error)

func (f baselineTestRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestBaselineHTTPDefaultDoesNotUseEnvironmentProxyOrExposeProof(t *testing.T) {
	c := baselinePrivateHTTPClient(nil)
	tr, ok := c.Transport.(*http.Transport)
	if !ok || tr.Proxy != nil {
		t.Fatal("private authority inherited the default environment proxy")
	}
	client := &http.Client{Transport: baselineTestRoundTrip(func(r *http.Request) (*http.Response, error) {
		return nil, errors.New("test transport failure with proof: " + r.Header.Get("Wick-Baseline-Proof"))
	})}
	ctx := context.Background()
	auth := func(ctx context.Context, _ BaselineHTTPRequest, submit func(context.Context, string) error) error {
		return submit(ctx, "not-for-error-text")
	}
	_, _, err := makeBaselineRequest(ctx, baselinePrivateHTTPClient(client), auth,
		BaselineHTTPRequest{Method: http.MethodPost, URL: "https://private.example/receipt", Metadata: "abc"}, nil, 0)
	if err == nil || strings.Contains(err.Error(), "not-for-error-text") {
		t.Fatalf("request error unexpectedly included auth material: %v", err)
	}
}
