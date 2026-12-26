package snapshotstream

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/yogasw/wick/pkg/safeexec"
)

// This test is opt-in so regular Go-only jobs do not acquire a Node/TLS
// runtime dependency. All sockets bind to loopback and all keys are fixtures.
func TestBaselineCrossLanguageHTTPS(t *testing.T) {
	if os.Getenv("WICK_TEST_BASELINE_NODE") != "1" {
		t.Skip("set WICK_TEST_BASELINE_NODE=1 for the synthetic Go/Node fixture")
	}
	node, err := safeexec.LookPath("node")
	if err != nil {
		t.Fatal(err)
	}
	p, intent := prepareBaselineTest(t, 64*1024)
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
		"cert":         string(cert),
		"tlsKey":       string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: tlsDER})),
		"authorityKey": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: authDER})),
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	fixture := filepath.Join("..", "..", "sync", "stream-baseline-http-fixture.mjs")
	cmd := safeexec.CommandContext(ctx, node, fixture)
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
	requestProof := func(ctx context.Context, op BaselineHTTPRequest, submit func(context.Context, string) error) error {
		requests++
		return submit(ctx, fmt.Sprintf("%s|%s|%s|%d", op.Method, op.URL, op.Metadata, requests))
	}
	transport, err := NewHTTPBaselineTransport(s.Text(), client, requestProof)
	if err != nil {
		t.Fatal(err)
	}
	authorize := func(context.Context, BaselineIntent) error { return nil }
	if _, err := SendBaseline(ctx, p, intent, authorize, transport, &authority.PublicKey, time.Now); err == nil {
		t.Fatal("lost response was acknowledged")
	}
	receipt, err := SendBaseline(ctx, p, intent, authorize, transport, &authority.PublicKey, time.Now)
	if err != nil {
		t.Fatalf("Go could not verify Node's exact immutable receipt: %v", err)
	}
	if requests != 3 || receipt.Scope != intent.Scope || receipt.StorageRef != ImmutableStorageRef(receipt) {
		t.Fatalf("expected lookup, upload, lookup and matching immutable receipt; got %d requests", requests)
	}
}
