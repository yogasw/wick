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
	if _, err := SendChunkedBaseline(ctx, p, intent, authorize, transport, &authority.PublicKey, time.Now); err != nil {
		t.Fatal(err)
	}
	if requests != before+1 {
		t.Fatalf("expected only a receipt lookup, got %d new requests", requests-before)
	}
}
