package snapshotstream

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/chunkwire"
)

func TestRenewHTTPChunkRestore(t *testing.T) {
	ctx := context.Background()
	key := baselineTestAuthority(t)
	intent := BaselineIntent{Scope: Scope{Workspace: "lab", Sender: "source", Receiver: "receiver", SnapshotID: "snap", Dataset: "all", KeyID: "key", PlainBytes: ChunkBytes}, Generation: 1, KeyEpoch: 1}
	cipher := bytes.Repeat([]byte{7}, ChunkBytes+303)
	sum := sha256.Sum256(cipher)
	m, err := buildChunkManifest(ctx, intent, bytes.NewReader(cipher), int64(len(cipher)), hex.EncodeToString(sum[:]))
	if err != nil {
		t.Fatal(err)
	}
	digest, err := chunkManifestDigest(m)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Second)
	f := &chunkFixture{key: key, now: now, done: map[int]string{}}
	for i, h := range m.ChunkSHA256s {
		f.done[i] = h
	}
	r, err := f.Commit(ctx, m, digest)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"good", "receipt 404", "receipt redirect", "duplicate receipt", "malformed receipt", "read 403", "wrong read type", "wrong read length", "corrupt read", "expired during read", "local wrong identity", "bad immutable reference"} {
		t.Run(mode, func(t *testing.T) {
			renewals, reads, seq := 0, 0, 0
			clock := func() time.Time { return now }
			auth := func(ctx context.Context, workspace, node string, i chunkwire.Intent, submit func(context.Context, []byte) error) error {
				if workspace != m.Workspace || node != m.Receiver || i.ActorNode != m.Receiver || !i.Valid() {
					t.Fatal("wrong recipient proof")
				}
				seq++
				if mode == "local wrong identity" {
					return errors.New("wrong session")
				}
				return submit(ctx, []byte("fixture-"+strconv.Itoa(seq)))
			}
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				rawIntent, err := base64.RawURLEncoding.DecodeString(req.Header.Get("Wick-Chunk-Intent"))
				if err != nil {
					t.Error(err)
					w.WriteHeader(403)
					return
				}
				var i chunkwire.Intent
				proof, _ := base64.RawURLEncoding.DecodeString(req.Header.Get("Wick-Chunk-Credential"))
				if json.Unmarshal(rawIntent, &i) != nil || !i.Valid() || i.ActorNode != m.Receiver || i.Workspace != m.Workspace ||
					i.ManifestSHA256 != digest || string(proof) != "fixture-"+strconv.Itoa(seq) || req.Method != "POST" {
					t.Error("invalid recipient request")
					w.WriteHeader(403)
					return
				}
				switch req.URL.Path {
				case "/private/chunks/renew_receipt":
					renewals++
					body, _ := io.ReadAll(req.Body)
					if i.Action != "renew_receipt" || !bytes.Equal(raw, body) || req.Header.Get("Content-Type") != "application/json" {
						t.Error("renew intent mismatch")
						w.WriteHeader(403)
						return
					}
					if mode == "receipt 404" {
						w.Header().Set("Wick-Chunk-Status", "absent")
						w.WriteHeader(404)
						return
					}
					if mode == "receipt redirect" {
						http.Redirect(w, req, "/untrusted", http.StatusTemporaryRedirect)
						return
					}
					w.Header().Set("Content-Type", "application/json")
					switch mode {
					case "duplicate receipt":
						_, _ = w.Write([]byte(strings.Replace(string(receipt), "{", `{"signature":"AAAA",`, 1)))
					case "malformed receipt":
						_, _ = w.Write([]byte(strings.Replace(string(receipt), "wick-chunk-receipt-v1", "invalid", 1)))
					default:
						_, _ = w.Write(receipt)
					}
				case "/private/chunks/read_chunk":
					if i.Action != "read_chunk" || i.Index == nil || *i.Index != reads || i.ChunkSHA256 != m.ChunkSHA256s[reads] || req.ContentLength != 0 {
						t.Error("read intent mismatch")
						w.WriteHeader(403)
						return
					}
					index := reads
					reads++
					if mode == "read 403" {
						w.WriteHeader(403)
						return
					}
					data := append([]byte(nil), cipher[index*ChunkBytes:min((index+1)*ChunkBytes, len(cipher))]...)
					w.Header().Set("Content-Type", "application/octet-stream")
					if mode == "wrong read type" {
						w.Header().Set("Content-Type", "application/json")
					}
					if mode == "wrong read length" {
						data = data[:len(data)-1]
					}
					if mode == "corrupt read" {
						data[0] ^= 1
					}
					w.Header().Set("Content-Length", strconv.Itoa(len(data)))
					_, _ = w.Write(data)
				default:
					t.Error("unexpected route or redirect followed")
					w.WriteHeader(403)
				}
			}))
			defer server.Close()
			result, open, err := RenewHTTPChunkRestore(ctx, server.URL+"/private/chunks", server.Client(), intent, m, &key.PublicKey, func() time.Time { return clock() }, auth)
			switch mode {
			case "receipt 404", "receipt redirect", "duplicate receipt", "malformed receipt", "local wrong identity":
				if err == nil || result != nil || open != nil || reads != 0 {
					t.Fatal("invalid renewal accepted")
				}
				return
			}
			if err != nil || result == nil || open == nil || renewals != 1 {
				t.Fatalf("renew: %v", err)
			}
			if mode == "expired during read" {
				clock = func() time.Time { return now.Add(2 * time.Minute) }
			}
			for index := range m.ChunkSHA256s {
				e, err := immutableChunkRequest(m, digest, index)
				if err != nil {
					t.Fatal(err)
				}
				if mode == "bad immutable reference" {
					e.Reference += "bad"
				}
				rd, err := open(ctx, e)
				if mode != "good" {
					if err == nil || rd != nil {
						t.Fatal("invalid read accepted")
					}
					if (mode == "bad immutable reference" || mode == "expired during read") && reads != 0 {
						t.Fatal("unauthorized read reached server")
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				body, err := io.ReadAll(rd)
				if err != nil || !bytes.Equal(body, cipher[index*ChunkBytes:min((index+1)*ChunkBytes, len(cipher))]) {
					t.Fatal("incorrect read")
				}
				rd.Close()
			}
			if reads != len(m.ChunkSHA256s) {
				t.Fatal("incomplete reads")
			}
		})
	}
}
