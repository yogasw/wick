package snapshotstream

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/chunkwire"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// This test is opt-in so regular Go-only jobs do not acquire a Node/TLS
// runtime dependency. All sockets bind to loopback and all keys are fixtures.
func TestChunkCrossLanguageHTTPS(t *testing.T) {
	if os.Getenv("WICK_CHUNK_HANDLER") == "" {
		t.Skip("set WICK_CHUNK_HANDLER to the companion private TS handler path")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal(err)
	}
	p, intent := prepareBaselineTest(t, 2*1024*1024)
	authority := baselineTestAuthority(t)

	// Borrow the standard httptest certificate (its IP SAN covers loopback).
	// Go trusts exactly that public certificate for this Node subprocess.
	fixtureTLS := httptest.NewTLSServer(nil)
	pair := fixtureTLS.TLS.Certificates[0]
	fixtureTLS.Close()
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: pair.Certificate[0]})
	tlsDER, err := x509.MarshalPKCS8PrivateKey(pair.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	authDER, err := x509.MarshalPKCS8PrivateKey(authority)
	if err != nil {
		t.Fatal(err)
	}
	config, err := json.Marshal(map[string]string{
		"handler":      os.Getenv("WICK_CHUNK_HANDLER"),
		"compact":      os.Getenv("WICK_CHUNK_COMPACT"),
		"cert":         string(cert),
		"tlsKey":       string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: tlsDER})),
		"authorityKey": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: authDER})),
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	fixture := filepath.Join("testdata", "chunk-http-fixture.mjs")
	cmd := exec.CommandContext(ctx, node, fixture)
	cmd.Stdin = bytes.NewReader(append(config, '\n'))
	cmd.Stderr = os.Stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()
	s := bufio.NewScanner(out)
	if !s.Scan() {
		t.Fatalf("private Node fixture did not start: %v", s.Err())
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(cert) {
		t.Fatal("cannot trust fixture certificate")
	}
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{
		RootCAs: roots, MinVersion: tls.VersionTLS12,
	}}}
	requests := 0
	requestProof := func(ctx context.Context, workspace, sender string, intent chunkwire.Intent, submit func(context.Context, []byte) error) error {
		requests++
		credential, err := json.Marshal(map[string]any{"nodeId": sender, "token": "fixture", "sequence": requests, "proof": strings.Repeat("A", 86)})
		if err != nil {
			return err
		}
		return submit(ctx, credential)
	}
	transport, err := NewHTTPChunkTransport(s.Text(), client, requestProof)
	if err != nil {
		t.Fatal(err)
	}
	authorize := func(context.Context, BaselineIntent) error { return nil }
	if _, err := SendChunkedBaseline(ctx, p, intent, authorize, transport, &authority.PublicKey, time.Now); err == nil {
		t.Fatal("lost receipt acknowledged")
	}
	before := requests
	if os.Getenv("WICK_CHUNK_COMPACT") == "true" && before != 5 {
		t.Fatalf("expected 5 compact requests for 3 chunks, got %d", before)
	}
	if _, err := SendChunkedBaseline(ctx, p, intent, authorize, transport, &authority.PublicKey, time.Now); err != nil {
		t.Fatal(err)
	}
	if requests != before+1 {
		t.Fatalf("expected only a receipt lookup, got %d new requests", requests-before)
	}
	// Reopen the exact committed source spool only in the synthetic
	// fixture; the recipient derives its immutable manifest from trusted
	// separately authorized metadata in a real restore.
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	header := make([]byte, baselineHeaderBytes)
	if _, err := io.ReadFull(f, header); err != nil {
		t.Fatal(err)
	}
	var saved baselineHeader
	if err := json.Unmarshal(bytes.TrimRight(header, "\x00"), &saved); err != nil {
		t.Fatal(err)
	}
	m, err := buildChunkManifest(ctx, intent, io.NewSectionReader(f, baselineHeaderBytes, saved.Manifest.CipherBytes), saved.Manifest.CipherBytes, saved.Manifest.Digest)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := chunkManifestDigest(m)
	if err != nil {
		t.Fatal(err)
	}
	receipt, open, err := RenewHTTPChunkRestore(ctx, s.Text(), client, intent, m, &authority.PublicKey, time.Now, requestProof)
	if err != nil || receipt == nil || open == nil {
		t.Fatalf("recipient renewal: %v", err)
	}
	for i := range m.ChunkSHA256s {
		e, err := immutableChunkRequest(m, digest, i)
		if err != nil {
			t.Fatal(err)
		}
		rd, err := open(ctx, e)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(rd)
		rd.Close()
		expected := make([]byte, e.Bytes)
		if _, readErr := f.ReadAt(expected, baselineHeaderBytes+int64(i)*ChunkBytes); readErr != nil || err != nil || !bytes.Equal(got, expected) {
			t.Fatal("recipient bytes differ from committed source")
		}
	}
	wrongSourceProof := func(ctx context.Context, _ string, _ string, _ chunkwire.Intent, submit func(context.Context, []byte) error) error {
		raw, err := json.Marshal(map[string]any{"nodeId": intent.Scope.Sender, "token": "fixture", "sequence": requests + 1, "proof": strings.Repeat("A", 86)})
		if err != nil {
			return err
		}
		return submit(ctx, raw)
	}
	if _, _, err := RenewHTTPChunkRestore(ctx, s.Text(), client, intent, m, &authority.PublicKey, time.Now, wrongSourceProof); err == nil {
		t.Fatal("source identity accepted as recipient")
	}
}
