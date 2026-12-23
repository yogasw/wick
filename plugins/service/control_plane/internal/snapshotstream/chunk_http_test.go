package snapshotstream

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/chunkwire"
)

func TestHTTPChunkTransportProgress(t *testing.T) {
	calls := []string{}
	rank := 0
	corrupt := false
	received := false
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := base64.RawURLEncoding.DecodeString(r.Header.Get("Wick-Chunk-Intent"))
		if err != nil {
			t.Error(err)
			w.WriteHeader(401)
			return
		}
		var i chunkwire.Intent
		if json.Unmarshal(raw, &i) != nil || !strings.HasSuffix(r.URL.Path, "/"+i.Action) || r.Header.Get("Wick-Chunk-Credential") == "" {
			t.Error("bad proof request")
			w.WriteHeader(401)
			return
		}
		calls = append(calls, i.Action)
		switch i.Action {
		case "status":
			json.NewEncoder(w).Encode(map[string]int{"phase": rank})
		case "stage":
			b, _ := io.ReadAll(r.Body)
			if string(b) != "synthetic" || r.Method != "PUT" {
				t.Error("wrong chunk")
			}
			rank = 1
			w.WriteHeader(204)
		case "promote":
			rank = 2
			w.WriteHeader(204)
		case "verify":
			rank = 3
			w.WriteHeader(204)
		case "receipt":
			b, _ := io.ReadAll(r.Body)
			received = len(b) > 0
			if !corrupt {
				w.Header().Set("Wick-Chunk-Status", "absent")
			}
			w.WriteHeader(404)
		default:
			w.WriteHeader(500)
		}
	}))
	defer server.Close()
	auth := func(ctx context.Context, _ string, _ string, _ chunkwire.Intent, submit func(context.Context, []byte) error) error {
		return submit(ctx, []byte(`{"fixture":true}`))
	}
	tr, err := NewHTTPChunkTransport(server.URL+"/chunk", server.Client(), auth)
	if err != nil {
		t.Fatal(err)
	}
	m := ChunkManifest{Workspace: "workspace", Sender: "sender", ChunkSHA256s: []string{strings.Repeat("a", 64)}}
	d := strings.Repeat("b", 64)
	if r, err := tr.Lookup(context.Background(), m, d); err != nil || r != nil || !received {
		t.Fatalf("lookup: %v %v", r, err)
	}
	if err := tr.Ensure(context.Background(), m, d, 0, []byte("synthetic")); err != nil {
		t.Fatal(err)
	}
	if err := tr.Ensure(context.Background(), m, d, 0, []byte("synthetic")); err != nil {
		t.Fatal(err)
	}
	if strings.Join(calls, ",") != "receipt,status,stage,promote,verify,status" {
		t.Fatalf("calls: %v", calls)
	}
	corrupt = true
	if _, err := tr.Lookup(context.Background(), m, d); err == nil {
		t.Fatal("ordinary 404 treated as authoritative absence")
	}
}

func TestHTTPChunkTransportCompactNegotiationAndNoFallback(t *testing.T) {
	calls := []string{}
	progress := "30"
	deny := false
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := base64.RawURLEncoding.DecodeString(r.Header.Get("Wick-Chunk-Intent"))
		var i chunkwire.Intent
		if err != nil || json.Unmarshal(raw, &i) != nil || !i.Valid() {
			t.Error("invalid compact intent")
			w.WriteHeader(403)
			return
		}
		calls = append(calls, i.Action)
		switch i.Action {
		case "begin":
			w.Header().Set("Wick-Chunk-Ensure", "v1")
			w.Header().Set("Wick-Chunk-Progress", progress)
			w.WriteHeader(204)
		case "ensure":
			b, _ := io.ReadAll(r.Body)
			if i.Index == nil || *i.Index != 1 || string(b) != "tail" || r.Method != "PUT" || r.Header.Get("Content-Type") != "application/octet-stream" {
				t.Error("wrong compact chunk request")
			}
			if deny {
				w.WriteHeader(403)
				return
			}
			w.WriteHeader(204)
		default:
			t.Error("unexpected fallback:", i.Action)
			w.WriteHeader(500)
		}
	}))
	defer server.Close()
	auth := func(ctx context.Context, _ string, _ string, _ chunkwire.Intent, submit func(context.Context, []byte) error) error {
		return submit(ctx, []byte(`{"fixture":true}`))
	}
	tr, err := NewHTTPChunkTransport(server.URL+"/chunk", server.Client(), auth)
	if err != nil {
		t.Fatal(err)
	}
	m := ChunkManifest{Workspace: "workspace", Sender: "sender", ChunkSHA256s: []string{strings.Repeat("a", 64), strings.Repeat("c", 64)}}
	d := strings.Repeat("b", 64)
	if err := tr.Begin(t.Context(), m, d); err != nil {
		t.Fatal(err)
	}
	if err := tr.Ensure(t.Context(), m, d, 0, []byte("already verified")); err != nil {
		t.Fatal(err)
	}
	if err := tr.Ensure(t.Context(), m, d, 1, []byte("tail")); err != nil {
		t.Fatal(err)
	}
	deny = true
	if err := tr.Ensure(t.Context(), m, d, 1, []byte("tail")); err == nil {
		t.Fatal("denial treated as success")
	}
	if strings.Join(calls, ",") != "begin,ensure,ensure" {
		t.Fatalf("calls: %v", calls)
	}
	progress = "3x"
	if err := tr.Begin(t.Context(), m, d); err == nil {
		t.Fatal("invalid progress accepted")
	}
}

