package snapshotstream

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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
