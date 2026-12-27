package main

import (
	"context"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yogasw/wick/pkg/connector"
	wickplugin "github.com/yogasw/wick/pkg/plugin"
	"github.com/yogasw/wick/pkg/safeexec"
)

func TestCreateOpStructuredMetadata(t *testing.T) {
	s, h := setup(t)
	t.Setenv(wickplugin.EnvDataDir, t.TempDir())
	t.Setenv("WICK_CONNECTOR_BASE", "https://wick.test"+mount)
	previous := local
	local = func() (*Service, error) { return s, nil }
	t.Cleanup(func() { local = previous })
	ctx := connector.NewCtx(t.Context(), "instance", nil, map[string]string{
		"direction": "to_shell", "mode": "form", "output_format": "txt",
		"fields_json": `[{"name":"KEY","type":"secret","required":true}]`,
	}, nil, nil, nil)
	ctx.SetCallerUserID("a")
	r, err := createOp(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rec := r.(Receipt)
	d := inspect(t, h, "browser", rec.ID)
	if rec.Mode != "form" || rec.OutputFormat != "txt" || d.Form == nil ||
		len(d.Form.Fields) != 1 || d.Form.Fields[0].Name != "KEY" {
		t.Fatal("connector input did not reach the authenticated form")
	}
}

func TestMatchingCLIRawMountedTransfer(t *testing.T) {
	python, err := safeexec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is required for the matching CLI fixture")
	}
	s, h := setup(t)
	previous := local
	local = func() (*Service, error) { return s, nil }
	t.Cleanup(func() { local = previous })
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, mount+"/") {
			w.WriteHeader(404)
			return
		}
		r.URL.Path = strings.TrimPrefix(r.URL.Path, mount)
		mounted(w, r)
	}))
	defer server.Close()
	dir := t.TempDir()
	cert := filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(cert, pem.EncodeToMemory(&pem.Block{
		Type: "CERTIFICATE", Bytes: server.Certificate().Raw,
	}), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(action, id, key, name, payload string) error {
		keyFile := filepath.Join(t.TempDir(), "key")
		if err := os.WriteFile(keyFile, []byte(key), 0600); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		cmd := safeexec.CommandContext(ctx, python, "wick-exchange", action, id, name, "--transfer-key-file", keyFile)
		cmd.Env = append(os.Environ(), "EXCHANGE_URL="+server.URL+mount, "SSL_CERT_FILE="+cert)
		cmd.Stdin = strings.NewReader(payload)
		if out, err := cmd.CombinedOutput(); err != nil {
			// The helper never echoes the grant or payload.
			t.Logf("synthetic CLI returned: %s", out)
			return err
		}
		return nil
	}
	sent, err := s.Control(t.Context(), "a", server.URL+mount, map[string]any{
		"action": "create", "direction": "to_browser",
	})
	if err != nil || sent.Transfer == nil {
		t.Fatal("missing send receipt", err)
	}
	if err := run("send", sent.ID, sent.Transfer.Key, "dummy file.txt", "dummy raw upload"); err != nil {
		t.Fatal("matching CLI send failed", err)
	}
	_, share, _ := strings.Cut(sent.Link, "#"+sent.ID+".")
	if got := call(h, "public", "take", sent.ID, "", share, "", []byte(sent.Transfer.ReadPassword)); got.Code != 200 || got.Body.String() != "dummy raw upload" {
		t.Fatal("matching CLI did not preserve exact raw bytes")
	}
	incoming, err := s.Control(t.Context(), "a", server.URL+mount, map[string]any{
		"action": "create", "direction": "to_shell",
	})
	if err != nil || incoming.Transfer == nil {
		t.Fatal("missing receive receipt", err)
	}
	writer := inspect(t, h, "browser", incoming.ID)
	if got := call(h, "browser", "send", incoming.ID, writer.Key, "", "a", []byte("dummy download")); got.Code != 204 {
		t.Fatal("browser upload failed", got.Code)
	}
	output := filepath.Join(dir, "received.txt")
	if err := run("receive", incoming.ID, incoming.Transfer.Key, output, ""); err != nil {
		t.Fatal("matching CLI receive failed", err)
	}
	data, err := os.ReadFile(output)
	if err != nil || string(data) != "dummy download" {
		t.Fatal("matching CLI download mismatch")
	}
	if meta, err := os.Stat(output); err != nil || meta.Mode().Perm() != 0600 {
		t.Fatal("matching CLI output is not private")
	}
	if call(h, "public", "take", incoming.ID, incoming.Transfer.Key, "", "", nil).Code != 404 {
		t.Fatal("matching CLI one-use grant not consumed")
	}
}