func TestAdaptiveCompactBatchBounds(t *testing.T) {
	tr := &httpChunkTransport{ensureDigest: "d", ensureProgress: "000030", batchSize: 2, batchSupported: true}
	m := ChunkManifest{}
	if n := tr.PreferredBatch(m, "d", 0); n != 2 {
		t.Fatal(n)
	}
	tr.observeBatch(3 * time.Second)
	tr.observeBatch(3 * time.Second)
	if n := tr.PreferredBatch(m, "d", 0); n != 3 {
		t.Fatal(n)
	}
	tr.observeBatch(3 * time.Second)
	tr.observeBatch(3 * time.Second)
	if n := tr.PreferredBatch(m, "d", 0); n != 4 {
		t.Fatal(n)
	}
	if n := tr.PreferredBatch(m, "d", 3); n != 1 {
		t.Fatal(n)
	}
	tr.observeBatch(30 * time.Second)
	if n := tr.PreferredBatch(m, "d", 0); n != 2 {
		t.Fatal(n)
	}
	tr.observeBatch(30 * time.Second)
	if n := tr.PreferredBatch(m, "d", 0); n != 1 {
		t.Fatal(n)
	}
}

func TestHTTPChunkRangeExactProofAndBackoff(t *testing.T) {
	calls := 0
	hashes := []string{strings.Repeat("a", 64), strings.Repeat("b", 64)}
	expected := sha256.Sum256([]byte(strings.Join(hashes, "")))
	body := make([]byte, ChunkBytes+1)
	body[len(body)-1] = 42
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var i chunkwire.Intent
		raw, _ := base64.RawURLEncoding.DecodeString(r.Header.Get("Wick-Chunk-Intent"))
		if json.Unmarshal(raw, &i) != nil || !i.Valid() {
			t.Error("invalid intent")
			w.WriteHeader(403)
			return
		}
		if i.Action == "begin" {
			w.Header().Set("Wick-Chunk-Ensure", "v2")
			w.Header().Set("Wick-Chunk-Progress", "00")
			w.WriteHeader(204)
			return
		}
		calls++
		got, _ := io.ReadAll(r.Body)
		if i.Action != "ensure_range" || i.Index == nil || *i.Index != 0 || i.Count != 2 || i.ChunkSHA256 != hex.EncodeToString(expected[:]) || r.Method != "PUT" || !bytes.Equal(got, body) {
			t.Error("wrong batch proof/body")
			w.WriteHeader(403)
			return
		}
		if calls == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(429)
			return
		}
		w.WriteHeader(204)
	}))
	defer server.Close()
	proofs := 0
	auth := func(ctx context.Context, _ string, _ string, _ chunkwire.Intent, submit func(context.Context, []byte) error) error {
		proofs++
		return submit(ctx, []byte(`{"fixture":true}`))
	}
	raw, err := NewHTTPChunkTransport(server.URL+"/chunk", server.Client(), auth)
	if err != nil {
		t.Fatal(err)
	}
	tr := raw.(*httpChunkTransport)
	m := ChunkManifest{Workspace: "workspace", Sender: "sender", ChunkSHA256s: hashes, CipherBytes: ChunkBytes + 1}
	d := strings.Repeat("d", 64)
	if err := tr.Begin(t.Context(), m, d); err != nil {
		t.Fatal(err)
	}
	if err := tr.EnsureBatch(t.Context(), m, d, 0, 2, body); err != nil {
		t.Fatal(err)
	}
	if calls != 2 || proofs != 3 || tr.batchSize != 1 {
		t.Fatalf("calls=%d proofs=%d batch=%d", calls, proofs, tr.batchSize)
	}
}
